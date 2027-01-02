package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"monsdvm/internal/brandmeister"
	"monsdvm/internal/calibrate"
	"monsdvm/internal/config"
	"monsdvm/internal/display"
	"monsdvm/internal/dmr"
	"monsdvm/internal/dmrid"
	"monsdvm/internal/flasher"
	"monsdvm/internal/hosts"
	"monsdvm/internal/mdns"
	"monsdvm/internal/mode"
	"monsdvm/internal/model"
	"monsdvm/internal/modem"
	"monsdvm/internal/network"
	"monsdvm/internal/persist"
	"monsdvm/internal/rssi"
	"monsdvm/internal/screen"
	"monsdvm/internal/sysinfo"
	"monsdvm/internal/tgif"
	"monsdvm/internal/tglist"
	"monsdvm/internal/update"
	"monsdvm/internal/web"
	"monsdvm/internal/wifi"
)

const maxLogRing = 500

// Options configures optional runtime overrides for the Engine.
type Options struct {
	ConfigPath string
	Version    string
	MockModem  bool
	DisableI2C bool
	ModemTx    modem.Transport   // Optional custom modem transport (for tests)
	OLEDBus    display.Bus       // Optional custom OLED I2C bus (for tests)
	Updater    update.Root       // Replaces this program; nil if it cannot be updated
	Alpine     update.SystemRoot // Updates Alpine; nil if it cannot be updated
	System     System            // Changes the system; nil if this process may do that itself
}

// System does what this process has no right to: the client of the root part.
type System interface {
	WiFi(iface string) wifi.Control
	Flash(ctx context.Context, image []byte, o flasher.Options) (*flasher.Result, error)
	Power(action string) error
	SetHostname(name string) error
}

// Engine coordinates the MMDVM modem, DMR RF controller, multi-network DMR
// gateway, I2C OLED display, DMR ID database, and embedded web dashboard.
type Engine struct {
	mu         sync.RWMutex
	cfg        *config.Config
	opts       Options
	bus        *model.EventBus
	dmrIDs     *dmrid.Lookup
	cpu        sysinfo.CPUMeter
	idUpdateMu sync.Mutex   // held while a DMR ID update runs
	idTries    listTries    // of the ID lists
	logMin     atomic.Int32 // lowest logRank that is logged
	rssiMap    *rssi.Interpolator
	modem      *modem.Modem
	dmrCtrl    *dmr.Controller
	gateway    *network.Gateway
	oled       *display.OLED
	bm         *brandmeister.Client
	tgif       *tgif.Client
	tgLists    *tglist.Manager
	hosts      *hosts.Manager
	modes      *modeSet // nil if there is only DMR
	wifiMgr    wifi.Control
	wifiAP     *wifi.APController
	screen     *screen.Screen
	screenOnce sync.Once
	started    bool
	link       link
	updates    *update.Manager
	mdns       *mdns.Responder
	netOnce    sync.Once

	// cfgMu serializes everything that changes the configuration, from reading
	// the old one until the new one is on the SD card, so that nothing ends up in
	// another profile. It is taken before all other locks and never by the radio.
	// The configuration in cfg is replaced, not changed in place.
	cfgMu sync.Mutex

	profileCount atomic.Int32 // see countProfiles

	// lifeMu serializes start, stop and restart. While portHeld is set, the
	// engine is stopped and the modem's serial port belongs to someone else
	// (firmware flasher or hardware detection).
	lifeMu   sync.Mutex
	portHeld bool
	stopping bool // Stop was called while the port was held
	runCtx   context.Context
	runStop  context.CancelFunc
	loopDone chan struct{}

	flashMu       sync.Mutex
	calMu         sync.Mutex
	cal           *calibrate.Session // the newest one, also after it ended
	calDone       chan struct{}      // closed when it released the modem
	calProfile    string
	quietSince    time.Time // see morse; only for the RF goroutine and while it is stopped
	flashing      bool
	flashProgress flasher.Progress

	logMu   sync.RWMutex
	logRing []model.LogEntry

	recentMu sync.Mutex
	recent   [2]model.RecentCalls // the entries are never changed
}

// Compile-time check that *Engine implements web.Backend.
var _ web.Backend = (*Engine)(nil)

func New(cfg *config.Config, opts Options) *Engine {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	cfg.Normalize()
	if opts.Version == "" {
		opts.Version = "dev"
	}
	e := &Engine{
		cfg:     cfg,
		opts:    opts,
		bus:     model.NewEventBus(),
		logRing: make([]model.LogEntry, 0, maxLogRing),
	}
	e.hosts = hosts.New(modeFile(cfg, "reflectors.json.gz"), opts.Version, cfg)
	e.hosts.OnFirst = e.linkDefaults
	e.tgLists = tglist.NewManager(modeFile(cfg, "talkgroups.json.gz"), cfg.Networks)
	e.countProfiles()
	e.initLink()
	e.initUpdates()
	e.initSetup()
	e.screen = &screen.Screen{
		Bus:  e.bus,
		View: e.screenView,
		Enabled: func() bool {
			e.mu.RLock()
			defer e.mu.RUnlock()
			return e.cfg.Screen.Enable
		},
		Logf: func(level, format string, args ...any) { e.logf(level, "screen", format, args...) },
	}
	return e
}

// logRank orders log levels. Call activity (RF, NET) counts as info.
func logRank(level string) int32 {
	switch strings.ToUpper(level) {
	case "DEBUG":
		return 0
	case "WARN":
		return 2
	case "ERROR":
		return 3
	}
	return 1
}

// noteCall remembers the last calls of each timeslot.
func (e *Engine) noteCall(lh model.LastHeardEntry) {
	if lh.Slot < 1 || lh.Slot > 2 {
		return
	}
	e.recentMu.Lock()
	defer e.recentMu.Unlock()
	r := &e.recent[lh.Slot-1]
	r.Last = &lh
	if lh.Direction == model.DirRF {
		r.LastRF = &lh
	}
}

func (e *Engine) logf(level, source, format string, args ...any) {
	rank := logRank(level)
	e.link.countLog(rank)
	if rank < e.logMin.Load() {
		return
	}
	msg := fmt.Sprintf(format, args...)
	entry := model.LogEntry{
		Time:    time.Now(),
		Level:   level,
		Source:  source,
		Message: msg,
	}
	e.logMu.Lock()
	if len(e.logRing) >= maxLogRing {
		copy(e.logRing, e.logRing[1:])
		e.logRing[len(e.logRing)-1] = entry
	} else {
		e.logRing = append(e.logRing, entry)
	}
	e.logMu.Unlock()

	log.Printf("[%s] [%s] %s", level, source, msg)
	e.bus.Publish(model.Event{Type: "log", Data: entry})
}

// ErrModemBusy is returned when an operation needs the modem while its port is
// in use for flashing or hardware detection.
var ErrModemBusy = errors.New("modem is busy (firmware flash, calibration or hardware detection in progress)")

// Start initializes and launches all hotspot subsystems.
func (e *Engine) Start(parentCtx context.Context) error {
	e.lifeMu.Lock()
	defer e.lifeMu.Unlock()
	if e.portHeld {
		return ErrModemBusy
	}
	if !e.opts.MockModem {
		// Started once: the picture stays up while the engine restarts.
		e.screenOnce.Do(func() { go e.screen.Run(parentCtx) })
	}
	if err := e.start(parentCtx); err != nil {
		return err
	}
	// Also once: a new configuration must not disconnect a phone that is setting up
	// the hotspot through its own Wi-Fi.
	e.netOnce.Do(func() { e.startNetwork(parentCtx) })
	return nil
}

// Stop gracefully shuts down modem, gateway, OLED, and background loops.
func (e *Engine) Stop() {
	e.endCalibration()
	e.lifeMu.Lock()
	defer e.lifeMu.Unlock()
	e.stopping = e.portHeld
	e.stop()
	e.wifiAPController().Stop()
}

// holdPort stops the engine and reserves the modem's serial port until
// releasePort. Restarts are refused in between.
func (e *Engine) holdPort() error {
	e.lifeMu.Lock()
	defer e.lifeMu.Unlock()
	if e.portHeld {
		return ErrModemBusy
	}
	e.portHeld = true
	e.stop()
	return nil
}

// releasePort restarts the engine, unless Stop was called in the meantime.
func (e *Engine) releasePort() {
	e.lifeMu.Lock()
	defer e.lifeMu.Unlock()
	e.portHeld = false
	if !e.quietSince.IsZero() {
		e.quietSince = time.Now() // a calibration counts as activity
	}
	if e.stopping {
		e.stopping = false
		return
	}
	if err := e.start(context.Background()); err != nil {
		e.logf("ERROR", "engine", "Failed to restart engine: %v", err)
	}
}

// start requires lifeMu.
func (e *Engine) start(parentCtx context.Context) error {
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return nil
	}
	cfg := e.cloneConfigLocked()
	e.mu.Unlock()
	e.logMin.Store(logRank(cfg.Log.Level))
	e.link.counters.EngineStarts.Add(1)

	setMemoryUse(cfg)

	ctx, cancel := context.WithCancel(parentCtx)

	// 1. RSSI mapping
	rssiMap, err := rssi.LoadFile(cfg.Modem.RSSIMappingFile)
	if errors.Is(err, fs.ErrNotExist) {
		e.logf("INFO", "rssi", "Using the built-in RSSI table")
	} else if err != nil {
		e.logf("WARN", "rssi", "Using default MMDVM_HS RSSI table (%v)", err)
	} else {
		e.logf("INFO", "rssi", "Loaded RSSI mapping table")
	}

	// 2. DMR ID lookup (load asynchronously so hotspot boots instantaneously)
	lookup := dmrid.NewLookup(cfg.DMR.DMRIdFile)
	if cfg.DMR.DMRIdFile != "" {
		go func() {
			start := time.Now()
			if err := lookup.Load(); errors.Is(err, fs.ErrNotExist) {
				e.logf("INFO", "dmrid", "No DMR ID list yet")
				return
			} else if err != nil {
				e.logf("WARN", "dmrid", "Could not load %s: %v", cfg.DMR.DMRIdFile, err)
				return
			}
			e.logf("INFO", "dmrid", "Loaded %d DMR IDs in %s", lookup.Count(), time.Since(start).Round(time.Millisecond))
			e.refreshDMRNames()
			releaseMemory(cfg)
		}()
	}

	// 3. OLED Display
	oledBus := e.opts.OLEDBus
	if oledBus == nil && e.opts.DisableI2C {
		oledBus = display.NopBus{}
	}
	oled := display.New(cfg.OLED, oledBus)
	if cfg.OLED.Enable {
		if err := oled.Open(); err != nil {
			e.logf("WARN", "oled", "OLED init failed on %s (continuing without a display): %v", cfg.OLED.I2CBus, err)
		} else {
			e.logf("INFO", "oled", "OLED Type=%d initialized on %s (0x%02X)", cfg.OLED.Type, cfg.OLED.I2CBus, cfg.OLED.I2CAddress)
		}
	}
	si := sysinfo.Collect()
	oled.SetProfile(e.shownProfile(cfg))
	oled.SetModes(enabledModes(cfg))
	oled.SetUpdate(e.updates.Available())
	oled.SetInfo(cfg.General.Callsign, cfg.Info.RXFrequency, cfg.Info.TXFrequency, cfg.DMR.ColorCode, cfg.General.Duplex, si.IPAddress, "Starting...")
	oled.SetCPUTemp(si.CPUTempC)
	oled.SetSetup(e.oledSetup(cfg))
	oled.ShowSplash(3 * time.Second)
	oled.Tick()

	// 4. MMDVM Modem
	modemCfg := cfg
	if e.opts.MockModem {
		modemCfg.Modem.Protocol = "mock"
	}
	m := modem.New(modemCfg, e.opts.ModemTx)
	m.SetDebugHandler(func(msg string) {
		level := "DEBUG"
		if strings.HasPrefix(msg, "MMDVM NAK") {
			level = "WARN" // the modem rejected a command, e.g. a blocked frequency
		}
		e.logf(level, "modem", "%s", msg)
	})
	// Until the hotspot is set up, the modem stays closed and nothing connects.
	silent := e.needsSetup(cfg)
	if silent {
		e.logf("WARN", "setup", "Callsign, DMR ID and frequency are not set yet; the transmitter and all networks stay off")
	} else if err := m.Open(); err != nil {
		e.logf("ERROR", "modem", "Failed to open MMDVM modem on %s: %v", modemCfg.Modem.Port, err)
		oled.SetMessage("MODEM ERROR", modemCfg.Modem.Port)
		oled.Tick()
	} else {
		ms := m.Status()
		e.logf("INFO", "modem", "Opened MMDVM v%d: %s", ms.ProtocolVersion, ms.Firmware)
		e.logf("INFO", "modem", "%s", m.Tuning())
		oled.SetInfo(cfg.General.Callsign, cfg.Info.RXFrequency, cfg.Info.TXFrequency, cfg.DMR.ColorCode, cfg.General.Duplex, si.IPAddress, ms.Firmware)
		if cfg.DMR.Enable && !cfg.Modes.Any() {
			if err := m.SetMode(modem.ModeDMR); err != nil {
				e.logf("WARN", "modem", "SetMode(DMR) failed: %v", err)
			}
		}
	}

	// 5. DMR Multi-Network Gateway & Talkgroup Name Directories
	gw := network.NewGateway(cfg, e.bus)
	tgMgr := e.tgLists
	tgMgr.UpdateNetworks(cfg.Networks)
	if !silent {
		go tgMgr.Run(ctx, e.logTGLists, persist.SaveFile, e.refreshDMRNames)
	}

	// 6. DMR RF/Net Controller
	var gate *dmrGate
	var dmrIO dmr.ModemIO = m
	if cfg.Modes.Any() {
		gate = &dmrGate{Modem: m}
		dmrIO = gate
	}
	dmrCtrl := dmr.NewController(cfg, dmrIO, lookup, rssiMap, e.bus, func(frame *model.DMRFrame) {
		gw.WriteRF(frame)
	})
	dmrCtrl.SetTGResolver(tgMgr.Resolve)
	dmrCtrl.SetRFNetwork(gw.RFNetwork)
	dmrCtrl.SetTargetDisplay(tgMgr.WithoutPrefix)
	gw.OnNetFrame(func(frame *model.DMRFrame) {
		if gate != nil && gate.closed.Load() {
			return // another mode has the modem
		}
		dmrCtrl.WriteNetFrame(frame)
	})
	gw.OnProblem(func(network, problem string) {
		e.logf("WARN", "network", "%s: not connected: %s", network, problem)
	})
	gw.OnBeacon(func() {
		e.logf("INFO", "dmr", "Network beacon requested")
	})

	// 7. The other digital modes
	nxdnIDs := dmrid.NewLookup(modeFile(cfg, "nxdn.csv"))
	calls := newCallLog(e.bus, lookup, nxdnIDs, callCard(cfg))
	e.hosts.Configure(cfg)
	var modes *modeSet
	if !silent {
		modes = e.newModes(cfg, m, gate, rssiMap, calls)
	}
	if modes != nil {
		if cfg.DMR.Enable {
			modes.arb.dmr = dmrCtrl
		}
		go calls.run(ctx)
		modes.start(ctx, e.logf)
	}
	if cfg.Modes.NXDN.Enable && !silent {
		go e.keepNXDNIDs(ctx, nxdnIDs, modeFile(cfg, "nxdn.csv"), cfg.DMR.DMRIdReloadHrs)
	}
	if !silent {
		go e.hosts.Run(ctx, hosts.Wanted(cfg), func(level, format string, args ...any) {
			e.logf(level, "hosts", format, args...)
		}, persist.SaveFile)
	}

	if silent {
		// nothing to connect yet
	} else if !cfg.DMR.Enable && modes != nil {
		e.logf("INFO", "network", "DMR is off; its networks are not connected")
	} else if err := gw.Start(ctx); err != nil {
		e.logf("ERROR", "network", "Gateway start error: %v", err)
	} else {
		enabledCount := 0
		for _, n := range cfg.Networks {
			if n.Enabled {
				enabledCount++
			}
		}
		e.logf("INFO", "network", "DMR Gateway started (%d/%d networks enabled)", enabledCount, len(cfg.Networks))
	}

	loopDone := make(chan struct{})
	e.mu.Lock()
	e.rssiMap = rssiMap
	e.dmrIDs = lookup
	e.modem = m
	e.dmrCtrl = dmrCtrl
	e.gateway = gw
	e.modes = modes
	e.oled = oled
	e.initFeatureManagersLocked(cfg)
	e.runCtx = ctx
	e.runStop = cancel
	e.loopDone = loopDone
	e.started = true
	e.mu.Unlock()

	go e.runLoops(ctx, silent, m, dmrCtrl, modes, gw, oled, lookup, loopDone)
	if !silent && cfg.DMR.DMRIdFile != "" && cfg.DMR.DMRIdReloadHrs > 0 {
		go e.autoUpdateDMRIDs(ctx, cfg.DMR.DMRIdFile, cfg.DMR.DMRIdReloadHrs, lookup)
	}
	return nil
}

func (e *Engine) runLoops(
	ctx context.Context,
	silent bool, // the modem must stay closed
	m *modem.Modem,
	dmrCtrl *dmr.Controller,
	modes *modeSet,
	gw *network.Gateway,
	oled *display.OLED,
	lookup *dmrid.Lookup,
	done chan struct{},
) {
	defer close(done)

	// Dedicated 5ms real-time Modem + DMR RF goroutine (completely isolated from I2C OLED & disk I/O!)
	rfDone := make(chan struct{})
	linkErrs := make(chan string, 4)
	go func() {
		defer close(rfDone)
		if silent {
			return
		}
		e.runRF(ctx, m, dmrCtrl, modes, linkErrs)
	}()
	defer func() { <-rfDone }()

	// Subscribe to live slot/last_heard/network events (non-RT goroutine; safe for OLED I2C flushes)
	subID, subCh := e.bus.Subscribe(128)
	defer e.bus.Unsubscribe(subID)

	// 150ms OLED scroll / refresh ticker
	oledTicker := time.NewTicker(150 * time.Millisecond)
	defer oledTicker.Stop()

	// 5s telemetry & network status refresh ticker
	sysTicker := time.NewTicker(5 * time.Second)
	defer sysTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case ev, ok := <-subCh:
			if !ok {
				return
			}
			switch ev.Type {
			case "slot":
				if sa, ok := ev.Data.(model.SlotActivity); ok {
					oled.SetSlot(sa)
				}
			case "last_heard":
				if lh, ok := ev.Data.(model.LastHeardEntry); ok && !lh.Active {
					e.link.countCall(lh.Direction)
					e.noteCall(lh)
					if lh.Mode != "" {
						e.logf(string(lh.Direction), strings.ToLower(lh.Mode), "%s (%d) -> %s %d [%s] %.1fs loss=%.0f%% BER=%.1f%%",
							lh.SrcCallsign, lh.SrcID, lh.DstText, lh.DstID, lh.Network, lh.DurationSec, lh.LossPercent, lh.BERPercent)
						continue
					}
					e.logf(string(lh.Direction), "dmr", "TS%d %s (%d) -> TG %d [%s] %.1fs loss=%.0f%% BER=%.1f%%",
						lh.Slot, lh.SrcCallsign, lh.SrcID, lh.DstID, lh.Network, lh.DurationSec, lh.LossPercent, lh.BERPercent)
				}
			case "network":
				e.updateOLEDNetworkCount(gw, oled)
			}

		case msg := <-linkErrs:
			if msg == "" {
				oled.SetMessage("", "")
			} else {
				oled.SetMessage(msg, m.Status().Port)
			}

		case <-oledTicker.C:
			oled.Tick()

		case <-sysTicker.C:
			si := sysinfo.Collect()
			ms := m.Status()
			e.mu.RLock()
			cfg := e.cfg
			e.mu.RUnlock()
			ms.Slot1 = cfg.DMR.Slot1
			ms.Slot2 = cfg.DMR.Slot2
			oled.SetInfo(cfg.General.Callsign, cfg.Info.RXFrequency, cfg.Info.TXFrequency, cfg.DMR.ColorCode, cfg.General.Duplex, si.IPAddress, ms.Firmware)
			oled.SetCPUTemp(si.CPUTempC)
			oled.SetSetup(e.oledSetup(cfg))
			e.updateOLEDNetworkCount(gw, oled)
			e.bus.Publish(model.Event{Type: "modem", Data: ms})
		}
	}
}

// Delay before the first reconnect attempt, doubling up to modemRetryMax.
var modemRetryMin = 1 * time.Second

const modemRetryMax = 30 * time.Second

// runRF clocks the modem and DMR controller every 5ms and reconnects the modem
// whenever contact is lost. OLED text goes out through link ("" clears it),
// because I2C writes must not happen on this goroutine.
func (e *Engine) runRF(ctx context.Context, m *modem.Modem, dmrCtrl *dmr.Controller, modes *modeSet, link chan<- string) {
	notify := func(msg string) {
		select {
		case link <- msg:
		default:
		}
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()

	lastTick := time.Now()
	down := !m.Status().Connected
	checkAt := lastTick.Add(3 * time.Second) // when the modem has reported its modes
	if modes != nil && !down {
		if err := modes.arb.reset(); err != nil {
			e.logf("WARN", "modem", "Could not switch to idle: %v", err)
		}
	}
	morse := e.newMorse(m, dmrCtrl, modes)
	delay := modemRetryMin
	retryAt := lastTick.Add(delay)
	lastErr := ""

	for {
		var now time.Time
		select {
		case <-ctx.Done():
			return
		case now = <-ticker.C:
		}

		if down {
			if now.Before(retryAt) {
				continue
			}
			if err := m.Reopen(); err != nil {
				if err.Error() != lastErr { // log each distinct failure once, not every attempt
					lastErr = err.Error()
					e.logf("ERROR", "modem", "Modem not available, retrying: %v", err)
				}
				delay = min(delay*2, modemRetryMax)
				retryAt = time.Now().Add(delay)
				continue
			}
			ms := m.Status()
			e.logf("INFO", "modem", "Connected to MMDVM v%d: %s", ms.ProtocolVersion, ms.Firmware)
			e.logf("INFO", "modem", "%s", m.Tuning())
			if modes != nil {
				if err := modes.arb.reset(); err != nil {
					e.logf("WARN", "modem", "Could not switch to idle: %v", err)
				}
			} else if e.Config().DMR.Enable {
				if err := m.SetMode(modem.ModeDMR); err != nil {
					e.logf("WARN", "modem", "SetMode(DMR) failed: %v", err)
				}
			}
			notify("")
			down, lastErr, delay = false, "", modemRetryMin
			lastTick = time.Now()
			continue
		}

		elapsed := min(max(uint32(now.Sub(lastTick).Milliseconds()), 1), 100)
		lastTick = now
		if err := m.Clock(elapsed); err != nil {
			e.logf("ERROR", "modem", "Lost contact with modem: %v", err)
			notify("MODEM ERROR")
			down = true
			retryAt = time.Now().Add(delay)
			continue
		}
		if modes == nil {
			dmrCtrl.Clock()
			morse.tick(now)
			continue
		}
		modes.arb.tick(now, elapsed)
		morse.tick(now)
		if !checkAt.IsZero() && now.After(checkAt) {
			checkAt = time.Time{}
			modes.arb.missing = map[mode.ID]bool{}
			for _, id := range m.Unsupported() {
				modes.arb.missing[id] = true
				e.logf("WARN", "modem", "This modem firmware does not support %s", id)
			}
		}
	}
}

// keepNXDNIDs loads the list of NXDN IDs and downloads it if it is missing or old.
func (e *Engine) keepNXDNIDs(ctx context.Context, l *dmrid.Lookup, path string, hours int) {
	if err := l.Load(); err == nil {
		e.logf("INFO", "nxdn", "Loaded %d NXDN IDs", l.Count())
	}
	wait := 30 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = time.Hour
		if l.Count() > 0 && (hours <= 0 || path == "" || !dmrIDsDue(path, hours, time.Now())) || !e.idTries.allow("nxdn", l.Count()) {
			continue
		}
		n, err := l.UpdateFromURL(ctx, nxdnIDURL, persist.SaveFile)
		e.idTries.note("nxdn", err == nil || errors.Is(err, dmrid.ErrNotSaved))
		if err != nil {
			e.logf("WARN", "nxdn", "Could not update the NXDN IDs: %v", err)
		} else {
			e.logf("INFO", "nxdn", "Updated %d NXDN IDs", n)
		}
	}
}

func (e *Engine) refreshDMRNames() {
	e.mu.RLock()
	ctrl := e.dmrCtrl
	e.mu.RUnlock()
	if ctrl != nil {
		ctrl.RefreshNames()
	}
}

func (e *Engine) updateOLEDNetworkCount(gw *network.Gateway, oled *display.OLED) {
	if gw == nil || oled == nil {
		return
	}
	statuses := gw.Statuses()
	conn, total := 0, 0
	for _, s := range statuses {
		if s.Enabled {
			total++
			if s.Connected {
				conn++
			}
		}
	}
	oled.SetNetworks(conn, total)
}

// stop requires lifeMu.
func (e *Engine) stop() {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return
	}
	cancel := e.runStop
	done := e.loopDone
	m := e.modem
	gw := e.gateway
	modes := e.modes
	oled := e.oled
	e.started = false
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	if modes != nil {
		modes.stop()
	}
	if gw != nil {
		gw.Stop()
	}
	if m != nil {
		_ = m.WriteDMRStart(false)
		_ = m.SetMode(modem.ModeIdle)
		_ = m.Close()
	}
	if oled != nil {
		oled.SetMessage("MonsDVM", "Stopped")
		oled.Tick()
		_ = oled.Close()
	}
}

func (e *Engine) cloneConfigLocked() *config.Config { return cloneConfig(e.cfg) }

func cloneConfig(c *config.Config) *config.Config {
	cp := *c
	cp.Modes.Hosts = append([]config.HostConfig(nil), c.Modes.Hosts...)
	cp.Modes.POCSAG.WhiteList = append([]uint32(nil), c.Modes.POCSAG.WhiteList...)
	cp.Modes.POCSAG.BlackList = append([]uint32(nil), c.Modes.POCSAG.BlackList...)
	if c.Networks != nil {
		cp.Networks = make([]config.NetworkConfig, len(c.Networks))
		for i, n := range c.Networks {
			cp.Networks[i] = n
			cp.Networks[i].TGRewrites = append([]config.RewriteRule(nil), n.TGRewrites...)
			cp.Networks[i].PCRewrites = append([]config.RewriteRule(nil), n.PCRewrites...)
			cp.Networks[i].TypeRewrites = append([]config.RewriteRule(nil), n.TypeRewrites...)
			cp.Networks[i].SrcRewrites = append([]config.RewriteRule(nil), n.SrcRewrites...)
			cp.Networks[i].PassAllTG = append(config.SlotList(nil), n.PassAllTG...)
			cp.Networks[i].PassAllPC = append(config.SlotList(nil), n.PassAllPC...)
		}
	}
	return &cp
}

// --- web.Backend implementation ---

func (e *Engine) Status() model.FullStatus {
	e.mu.RLock()
	cfg := e.cfg
	m := e.modem
	modes := e.modes
	dmrCtrl := e.dmrCtrl
	gw := e.gateway
	tgMgr := e.tgLists
	lookup := e.dmrIDs
	e.mu.RUnlock()

	si := sysinfo.Collect()
	fsSt := persist.Detect()
	var ms model.ModemStatus
	if m != nil {
		ms = m.Status()
	}
	ms.Slot1 = cfg.DMR.Slot1
	ms.Slot2 = cfg.DMR.Slot2
	var slots [2]model.SlotActivity
	var lh []model.LastHeardEntry
	if dmrCtrl != nil {
		slots = dmrCtrl.Slots()
		lh = dmrCtrl.LastHeard()
	}
	e.recentMu.Lock()
	recent := e.recent
	e.recentMu.Unlock()
	if tgMgr != nil {
		for i := range recent {
			if recent[i].Last == nil {
				continue
			}
			c := *recent[i].Last
			c.DstShown = tgMgr.WithoutPrefix(calledFrom(c.Direction, c.Network), c.Slot, c.DstID, c.FLCO == "Private")
			if c.DstName == "" && c.DstID != 0 {
				c.DstName = tgMgr.Resolve(c.Network, c.Slot, c.DstID)
			}
			recent[i].Last = &c
		}
	}
	var nets []model.NetworkStatus
	if gw != nil {
		nets = gw.Statuses()
	}
	if tgMgr != nil {
		// Worked out again here, so a changed setting also shows on past calls.
		for i := range slots {
			s := &slots[i]
			s.DstShown = tgMgr.WithoutPrefix(calledFrom(s.Direction, s.Network), s.Slot, s.DstID, s.FLCO == "Private")
		}
		for i := range lh {
			e := &lh[i]
			e.DstShown = tgMgr.WithoutPrefix(calledFrom(e.Direction, e.Network), e.Slot, e.DstID, e.FLCO == "Private")
		}
		for i := range slots {
			if slots[i].Active && slots[i].DstName == "" && slots[i].DstID != 0 {
				slots[i].DstName = tgMgr.Resolve(slots[i].Network, slots[i].Slot, slots[i].DstID)
			}
		}
		for i := range lh {
			if lh[i].DstName == "" && lh[i].DstID != 0 {
				lh[i].DstName = tgMgr.Resolve(lh[i].Network, lh[i].Slot, lh[i].DstID)
			}
		}
		for i := range nets {
			if nets[i].Slot1TG != 0 && nets[i].Slot1TGName == "" {
				nets[i].Slot1TGName = tgMgr.ResolveNative(nets[i].Name, nets[i].Slot1TG)
			}
			if nets[i].Slot2TG != 0 && nets[i].Slot2TGName == "" {
				nets[i].Slot2TGName = tgMgr.ResolveNative(nets[i].Name, nets[i].Slot2TG)
			}
		}
	}
	if modes != nil {
		lh = modes.calls.apply(&slots, lh)
	}
	dmrCount := 0
	if lookup != nil {
		dmrCount = lookup.Count()
	}

	dmrUpdated := ""
	if fi, err := os.Stat(cfg.DMR.DMRIdFile); err == nil && dmrCount > 0 {
		dmrUpdated = fi.ModTime().Format(time.RFC3339)
	}
	tgUpdated := ""
	if t := tgMgr.Updated(); !t.IsZero() {
		tgUpdated = t.Format(time.RFC3339)
	}
	return model.FullStatus{
		System: model.SystemStatus{
			Hostname:  si.Hostname,
			Callsign:  cfg.General.Callsign,
			DMRId:     cfg.General.ID,
			Profile:   cfg.Profile.Name,
			ProfileID: cfg.Profile.ID,
			Profiles:  int(e.profileCount.Load()),
			Version:   e.opts.Version,
			Modes:     enabledModes(cfg),

			UpdateVersion: e.updates.Available(),

			IPAddress:  si.IPAddress,
			Interface:  si.Interface,
			CPUTempC:   si.CPUTempC,
			MemUsedMB:  si.MemUsedMB,
			MemTotalMB: si.MemTotalMB,
			ProcMemMB:  si.ProcMemMB,
			LoadAvg1:   si.LoadAvg1,
			UptimeSec:  si.UptimeSec,
			DMRIdCount: dmrCount,

			DMRIdUpdated: dmrUpdated,

			TGCount:     tgMgr.Count(),
			TGUpdated:   tgUpdated,
			OLEDEnabled: cfg.OLED.Enable,
			OLEDType:    cfg.OLED.Type,
			Screen:      e.screen.State(),
			FSMode:      string(fsSt.Mode),
			FSReadOnly:  fsSt.ReadOnly,
		},
		Modem:     ms,
		Slots:     slots,
		Networks:  nets,
		LastHeard: lh,
		Modes:     modeStatuses(modes, m),
		Recent:    recent,
	}
}

func (e *Engine) Config() *config.Config {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.cloneConfigLocked()
}

// calledFrom returns the network a call came from, "" for the radio.
func calledFrom(dir model.CallDirection, network string) string {
	if dir == model.DirRF {
		return ""
	}
	return network
}

// onlyDisplayDiffers reports whether two configurations are the same apart from
// what does not concern the radio: what the displays show, the profile's name,
// telemetry, remote management and updates.
func onlyDisplayDiffers(a, b *config.Config) bool {
	if a == b {
		return false // changed in place: what changed is unknown
	}
	x, y := *a, *b
	x.Profile.Name, y.Profile.Name = "", ""
	x.Screen, y.Screen = config.ScreenConfig{}, config.ScreenConfig{}
	x.Telemetry, y.Telemetry = config.TelemetryConfig{}, config.TelemetryConfig{}
	x.Remote, y.Remote = config.RemoteConfig{}, config.RemoteConfig{}
	x.Update, y.Update = config.UpdateConfig{}, config.UpdateConfig{}
	for _, c := range []*config.Config{&x, &y} {
		c.Networks = append([]config.NetworkConfig(nil), c.Networks...)
		for i := range c.Networks {
			c.Networks[i].HidePrefix = false
		}
	}
	xj, err1 := json.Marshal(&x)
	yj, err2 := json.Marshal(&y)
	return err1 == nil && err2 == nil && bytes.Equal(xj, yj)
}

func (e *Engine) SaveConfig(cfg *config.Config) error {
	if cfg == nil {
		return errors.New("nil config")
	}
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	active := e.activeProfile()
	if cfg.Profile.ID != "" && cfg.Profile.ID != active.ID {
		return web.ErrOtherProfile
	}
	cfg.Profile = active
	return e.saveConfig(cfg)
}

// saveConfig requires cfgMu.
func (e *Engine) saveConfig(cfg *config.Config) error {
	cfg.Normalize()
	ensureRemoteKey(cfg)

	// Display settings do not need a restart, nor do telemetry, updates and remote
	// management, where turning off must work at once. Apply them before
	// writing to the SD card, which can take 20 seconds on a Pi Zero.
	e.mu.Lock()
	old := e.cfg
	displayOnly := e.started && onlyDisplayDiffers(old, cfg)
	use := func(c *config.Config) {
		e.cfg = c
		e.tgLists.UpdateNetworks(c.Networks)
	}
	oled := e.oled
	if displayOnly {
		use(cfg)
	} else if cfg != old {
		early := *old
		early.Telemetry, early.Remote, early.Update = cfg.Telemetry, cfg.Remote, cfg.Update
		e.cfg = &early
	}
	live := e.cfg
	e.mu.Unlock()
	e.linkChanged()
	if displayOnly {
		oled.SetProfile(e.shownProfile(cfg))
	}

	if err := e.writeConfig(cfg); err != nil {
		if live != old {
			e.mu.Lock()
			use(old)
			e.mu.Unlock()
			e.linkChanged()
		}
		if displayOnly {
			oled.SetProfile(e.shownProfile(old))
		}
		return err
	}
	if displayOnly {
		e.logf("INFO", "config", "Configuration saved; no restart needed")
		return nil
	}
	e.logf("INFO", "config", "Configuration saved; restarting engine")
	return e.applyConfig(cfg)
}

// writeConfig writes the main configuration file. It requires cfgMu.
func (e *Engine) writeConfig(cfg *config.Config) error {
	if e.opts.ConfigPath == "" {
		return nil
	}
	file := cloneConfig(cfg) // SaveJSON changes what it writes, and others may read cfg by now
	return persist.WithWrite(func() error { return config.SaveJSON(e.opts.ConfigPath, file) })
}

// applyConfig restarts the engine with cfg, or lets it apply once the modem is
// released. It requires cfgMu.
func (e *Engine) applyConfig(cfg *config.Config) error {
	e.mu.Lock()
	if e.cfg.Profile.ID != cfg.Profile.ID {
		e.bm, e.tgif = nil, nil // they read their data files only when created
	}
	e.cfg = cfg
	e.initFeatureManagersLocked(cfg)
	oled := e.oled
	e.mu.Unlock()
	e.linkChanged()

	if oled != nil {
		oled.UpdateConfig(cfg.OLED)
	}
	if err := e.RestartEngine(); errors.Is(err, ErrModemBusy) {
		e.logf("INFO", "config", "Modem is busy; the new configuration applies when it is released")
	} else if err != nil {
		return err
	}
	return nil
}

func (e *Engine) RecentLogs(limit int) []model.LogEntry {
	e.logMu.RLock()
	defer e.logMu.RUnlock()
	n := len(e.logRing)
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]model.LogEntry, limit)
	copy(out, e.logRing[n-limit:])
	return out
}

func (e *Engine) Subscribe() (uint64, <-chan model.Event) {
	return e.bus.Subscribe(64)
}

func (e *Engine) Unsubscribe(id uint64) {
	e.bus.Unsubscribe(id)
}

func (e *Engine) SetNetworkEnabled(name string, enabled bool) error {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	e.mu.RLock()
	gw := e.gateway
	e.mu.RUnlock()
	if gw == nil {
		return errors.New("gateway not running")
	}
	if err := gw.SetNetworkEnabled(name, enabled); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			return web.ErrNotFound
		}
		return err
	}
	e.mu.Lock()
	cfg := e.cloneConfigLocked()
	for i := range cfg.Networks {
		if cfg.Networks[i].Name == name {
			cfg.Networks[i].Enabled = enabled
		}
	}
	e.cfg = cfg
	e.mu.Unlock()
	if err := e.writeConfig(cfg); err != nil {
		e.logf("WARN", "persist", "Network %s switched in RAM but SD commit failed: %v", name, err)
	}
	e.logf("INFO", "network", "Set network %s enabled=%v", name, enabled)
	return nil
}

func (e *Engine) UnlinkNetwork(name string, slot uint8) error {
	e.mu.RLock()
	gw := e.gateway
	e.mu.RUnlock()
	if gw == nil {
		return errors.New("gateway not running")
	}
	if err := gw.UnlinkNetwork(name, slot); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			return web.ErrNotFound
		}
		return err
	}
	e.logf("INFO", "network", "Sent TG 4000 unlink to %s on TS%d", name, slot)
	return nil
}

func (e *Engine) UpdateDMRIDs(ctx context.Context) (int, error) {
	e.mu.RLock()
	lookup := e.dmrIDs
	url := e.cfg.DMR.DMRIdURL
	cfg := e.cloneConfigLocked()
	e.mu.RUnlock()
	if lookup == nil {
		return 0, errors.New("DMR ID lookup not initialized")
	}
	if !e.idUpdateMu.TryLock() {
		return 0, errors.New("DMR ID update already in progress")
	}
	defer e.idUpdateMu.Unlock()
	e.logf("INFO", "dmrid", "Downloading latest DMR ID database from %s...", url)
	n, err := lookup.UpdateFromURL(ctx, url, persist.SaveFile)
	e.idTries.note("dmr", err == nil || errors.Is(err, dmrid.ErrNotSaved))
	if errors.Is(err, dmrid.ErrNotSaved) {
		e.logf("WARN", "dmrid", "%v", err)
	} else if err != nil {
		e.logf("ERROR", "dmrid", "DMR ID update failed: %v", err)
		return 0, err
	}
	e.logf("INFO", "dmrid", "Updated DMR ID database: %d records", n)
	releaseMemory(cfg)
	return n, nil
}

// UpdateTGLists downloads the talkgroup lists of the enabled networks now.
func (e *Engine) UpdateTGLists(ctx context.Context) (int, error) {
	counts, err := e.tgLists.RefreshNow(ctx, e.logTGLists, persist.SaveFile, e.refreshDMRNames)
	total := 0
	for _, n := range counts {
		total += n
	}
	return total, err
}

func (e *Engine) logTGLists(level, format string, args ...any) {
	e.logf(level, "tglist", format, args...)
}

// dmrIDsDue reports whether the database file is missing or older than hours,
// but at least the shortest interval of the settings.
func dmrIDsDue(path string, hours int, now time.Time) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	return now.Sub(fi.ModTime()) >= time.Duration(max(hours, config.MinListHours))*time.Hour
}

// listTries keeps automatic downloads apart, whatever goes wrong: a list that could
// not be saved is not downloaded again within the shortest interval, and a server that
// does not answer is asked less and less often.
type listTries struct {
	mu   sync.Mutex
	last map[string]listTry
}

type listTry struct {
	fails int
	next  time.Time
}

// allow is for a list with count entries in memory.
func (t *listTries) allow(name string, count int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	l := t.last[name]
	return !time.Now().Before(l.next) || l.fails == 0 && count == 0
}

func (t *listTries) note(name string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[string]listTry{}
	}
	l := listTry{next: time.Now().Add(config.MinListHours * time.Hour)}
	if !ok {
		l.fails = t.last[name].fails + 1
		l.next = time.Now().Add(min(time.Hour<<min(l.fails-1, 5), 24*time.Hour))
	}
	t.last[name] = l
}

// autoUpdateDMRIDs refreshes the DMR ID database when it is missing or old.
// It first waits for Wi-Fi, the clock and the initial load to settle.
func (e *Engine) autoUpdateDMRIDs(ctx context.Context, path string, hours int, lookup *dmrid.Lookup) {
	wait := 2 * time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = time.Hour
		if dmrIDsDue(path, hours, time.Now()) && e.idTries.allow("dmr", lookup.Count()) {
			_, _ = e.UpdateDMRIDs(ctx) // logs its own result
		}
	}
}

func (e *Engine) RestartEngine() error {
	e.lifeMu.Lock()
	defer e.lifeMu.Unlock()
	if e.portHeld {
		return ErrModemBusy
	}
	e.stop()
	return e.start(context.Background())
}

func (e *Engine) SystemPower(action string) error {
	e.lifeMu.Lock()
	busy := e.portHeld
	e.lifeMu.Unlock()
	if busy {
		return ErrModemBusy
	}
	if runtime.GOOS != "linux" {
		return fmt.Errorf("system %s is only supported on Linux", action)
	}
	var bin string
	switch action {
	case "reboot":
		bin = "/sbin/reboot"
	case "shutdown":
		bin = "/sbin/poweroff"
	default:
		return fmt.Errorf("invalid power action: %s", action)
	}
	e.logf("WARN", "system", "Executing %s in 1 second...", action)
	go func() {
		time.Sleep(1 * time.Second)
		e.Stop()
		if e.opts.System != nil {
			if err := e.opts.System.Power(action); err != nil {
				e.logf("ERROR", "system", "Could not %s: %v", action, err)
			}
			return
		}
		if _, err := os.Stat(bin); err == nil {
			_ = exec.Command(bin).Run()
		} else {
			_ = exec.Command(action).Run()
		}
	}()
	return nil
}

// screenView supplies the monitor with the home page's data.
func (e *Engine) screenView() screen.View {
	st := e.Status()
	cfg := e.Config()
	st.System.Profile = e.shownProfile(cfg)
	v := screen.View{Status: st, Light: cfg.Screen.Theme == "light", CPUPercent: -1,
		SaverAfter: time.Duration(cfg.Screen.SaverMinutes) * time.Minute}
	if p, ok := e.cpu.Percent(); ok {
		v.CPUPercent = p
	}
	v.Setup = e.screenSetup(cfg)
	return v
}
