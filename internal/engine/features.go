package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"monsdvm/internal/brandmeister"
	"monsdvm/internal/config"
	"monsdvm/internal/flasher"
	"monsdvm/internal/hardware"
	"monsdvm/internal/model"
	"monsdvm/internal/modem"
	"monsdvm/internal/persist"
	"monsdvm/internal/tgif"
	"monsdvm/internal/web"
	"monsdvm/internal/wifi"
)

// Compile-time checks for optional Web UI extension backends.
var (
	_ web.BrandMeisterBackend = (*Engine)(nil)
	_ web.TGIFBackend         = (*Engine)(nil)
	_ web.WiFiBackend         = (*Engine)(nil)
	_ web.WiFiAPBackend       = (*Engine)(nil)
	_ web.FlasherBackend      = (*Engine)(nil)
	_ web.HardwareBackend     = (*Engine)(nil)
)

func findNetworkDMRID(cfg *config.Config, hostMatch string) uint32 {
	for _, n := range cfg.Networks {
		if strings.Contains(strings.ToLower(n.Address), hostMatch) && n.ID > 0 {
			return n.ID
		}
	}
	if cfg.DMR.ID > 0 {
		return cfg.DMR.ID
	}
	return cfg.General.ID
}

func (e *Engine) initFeatureManagersLocked(cfg *config.Config) {
	bmID := findNetworkDMRID(cfg, "brandmeister")
	tgifID := findNetworkDMRID(cfg, "tgif")

	if e.bm == nil {
		e.bm = brandmeister.NewClient(bmID, cfg.Web.BrandMeisterKey, cfg.Web.BMFavoritesFile)
		e.bm.Names = func(tg uint32) string { return e.tgLists.ResolveNative(e.findNetworkName("brandmeister"), tg) }
	} else {
		e.bm.UpdateCredentials(bmID, cfg.Web.BrandMeisterKey)
	}

	if e.tgif == nil {
		e.tgif = tgif.NewClient(tgifID, cfg.Web.TGIFTGFile)
		e.tgif.Names = func(tg uint32) string { return e.tgLists.ResolveNative(e.findNetworkName("tgif"), tg) }
	} else {
		e.tgif.UpdateDMRID(tgifID)
	}
	e.tgif.SetStaticToken(cfg.Web.TGIFStaticToken)

	if e.wifiMgr == nil && e.opts.System != nil && !e.opts.MockModem {
		if p := cfg.WiFi.ConfPath; p != "" && p != config.DefaultConfig().WiFi.ConfPath {
			e.logf("WARN", "wifi", "wifi.conf_path is ignored: only the Wi-Fi settings of the system can be used")
		}
		e.wifiMgr = e.opts.System.WiFi(cfg.WiFi.Interface)
	}
	if e.wifiMgr == nil {
		e.wifiMgr = wifi.NewManager(wifi.Options{
			Interface:  cfg.WiFi.Interface,
			ConfPath:   cfg.WiFi.ConfPath,
			Mock:       e.opts.MockModem,
			PersistLBU: false, // Engine wraps Wi-Fi writes in persist.WithWrite for unified RO unlock/commit/relock
		})
	}

	apCfg := wifiAPConfigFromConfig(cfg.WiFi)
	if e.wifiAP == nil {
		e.wifiAP = wifi.NewAPController(e.wifiMgr, apCfg, func(st wifi.APStatus) {
			e.onWiFiAPStateChange(st)
		}, func(level, comp, format string, args ...any) {
			e.logf(level, comp, format, args...)
		})
	} else {
		_ = e.wifiAP.UpdateConfig(apCfg)
	}
}

func wifiAPConfigFromConfig(wc config.WiFiConfig) wifi.APConfig {
	return wifi.NormalizeAPConfig(wifi.APConfig{
		Enabled:          wc.EffectiveAPEnable(),
		SSID:             wc.APSSID,
		Password:         wc.APPassword,
		Channel:          wc.APChannel,
		IP:               wc.APIP,
		TimeoutSec:       wc.APTimeoutSec,
		RetryIntervalSec: wc.APRetryIntervalSec,
	})
}

func (e *Engine) onWiFiAPStateChange(st wifi.APStatus) {
	e.mu.RLock()
	oled := e.oled
	e.mu.RUnlock()
	if oled != nil {
		oled.SetSetup(e.oledSetup(e.Config()))
	}
	e.bus.Publish(model.Event{Type: "wifi_ap", Data: st})
}

// --- BrandMeister API v2 Self-Care ---

func (e *Engine) bmClient() *brandmeister.Client {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.bm == nil {
		e.initFeatureManagersLocked(e.cfg)
	}
	return e.bm
}

// isSimplex returns true when the hotspot is configured for Simplex operation.
func (e *Engine) isSimplex() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return !e.cfg.General.Duplex
}

// simplexSlot returns the user's configured timeslot (1 or 2, default 2) on a simplex hotspot.
func (e *Engine) simplexSlot() uint8 {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.cfg.DMR.Slot1 && !e.cfg.DMR.Slot2 {
		return 1
	}
	return 2
}

// bmWireSlot translates the user's TS1/TS2 choice to BrandMeister API v2's wire slot:
// BrandMeister requires slot=0 on simplex hotspots, and 1 or 2 on duplex hotspots.
func (e *Engine) bmWireSlot(slot uint8) uint8 {
	if e.isSimplex() {
		return 0
	}
	return slot
}

func (e *Engine) BMProfile(ctx context.Context) (*brandmeister.Profile, error) {
	c := e.bmClient()
	if !e.tgLists.Has(e.findNetworkName("brandmeister")) { // the network is off
		_ = c.EnsureTGNames(ctx)
	}
	prof, err := c.GetProfile(ctx)
	if err != nil {
		return nil, err
	}
	if e.isSimplex() {
		displaySlot := e.simplexSlot()
		for i := range prof.Static {
			if prof.Static[i].Slot == 0 {
				prof.Static[i].Slot = displaySlot
			}
		}
		for i := range prof.Dynamic {
			if prof.Dynamic[i].Slot == 0 {
				prof.Dynamic[i].Slot = displaySlot
			}
		}
		for i := range prof.Favorites {
			if prof.Favorites[i].Slot == 0 {
				prof.Favorites[i].Slot = displaySlot
			}
		}
	}
	return prof, nil
}

func (e *Engine) BMLinkStatic(ctx context.Context, slot uint8, tg uint32) error {
	if err := e.bmClient().LinkStaticTG(ctx, e.bmWireSlot(slot), tg); err != nil {
		return err
	}
	e.logf("INFO", "brandmeister", "Linked static TG %d on TS%d", tg, slot)
	return nil
}

func (e *Engine) BMDropStatic(ctx context.Context, slot uint8, tg uint32) error {
	wireSlot := e.bmWireSlot(slot)
	if err := e.bmClient().DropStaticTG(ctx, wireSlot, tg); err != nil {
		return err
	}
	// Also drop any active call route on that slot so an in-progress QSO stops immediately.
	_ = e.bmClient().DropQSO(ctx, wireSlot)
	e.logf("INFO", "brandmeister", "Dropped static TG %d on TS%d (and active QSO)", tg, slot)
	return nil
}

func (e *Engine) BMDropDynamic(ctx context.Context, slot uint8) error {
	wireSlot := e.bmWireSlot(slot)
	if err := e.bmClient().DropDynamicTGs(ctx, wireSlot); err != nil {
		return err
	}
	_ = e.bmClient().DropQSO(ctx, wireSlot)
	e.logf("INFO", "brandmeister", "Dropped dynamic TGs on slot %d (and active QSO)", slot)
	return nil
}

func (e *Engine) BMDropQSO(ctx context.Context, slot uint8) error {
	if err := e.bmClient().DropQSO(ctx, e.bmWireSlot(slot)); err != nil {
		return err
	}
	e.logf("INFO", "brandmeister", "Dropped active QSO route on slot %d", slot)
	return nil
}

func (e *Engine) BMAddFavorite(ctx context.Context, slot uint8, tg uint32, linkNow bool) error {
	var err error
	pErr := persist.WithWrite(func() error {
		err = e.bmClient().AddFavorite(ctx, e.bmWireSlot(slot), tg, linkNow)
		return err
	})
	if err != nil {
		return err
	}
	if pErr != nil {
		e.logf("WARN", "persist", "BM favorite saved in RAM but SD commit failed: %v", pErr)
	}
	e.logf("INFO", "brandmeister", "Added favorite TG %d (TS%d, link=%v)", tg, slot, linkNow)
	return nil
}

func (e *Engine) BMRemoveFavorite(ctx context.Context, slot uint8, tg uint32, dropNow bool) error {
	var err error
	pErr := persist.WithWrite(func() error {
		err = e.bmClient().RemoveFavorite(ctx, e.bmWireSlot(slot), tg, dropNow)
		return err
	})
	if err != nil {
		return err
	}
	if pErr != nil {
		e.logf("WARN", "persist", "BM favorite removed in RAM but SD commit failed: %v", pErr)
	}
	e.logf("INFO", "brandmeister", "Removed favorite TG %d (TS%d, drop=%v)", tg, slot, dropNow)
	return nil
}

func (e *Engine) BMLinkAllFavorites(ctx context.Context) error {
	if err := e.bmClient().LinkAllFavorites(ctx); err != nil {
		return err
	}
	e.logf("INFO", "brandmeister", "Linked all favorite static TGs")
	return nil
}

func (e *Engine) BMDropAllStatic(ctx context.Context, clearFavorites bool) error {
	var err error
	if clearFavorites {
		pErr := persist.WithWrite(func() error {
			err = e.bmClient().DropAllStatic(ctx, true)
			return err
		})
		if err != nil {
			return err
		}
		if pErr != nil {
			e.logf("WARN", "persist", "BM favorites cleared in RAM but SD commit failed: %v", pErr)
		}
	} else {
		if err := e.bmClient().DropAllStatic(ctx, false); err != nil {
			return err
		}
	}
	// Also drop any active call route on both slots (0) so in-progress QSOs stop immediately.
	_ = e.bmClient().DropQSO(ctx, 0)
	e.logf("INFO", "brandmeister", "Dropped all static TGs (clearFavorites=%v, active QSOs cleared)", clearFavorites)
	return nil
}

// --- TGIF API Self-Care ---

func (e *Engine) tgifClient() *tgif.Client {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.tgif == nil {
		e.initFeatureManagersLocked(e.cfg)
	}
	return e.tgif
}

func (e *Engine) findNetworkName(hostMatch string) string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, n := range e.cfg.Networks {
		if n.Enabled && strings.Contains(strings.ToLower(n.Address), hostMatch) {
			return n.Name
		}
	}
	for _, n := range e.cfg.Networks {
		if strings.Contains(strings.ToLower(n.Address), hostMatch) {
			return n.Name
		}
	}
	return ""
}

func (e *Engine) TGIFSession(ctx context.Context) (*tgif.Session, error) {
	c := e.tgifClient()
	if !e.tgLists.Has(e.findNetworkName("tgif")) { // the network is off
		_ = c.EnsureTGNames(ctx)
	}
	sess, err := c.GetSession(ctx)
	if err != nil {
		sess = &tgif.Session{DMRID: c.DMRID()}
	}

	// If TGIF's legacy port-5040 /api/sessions returns empty (TGIF Prime), populate
	// live session & active TS1/TS2 talkgroups from our active TGIF_Network UDP client.
	if !sess.Found {
		e.mu.RLock()
		gw := e.gateway
		tgMgr := e.tgLists
		e.mu.RUnlock()
		tgifName := e.findNetworkName("tgif")
		if gw != nil && tgifName != "" {
			for _, st := range gw.Statuses() {
				if st.Name == tgifName && st.Connected {
					sess.Found = true
					if st.Slot1TG != 0 && st.Slot1TG != 4000 {
						sess.Slot1TG = st.Slot1TG
						sess.Slot1Name = c.ResolveTGName(st.Slot1TG)
						if sess.Slot1Name == "" && tgMgr != nil {
							sess.Slot1Name = tgMgr.ResolveNative(tgifName, st.Slot1TG)
						}
					}
					if st.Slot2TG != 0 && st.Slot2TG != 4000 {
						sess.Slot2TG = st.Slot2TG
						sess.Slot2Name = c.ResolveTGName(st.Slot2TG)
						if sess.Slot2Name == "" && tgMgr != nil {
							sess.Slot2Name = tgMgr.ResolveNative(tgifName, st.Slot2TG)
						}
					}
					break
				}
			}
		}
	}
	return sess, nil
}

func (e *Engine) TGIFLink(ctx context.Context, slot uint8, tg uint32) error {
	httpErr := e.tgifClient().LinkTG(ctx, slot, tg)

	// Also transmit a paced DMRD Group Call over the live TGIF UDP connection so
	// TGIF Prime immediately switches the slot even if legacy port-5040 is ignored.
	e.mu.RLock()
	gw := e.gateway
	e.mu.RUnlock()
	tgifName := e.findNetworkName("tgif")
	var dmrdErr error
	if gw != nil && tgifName != "" {
		dmrdErr = gw.SendDynamicTG(tgifName, slot, tg, false)
	}
	if httpErr != nil && dmrdErr != nil {
		return httpErr
	}
	e.logf("INFO", "tgif", "Linked TGIF TG %d on TS%d (HTTP+DMRD)", tg, slot)
	return nil
}

// TGIFStatic returns the static talkgroups, from memory unless fresh.
func (e *Engine) TGIFStatic(ctx context.Context, fresh bool) (*tgif.Static, error) {
	return e.tgifClient().Static(ctx, fresh)
}

func (e *Engine) TGIFLinkStatic(ctx context.Context, slot uint8, tg uint32) error {
	if err := e.tgifClient().AddStatic(ctx, slot, tg); err != nil {
		return err
	}
	e.logf("INFO", "tgif", "Linked TGIF static TG %d on TS%d", tg, slot)
	return nil
}

func (e *Engine) TGIFDropStatic(ctx context.Context, slot uint8, tg uint32) error {
	if err := e.tgifClient().RemoveStatic(ctx, slot, tg); err != nil {
		return err
	}
	e.logf("INFO", "tgif", "Dropped TGIF static TG %d on TS%d", tg, slot)
	return nil
}

func (e *Engine) TGIFUnlink(ctx context.Context, slot uint8) error {
	httpErr := e.tgifClient().UnlinkSlot(ctx, slot)

	// Also transmit a paced DMRD TG 4000 Group Call unlink over the live TGIF UDP
	// connection so TGIF immediately drops the active talkgroup on this slot.
	e.mu.RLock()
	gw := e.gateway
	e.mu.RUnlock()
	tgifName := e.findNetworkName("tgif")
	var dmrdErr error
	if gw != nil && tgifName != "" {
		dmrdErr = gw.UnlinkNetwork(tgifName, slot)
	}
	if httpErr != nil && dmrdErr != nil {
		return httpErr
	}
	e.logf("INFO", "tgif", "Unlinked TGIF TS%d (TG 4000 HTTP+DMRD)", slot)
	return nil
}

// --- Wi-Fi Manager ---

func (e *Engine) wifiManager() wifi.Control {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.wifiMgr == nil {
		e.initFeatureManagersLocked(e.cfg)
	}
	return e.wifiMgr
}

func (e *Engine) WiFiStatus(ctx context.Context) (wifi.Status, error) {
	return e.wifiManager().Status(ctx)
}

func (e *Engine) WiFiScan(ctx context.Context) ([]wifi.ScanResult, error) {
	return e.wifiManager().Scan(ctx)
}

func (e *Engine) WiFiSaved() ([]wifi.SavedNetwork, error) {
	return e.wifiManager().ListSaved()
}

func (e *Engine) WiFiAddOrUpdate(ctx context.Context, req wifi.AddNetworkRequest) error {
	var opErr error
	pErr := persist.WithWrite(func() error {
		opErr = e.wifiManager().AddOrUpdateNetwork(ctx, req)
		return opErr
	})
	if opErr != nil {
		return opErr
	}
	if pErr != nil {
		e.logf("WARN", "persist", "Wi-Fi saved in RAM but SD commit failed: %v", pErr)
	}
	e.logf("INFO", "wifi", "Saved Wi-Fi network %q", req.SSID)
	return nil
}

func (e *Engine) WiFiDelete(ctx context.Context, ssid string) error {
	var opErr error
	pErr := persist.WithWrite(func() error {
		opErr = e.wifiManager().DeleteNetwork(ctx, ssid)
		return opErr
	})
	if opErr != nil {
		return opErr
	}
	if pErr != nil {
		e.logf("WARN", "persist", "Wi-Fi deleted in RAM but SD commit failed: %v", pErr)
	}
	e.logf("INFO", "wifi", "Removed Wi-Fi network %q", ssid)
	return nil
}

func (e *Engine) WiFiConnect(ctx context.Context, ssid string) error {
	if err := e.wifiManager().Connect(ctx, ssid); err != nil {
		return err
	}
	e.logf("INFO", "wifi", "Switching Wi-Fi to %q", ssid)
	return nil
}

func (e *Engine) WiFiSetCountry(ctx context.Context, country string) error {
	var opErr error
	pErr := persist.WithWrite(func() error {
		opErr = e.wifiManager().SetCountry(ctx, country)
		return opErr
	})
	if opErr != nil {
		return opErr
	}
	if pErr != nil {
		e.logf("WARN", "persist", "Wi-Fi country saved in RAM but SD commit failed: %v", pErr)
	}
	e.logf("INFO", "wifi", "Updated Wi-Fi regulatory country to %s", strings.ToUpper(country))
	return nil
}

// --- Wi-Fi Setup AP & Captive Portal ---

func (e *Engine) wifiAPController() *wifi.APController {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.wifiAP == nil {
		e.initFeatureManagersLocked(e.cfg)
	}
	return e.wifiAP
}

func (e *Engine) WiFiAPStatus() wifi.APStatus {
	return e.wifiAPController().Status()
}

func (e *Engine) WiFiAPUpdateConfig(apCfg wifi.APConfig) (wifi.APStatus, error) {
	norm := wifi.NormalizeAPConfig(apCfg)
	if err := wifi.ValidateAPConfig(norm); err != nil {
		return wifi.APStatus{}, err
	}

	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	ap := e.wifiAPController()
	if err := ap.UpdateConfig(norm); err != nil {
		return wifi.APStatus{}, err
	}

	e.mu.Lock()
	cfg := e.cloneConfigLocked()
	cfg.WiFi.APEnable = config.BoolPtr(norm.Enabled)
	cfg.WiFi.APSSID = norm.SSID
	cfg.WiFi.APPassword = norm.Password
	cfg.WiFi.APChannel = norm.Channel
	cfg.WiFi.APIP = norm.IP
	cfg.WiFi.APTimeoutSec = norm.TimeoutSec
	cfg.WiFi.APRetryIntervalSec = norm.RetryIntervalSec
	e.cfg = cfg
	e.mu.Unlock()

	if err := e.writeConfig(cfg); err != nil {
		e.logf("WARN", "persist", "Setup AP settings applied in RAM but SD commit failed: %v", err)
	}

	e.logf("INFO", "wifi-ap", "Updated Setup AP config (enabled=%v ssid=%q ch=%d ip=%s timeout=%ds)",
		norm.Enabled, norm.SSID, norm.Channel, norm.IP, norm.TimeoutSec)
	return ap.Status(), nil
}

func (e *Engine) WiFiAPStart(ctx context.Context) error {
	return e.wifiAPController().StartAP(ctx, "manual")
}

func (e *Engine) WiFiAPStop(ctx context.Context) error {
	return e.wifiAPController().StopAP(ctx)
}

func (e *Engine) WiFiPortalScan(ctx context.Context) []wifi.ScanResult {
	ap := e.wifiAPController()
	if ap.IsActive() {
		if cached := ap.CachedScan(); len(cached) > 0 {
			return cached
		}
	}
	if nets, err := e.wifiManager().Scan(ctx); err == nil {
		return nets
	}
	return nil
}

func (e *Engine) WiFiPortalConnect(ctx context.Context, req wifi.AddNetworkRequest) error {
	if err := e.WiFiAddOrUpdate(ctx, req); err != nil { // also saves the country
		return err
	}
	ap := e.wifiAPController()
	if ap.IsActive() {
		ap.Tried(req.SSID)
		// The phone loses this page when the access point goes off, so leave time to
		// read how to go on.
		go func() {
			time.Sleep(portalReadTime)
			stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_ = ap.StopAP(stopCtx)
		}()
	} else {
		_ = e.WiFiConnect(ctx, req.SSID)
	}
	return nil
}

// --- STM32 Modem Firmware Flasher ---

const flashTimeout = 10 * time.Minute

func (e *Engine) FlashStatus() web.FlashStatus {
	e.mu.RLock()
	cfg := e.cfg
	e.mu.RUnlock()

	toolPath, avail := flasher.CheckAvailable(cfg.Flasher.STM32FlashPath)

	e.flashMu.Lock()
	flashing := e.flashing
	prog := e.flashProgress
	e.flashMu.Unlock()

	if prog.Stage == "" {
		prog.Stage = "idle"
	}

	return web.FlashStatus{
		Available:        avail || e.opts.MockModem,
		Mock:             e.opts.MockModem,
		ToolPath:         toolPath,
		Port:             cfg.Modem.Port,
		Boot0Pin:         cfg.Flasher.Boot0Pin,
		ResetPin:         cfg.Flasher.ResetPin,
		AutoSwapPolarity: cfg.Flasher.AutoSwapPolarity,
		Flashing:         flashing,
		Progress:         prog,
	}
}

func (e *Engine) FlashModem(ctx context.Context, imageBytes []byte, req web.FlashRequest) (*flasher.Result, error) {
	e.flashMu.Lock()
	if e.flashing {
		e.flashMu.Unlock()
		return nil, errors.New("firmware flash already in progress")
	}
	e.flashing = true
	e.flashProgress = flasher.Progress{Stage: "entering_bootloader", Percent: 0, Message: "Pausing MMDVM modem..."}
	e.flashMu.Unlock()

	defer func() {
		e.flashMu.Lock()
		e.flashing = false
		e.flashMu.Unlock()
	}()

	e.mu.RLock()
	cfg := e.cloneConfigLocked()
	oled := e.oled
	e.mu.RUnlock()

	opts := flasher.DefaultOptions()
	opts.STM32FlashPath = cfg.Flasher.STM32FlashPath
	opts.Port = cfg.Modem.Port
	if req.Port != "" {
		opts.Port = req.Port
	}
	if cfg.Flasher.Boot0Pin > 0 {
		opts.Boot0Pin = cfg.Flasher.Boot0Pin
	}
	if cfg.Flasher.ResetPin > 0 {
		opts.ResetPin = cfg.Flasher.ResetPin
	}
	if req.Boot0Pin > 0 {
		opts.Boot0Pin = req.Boot0Pin
	}
	if req.ResetPin > 0 {
		opts.ResetPin = req.ResetPin
	}
	opts.AutoSwapPolarity = req.AutoSwapPolarity
	opts.Verify = req.Verify
	opts.Unlock = req.Unlock
	opts.SkipVectorCheck = req.SkipVectorCheck
	opts.Mock = e.opts.MockModem
	opts.OnProgress = func(p flasher.Progress) {
		e.flashMu.Lock()
		e.flashProgress = p
		e.flashMu.Unlock()
		e.bus.Publish(model.Event{Type: "flash_progress", Data: p})
		if oled != nil {
			oled.SetMessage("FLASHING MODEM", fmt.Sprintf("%s %d%%", p.Stage, p.Percent))
			oled.Tick()
		}
	}

	e.logf("WARN", "flasher", "Pausing MMDVM engine to flash %d bytes on %s", len(imageBytes), opts.Port)
	if err := e.holdPort(); err != nil {
		return nil, err
	}
	defer func() {
		e.logf("INFO", "flasher", "Restarting MMDVM engine after flash operation")
		e.releasePort()
	}()

	// Closing the browser must not kill stm32flash halfway through a write.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flashTimeout)
	defer cancel()
	flash := flasher.Flash
	if e.opts.System != nil && !opts.Mock {
		flash = e.opts.System.Flash
	}
	res, err := flash(ctx, imageBytes, opts)
	if err != nil {
		e.logf("ERROR", "flasher", "Modem flash failed: %v", err)
		return nil, err
	}
	e.logf("INFO", "flasher", "Modem flash succeeded (%s, %d bytes, polaritySwapped=%v)", res.ChipName, res.BytesWritten, res.SwappedPins)
	return res, nil
}

// --- Hardware & Display Preset Management ---

func (e *Engine) HardwarePresets() web.HardwarePresetsResponse {
	e.mu.RLock()
	cfg := e.cfg
	m := e.modem
	e.mu.RUnlock()

	curBoard := cfg.Modem.Hardware
	if curBoard == "" && m != nil {
		ms := m.Status()
		if ms.Firmware != "" {
			if p, ok := hardware.MatchFirmware(ms.Firmware, ms.Port, cfg.Modem.Speed); ok {
				curBoard = p.ID
			}
		}
	}
	curDisp := cfg.OLED.Preset
	if curDisp == "" {
		switch {
		case !cfg.OLED.Enable:
			curDisp = "none"
		case cfg.OLED.Type == 6 && cfg.OLED.Rotate:
			curDisp = "oled-sh1106-130-rot"
		case cfg.OLED.Type == 6 && cfg.OLED.Invert:
			curDisp = "oled-sh1106-130-inv"
		case cfg.OLED.Type == 6:
			curDisp = "oled-sh1106-130"
		case cfg.OLED.Rotate:
			curDisp = "oled-ssd1306-096-rot"
		case cfg.OLED.Invert:
			curDisp = "oled-ssd1306-096-inv"
		default:
			curDisp = "oled-ssd1306-096"
		}
	}

	return web.HardwarePresetsResponse{
		Boards:         hardware.All(),
		Categories:     hardware.Categories(),
		Displays:       hardware.AllDisplays(),
		CurrentBoard:   curBoard,
		CurrentDisplay: curDisp,
	}
}

func (e *Engine) ApplyHardware(req web.ApplyHardwareRequest) (hardware.BoardPreset, *hardware.DisplayPreset, error) {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	e.mu.RLock()
	cfg := e.cloneConfigLocked()
	e.mu.RUnlock()

	var appliedBoard hardware.BoardPreset
	var appliedDisp *hardware.DisplayPreset

	if strings.TrimSpace(req.BoardID) != "" {
		opts := hardware.ApplyOptions{
			PreserveOffsets: req.PreserveOffsets,
			PreserveDisplay: req.PreserveDisplay || strings.TrimSpace(req.DisplayID) != "",
		}
		p, err := hardware.ApplyPresetWithOptions(cfg, req.BoardID, opts)
		if err != nil {
			return hardware.BoardPreset{}, nil, err
		}
		appliedBoard = p
		if !opts.PreserveDisplay && p.DefaultDisplay != "" {
			if dp, ok := hardware.DisplayByID(p.DefaultDisplay); ok {
				appliedDisp = &dp
			}
		}
	}

	if strings.TrimSpace(req.DisplayID) != "" {
		dp, err := hardware.ApplyDisplayPreset(cfg, req.DisplayID)
		if err != nil {
			return hardware.BoardPreset{}, nil, err
		}
		appliedDisp = &dp
	}

	if err := e.saveConfig(cfg); err != nil {
		return hardware.BoardPreset{}, nil, err
	}
	e.logf("INFO", "hardware", "Applied hardware preset board=%q display=%q (duplex=%v port=%s speed=%d)",
		cfg.Modem.Hardware, cfg.OLED.Preset, cfg.General.Duplex, cfg.Modem.Port, cfg.Modem.Speed)
	return appliedBoard, appliedDisp, nil
}

func (e *Engine) DetectHardware(_ context.Context) ([]web.DetectedHardwareItem, error) {
	e.mu.RLock()
	cfg := e.cloneConfigLocked()
	m := e.modem
	e.mu.RUnlock()

	var results []web.DetectedHardwareItem
	activePort := ""

	// 1. If the configured modem is currently open and responsive, include it immediately without interrupting RF.
	if m != nil && m.Status().Connected {
		ms := m.Status()
		activePort = ms.Port
		item := web.DetectedHardwareItem{
			Port:            ms.Port,
			Speed:           cfg.Modem.Speed,
			ProtocolVersion: ms.ProtocolVersion,
			Firmware:        ms.Firmware,
			HWType:          modem.DetectHWType(ms.Firmware).String(),
		}
		if p, ok := hardware.MatchFirmwarePreserving(cfg.Modem.Hardware, ms.Firmware, ms.Port, cfg.Modem.Speed); ok {
			pCopy := p
			item.MatchedBoard = &pCopy
		}
		results = append(results, item)
	}

	// 2. In mock mode, return the mock modem without scanning host serial devices.
	if e.opts.MockModem {
		return results, nil
	}

	// 3. Probe all other available serial ports (and if the active modem is NOT connected,
	//    temporarily pause the engine so the active port itself can also be probed across baud rates).
	var candidatePorts []string
	for _, p := range modem.DefaultProbePorts() {
		if activePort != "" && p == activePort {
			continue
		}
		candidatePorts = append(candidatePorts, p)
	}

	if activePort == "" && m != nil {
		e.logf("INFO", "hardware", "Pausing unconnected modem briefly to auto-detect board across ports/bauds")
		if err := e.holdPort(); err != nil {
			return nil, err
		}
		defer e.releasePort()
		candidatePorts = modem.DefaultProbePorts()
	}

	probed := modem.DetectModems(candidatePorts, modem.DefaultProbeSpeeds())
	for _, d := range probed {
		item := web.DetectedHardwareItem{
			Port:            d.Port,
			Speed:           d.Speed,
			ProtocolVersion: d.ProtocolVersion,
			Firmware:        d.Firmware,
			HWType:          d.HWType,
		}
		if p, ok := hardware.MatchFirmwarePreserving(cfg.Modem.Hardware, d.Firmware, d.Port, d.Speed); ok {
			pCopy := p
			item.MatchedBoard = &pCopy
		}
		results = append(results, item)
	}

	return results, nil
}
