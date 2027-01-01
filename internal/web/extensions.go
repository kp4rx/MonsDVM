package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"monsdvm/internal/brandmeister"
	"monsdvm/internal/flasher"
	"monsdvm/internal/hardware"
	"monsdvm/internal/tgif"
	"monsdvm/internal/wifi"
)

const maxFirmwareUploadBytes = 2 << 20 // 2 MiB (STM32F1/F4 firmware is typically 64-512 KB)

// FlashStatus describes stm32flash availability and active/last flash job state.
type FlashStatus struct {
	Available        bool             `json:"available"`
	Mock             bool             `json:"mock"`
	ToolPath         string           `json:"tool_path,omitempty"`
	Port             string           `json:"port"`
	Boot0Pin         int              `json:"boot0_pin"`
	ResetPin         int              `json:"reset_pin"`
	AutoSwapPolarity bool             `json:"auto_swap_polarity"`
	Flashing         bool             `json:"flashing"`
	Progress         flasher.Progress `json:"progress"`
}

// FlashRequest holds optional overrides when triggering a modem flash.
type FlashRequest struct {
	Port             string
	Boot0Pin         int
	ResetPin         int
	AutoSwapPolarity bool
	Verify           bool
	Unlock           bool
	SkipVectorCheck  bool
}

// BrandMeisterBackend is optionally implemented by Backend for BM API v2 Self-Care.
type BrandMeisterBackend interface {
	BMProfile(ctx context.Context) (*brandmeister.Profile, error)
	BMLinkStatic(ctx context.Context, slot uint8, tg uint32) error
	BMDropStatic(ctx context.Context, slot uint8, tg uint32) error
	BMDropDynamic(ctx context.Context, slot uint8) error
	BMDropQSO(ctx context.Context, slot uint8) error
	BMAddFavorite(ctx context.Context, slot uint8, tg uint32, linkNow bool) error
	BMRemoveFavorite(ctx context.Context, slot uint8, tg uint32, dropNow bool) error
	BMLinkAllFavorites(ctx context.Context) error
	BMDropAllStatic(ctx context.Context, clearFavorites bool) error
}

// TGIFBackend is optionally implemented by Backend for TGIF API Self-Care.
type TGIFBackend interface {
	TGIFSession(ctx context.Context) (*tgif.Session, error)
	TGIFLink(ctx context.Context, slot uint8, tg uint32) error
	TGIFUnlink(ctx context.Context, slot uint8) error
	TGIFStatic(ctx context.Context, fresh bool) (*tgif.Static, error)
	TGIFLinkStatic(ctx context.Context, slot uint8, tg uint32) error
	TGIFDropStatic(ctx context.Context, slot uint8, tg uint32) error
}

// WiFiBackend is optionally implemented by Backend for Wi-Fi management.
type WiFiBackend interface {
	WiFiStatus(ctx context.Context) (wifi.Status, error)
	WiFiScan(ctx context.Context) ([]wifi.ScanResult, error)
	WiFiSaved() ([]wifi.SavedNetwork, error)
	WiFiAddOrUpdate(ctx context.Context, req wifi.AddNetworkRequest) error
	WiFiDelete(ctx context.Context, ssid string) error
	WiFiConnect(ctx context.Context, ssid string) error
	WiFiSetCountry(ctx context.Context, country string) error
}

// WiFiAPBackend is optionally implemented by Backend for Auto-AP Captive Portal management.
type WiFiAPBackend interface {
	WiFiAPStatus() wifi.APStatus
	WiFiAPUpdateConfig(cfg wifi.APConfig) (wifi.APStatus, error)
	WiFiAPStart(ctx context.Context) error
	WiFiAPStop(ctx context.Context) error
	WiFiPortalScan(ctx context.Context) []wifi.ScanResult
	WiFiPortalConnect(ctx context.Context, req wifi.AddNetworkRequest) error
}

// FlasherBackend is optionally implemented by Backend for STM32 firmware flashing.
type FlasherBackend interface {
	FlashStatus() FlashStatus
	FlashModem(ctx context.Context, imageBytes []byte, req FlashRequest) (*flasher.Result, error)
}

// HardwarePresetsResponse is returned by GET /api/hardware/presets.
type HardwarePresetsResponse struct {
	Boards         []hardware.BoardPreset   `json:"boards"`
	Categories     []string                 `json:"categories"`
	Displays       []hardware.DisplayPreset `json:"displays"`
	CurrentBoard   string                   `json:"current_board"`
	CurrentDisplay string                   `json:"current_display"`
}

// ApplyHardwareRequest is the payload for POST /api/hardware/apply.
type ApplyHardwareRequest struct {
	BoardID         string `json:"board_id"`
	DisplayID       string `json:"display_id,omitempty"`
	PreserveOffsets bool   `json:"preserve_offsets"`
	PreserveDisplay bool   `json:"preserve_display"`
}

// DetectedHardwareItem describes a probed serial modem and its best preset match.
type DetectedHardwareItem struct {
	Port            string                `json:"port"`
	Speed           int                   `json:"speed"`
	ProtocolVersion uint8                 `json:"protocol_version"`
	Firmware        string                `json:"firmware"`
	HWType          string                `json:"hw_type"`
	MatchedBoard    *hardware.BoardPreset `json:"matched_board,omitempty"`
}

// HardwareBackend is optionally implemented by Backend for board/LCD preset management and auto-detection.
type HardwareBackend interface {
	HardwarePresets() HardwarePresetsResponse
	ApplyHardware(req ApplyHardwareRequest) (hardware.BoardPreset, *hardware.DisplayPreset, error)
	DetectHardware(ctx context.Context) ([]DetectedHardwareItem, error)
}

func (s *Server) registerExtensionRoutes(mux *http.ServeMux) {
	// BrandMeister API v2 Self-Care
	mux.HandleFunc("GET /api/bm/profile", s.handleBMProfile)
	mux.HandleFunc("POST /api/bm/static", s.changesSelfCare(s.handleBMLinkStatic))
	mux.HandleFunc("DELETE /api/bm/static/{slot}/{tg}", s.changesSelfCare(s.handleBMDropStatic))
	mux.HandleFunc("POST /api/bm/drop-dynamic", s.changesSelfCare(s.handleBMDropDynamic))
	mux.HandleFunc("POST /api/bm/drop-qso", s.changesSelfCare(s.handleBMDropQSO))
	mux.HandleFunc("POST /api/bm/favorites", s.changesSelfCare(s.handleBMAddFavorite))
	mux.HandleFunc("DELETE /api/bm/favorites/{slot}/{tg}", s.changesSelfCare(s.handleBMRemoveFavorite))
	mux.HandleFunc("POST /api/bm/favorites/link-all", s.changesSelfCare(s.handleBMLinkAllFavorites))
	mux.HandleFunc("POST /api/bm/static/drop-all", s.changesSelfCare(s.handleBMDropAllStatic))

	// TGIF API Self-Care
	mux.HandleFunc("GET /api/tgif/session", s.handleTGIFSession)
	mux.HandleFunc("POST /api/tgif/link", s.changesSelfCare(s.handleTGIFLink))
	mux.HandleFunc("POST /api/tgif/unlink", s.changesSelfCare(s.handleTGIFUnlink))
	mux.HandleFunc("GET /api/tgif/static", s.handleTGIFStatic)
	mux.HandleFunc("POST /api/tgif/static", s.handleTGIFLinkStatic)
	mux.HandleFunc("DELETE /api/tgif/static/{slot}/{tg}", s.handleTGIFDropStatic)

	// Wi-Fi Manager
	mux.HandleFunc("GET /api/reflectors/{list}", s.handleReflectors)
	mux.HandleFunc("POST /api/reflectors/{list}/refresh", s.handleReflectors)
	mux.HandleFunc("GET /api/lists", s.handleLists)
	mux.HandleFunc("POST /api/lists/refresh", s.handleLists)
	mux.HandleFunc("POST /api/modes/{mode}/link", s.handleModeLink)
	mux.HandleFunc("GET /api/modes/pages", s.handlePages)

	mux.HandleFunc("GET /api/wifi/status", s.handleWiFiStatus)
	mux.HandleFunc("GET /api/wifi/scan", s.handleWiFiScan)
	mux.HandleFunc("GET /api/wifi/networks", s.handleWiFiSaved)
	mux.HandleFunc("POST /api/wifi/networks", s.handleWiFiAdd)
	mux.HandleFunc("DELETE /api/wifi/networks/{ssid}", s.handleWiFiDelete)
	mux.HandleFunc("POST /api/wifi/connect", s.handleWiFiConnect)
	mux.HandleFunc("POST /api/wifi/country", s.handleWiFiCountry)

	// Setup Captive Portal & Auto-AP Fallback
	s.registerPortalRoutes(mux)

	// STM32 Modem Firmware Flasher
	mux.HandleFunc("GET /api/flasher/status", s.handleFlasherStatus)
	mux.HandleFunc("POST /api/flasher/flash", s.handleFlasherFlash)

	// Hardware & LCD Presets + Auto-Detection
	mux.HandleFunc("GET /api/hardware/presets", s.handleHardwarePresets)
	mux.HandleFunc("POST /api/hardware/apply", s.handleHardwareApply)
	mux.HandleFunc("POST /api/hardware/detect", s.handleHardwareDetect)
}

// --- BrandMeister handlers ---

func (s *Server) bmBackend(w http.ResponseWriter) (BrandMeisterBackend, bool) {
	b, ok := s.backend.(BrandMeisterBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "BrandMeister self-care not enabled")
		return nil, false
	}
	return b, true
}

func (s *Server) handleBMProfile(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bmBackend(w)
	if !ok {
		return
	}
	s.selfCare(w, r, &s.bmAnswer, func() (any, error) { return b.BMProfile(r.Context()) })
}

func (s *Server) handleBMLinkStatic(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bmBackend(w)
	if !ok {
		return
	}
	var body struct {
		Slot uint8  `json:"slot"`
		TG   uint32 `json:"tg"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.BMLinkStatic(r.Context(), body.Slot, body.TG); err != nil {
		writeBMError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "slot": body.Slot, "tg": body.TG})
}

func (s *Server) handleBMDropStatic(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bmBackend(w)
	if !ok {
		return
	}
	slot, err1 := strconv.ParseUint(r.PathValue("slot"), 10, 8)
	tg, err2 := strconv.ParseUint(r.PathValue("tg"), 10, 32)
	if err1 != nil || err2 != nil {
		writeError(w, http.StatusBadRequest, "invalid slot or talkgroup")
		return
	}
	if err := b.BMDropStatic(r.Context(), uint8(slot), uint32(tg)); err != nil {
		writeBMError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "slot": slot, "tg": tg})
}

func (s *Server) handleBMDropDynamic(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bmBackend(w)
	if !ok {
		return
	}
	var body struct {
		Slot uint8 `json:"slot"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.BMDropDynamic(r.Context(), body.Slot); err != nil {
		writeBMError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "slot": body.Slot})
}

func (s *Server) handleBMDropQSO(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bmBackend(w)
	if !ok {
		return
	}
	var body struct {
		Slot uint8 `json:"slot"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.BMDropQSO(r.Context(), body.Slot); err != nil {
		writeBMError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "slot": body.Slot})
}

func (s *Server) handleBMAddFavorite(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bmBackend(w)
	if !ok {
		return
	}
	var body struct {
		Slot    uint8  `json:"slot"`
		TG      uint32 `json:"tg"`
		LinkNow bool   `json:"link_now"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.BMAddFavorite(r.Context(), body.Slot, body.TG, body.LinkNow); err != nil {
		writeBMError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleBMRemoveFavorite(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bmBackend(w)
	if !ok {
		return
	}
	slot, err1 := strconv.ParseUint(r.PathValue("slot"), 10, 8)
	tg, err2 := strconv.ParseUint(r.PathValue("tg"), 10, 32)
	if err1 != nil || err2 != nil {
		writeError(w, http.StatusBadRequest, "invalid slot or talkgroup")
		return
	}
	dropNow := r.URL.Query().Get("drop") == "1" || r.URL.Query().Get("drop") == "true"
	if err := b.BMRemoveFavorite(r.Context(), uint8(slot), uint32(tg), dropNow); err != nil {
		writeBMError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleBMLinkAllFavorites(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bmBackend(w)
	if !ok {
		return
	}
	if err := b.BMLinkAllFavorites(r.Context()); err != nil {
		writeBMError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleBMDropAllStatic(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bmBackend(w)
	if !ok {
		return
	}
	var body struct {
		ClearFavorites bool `json:"clear_favorites"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(&body)
	if err := b.BMDropAllStatic(r.Context(), body.ClearFavorites); err != nil {
		writeBMError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func writeBMError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, brandmeister.ErrMissingAPIKey):
		writeError(w, http.StatusPreconditionRequired, err.Error())
	case errors.Is(err, brandmeister.ErrInvalidSlot), errors.Is(err, brandmeister.ErrInvalidTG), errors.Is(err, brandmeister.ErrInvalidDMRID):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusBadGateway, err.Error())
	}
}

// --- TGIF handlers ---

func (s *Server) tgifBackend(w http.ResponseWriter) (TGIFBackend, bool) {
	b, ok := s.backend.(TGIFBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "TGIF self-care not enabled")
		return nil, false
	}
	return b, true
}

func (s *Server) handleTGIFSession(w http.ResponseWriter, r *http.Request) {
	b, ok := s.tgifBackend(w)
	if !ok {
		return
	}
	s.selfCare(w, r, &s.tgifAnswer, func() (any, error) { return b.TGIFSession(r.Context()) })
}

func (s *Server) handleTGIFLink(w http.ResponseWriter, r *http.Request) {
	b, ok := s.tgifBackend(w)
	if !ok {
		return
	}
	var body struct {
		Slot uint8  `json:"slot"`
		TG   uint32 `json:"tg"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.TGIFLink(r.Context(), body.Slot, body.TG); err != nil {
		if errors.Is(err, tgif.ErrInvalidSlot) || errors.Is(err, tgif.ErrInvalidTG) || errors.Is(err, tgif.ErrInvalidDMRID) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "slot": body.Slot, "tg": body.TG})
}

// handleTGIFStatic answers from memory. Only "?fresh=1" asks TGIF again, which does not
// want to be asked regularly.
func (s *Server) handleTGIFStatic(w http.ResponseWriter, r *http.Request) {
	b, ok := s.tgifBackend(w)
	if !ok {
		return
	}
	st, err := b.TGIFStatic(r.Context(), r.URL.Query().Get("fresh") == "1")
	if err != nil {
		writeTGIFError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleTGIFLinkStatic(w http.ResponseWriter, r *http.Request) {
	b, ok := s.tgifBackend(w)
	if !ok {
		return
	}
	var body struct {
		Slot uint8  `json:"slot"`
		TG   uint32 `json:"tg"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.TGIFLinkStatic(r.Context(), body.Slot, body.TG); err != nil {
		writeTGIFError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "slot": body.Slot, "tg": body.TG})
}

func (s *Server) handleTGIFDropStatic(w http.ResponseWriter, r *http.Request) {
	b, ok := s.tgifBackend(w)
	if !ok {
		return
	}
	slot, err1 := strconv.ParseUint(r.PathValue("slot"), 10, 8)
	tg, err2 := strconv.ParseUint(r.PathValue("tg"), 10, 32)
	if err1 != nil || err2 != nil {
		writeError(w, http.StatusBadRequest, "invalid slot or talkgroup")
		return
	}
	if err := b.TGIFDropStatic(r.Context(), uint8(slot), uint32(tg)); err != nil {
		writeTGIFError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "slot": slot, "tg": tg})
}

// writeTGIFError never answers 401 or 403: here they would mean the login of this page.
func writeTGIFError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	var se *tgif.StaticError
	switch {
	case errors.Is(err, tgif.ErrNoStaticToken):
		status = http.StatusPreconditionRequired
	case errors.Is(err, tgif.ErrInvalidSlot), errors.Is(err, tgif.ErrInvalidTG), errors.Is(err, tgif.ErrInvalidDMRID):
		status = http.StatusBadRequest
	case errors.As(err, &se) && (se.Status == http.StatusBadRequest || se.Status == http.StatusUnprocessableEntity):
		status = http.StatusBadRequest
	}
	writeError(w, status, err.Error())
}

func (s *Server) handleTGIFUnlink(w http.ResponseWriter, r *http.Request) {
	b, ok := s.tgifBackend(w)
	if !ok {
		return
	}
	var body struct {
		Slot uint8 `json:"slot"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.TGIFUnlink(r.Context(), body.Slot); err != nil {
		if errors.Is(err, tgif.ErrInvalidSlot) || errors.Is(err, tgif.ErrInvalidDMRID) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "slot": body.Slot})
}

// --- Wi-Fi handlers ---

func (s *Server) wifiBackend(w http.ResponseWriter) (WiFiBackend, bool) {
	b, ok := s.backend.(WiFiBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "Wi-Fi manager not enabled")
		return nil, false
	}
	return b, true
}

func (s *Server) handleWiFiStatus(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiBackend(w)
	if !ok {
		return
	}
	st, err := b.WiFiStatus(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleWiFiScan(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiBackend(w)
	if !ok {
		return
	}
	aps, err := b.WiFiScan(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if aps == nil {
		aps = []wifi.ScanResult{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"networks": aps})
}

func (s *Server) handleWiFiSaved(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiBackend(w)
	if !ok {
		return
	}
	saved, err := b.WiFiSaved()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if saved == nil {
		saved = []wifi.SavedNetwork{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"networks": saved})
}

func (s *Server) handleWiFiAdd(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiBackend(w)
	if !ok {
		return
	}
	var req wifi.AddNetworkRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.WiFiAddOrUpdate(r.Context(), req); err != nil {
		if errors.Is(err, wifi.ErrInvalidSSID) || errors.Is(err, wifi.ErrInvalidPSK) || errors.Is(err, wifi.ErrInvalidCountry) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "ssid": req.SSID})
}

func (s *Server) handleWiFiDelete(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiBackend(w)
	if !ok {
		return
	}
	ssid := r.PathValue("ssid")
	if err := b.WiFiDelete(r.Context(), ssid); err != nil {
		if errors.Is(err, wifi.ErrNetworkNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "ssid": ssid})
}

func (s *Server) handleWiFiConnect(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiBackend(w)
	if !ok {
		return
	}
	var body struct {
		SSID string `json:"ssid"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.WiFiConnect(r.Context(), body.SSID); err != nil {
		if errors.Is(err, wifi.ErrNetworkNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "ssid": body.SSID})
}

func (s *Server) handleWiFiCountry(w http.ResponseWriter, r *http.Request) {
	b, ok := s.wifiBackend(w)
	if !ok {
		return
	}
	var body struct {
		Country string `json:"country"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.WiFiSetCountry(r.Context(), body.Country); err != nil {
		if errors.Is(err, wifi.ErrInvalidCountry) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "country": strings.ToUpper(body.Country)})
}

// --- STM32 Flasher handlers ---

func (s *Server) flasherBackend(w http.ResponseWriter) (FlasherBackend, bool) {
	b, ok := s.backend.(FlasherBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "STM32 modem flasher not enabled")
		return nil, false
	}
	return b, true
}

func (s *Server) handleFlasherStatus(w http.ResponseWriter, _ *http.Request) {
	b, ok := s.flasherBackend(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, b.FlashStatus())
}

func (s *Server) handleFlasherFlash(w http.ResponseWriter, r *http.Request) {
	b, ok := s.flasherBackend(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFirmwareUploadBytes)
	if err := r.ParseMultipartForm(maxFirmwareUploadBytes); err != nil {
		writeError(w, http.StatusBadRequest, "invalid multipart upload: "+err.Error())
		return
	}
	file, _, err := r.FormFile("firmware")
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing 'firmware' file field")
		return
	}
	defer file.Close()

	imageBytes, err := io.ReadAll(io.LimitReader(file, maxFirmwareUploadBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read firmware upload: "+err.Error())
		return
	}

	req := FlashRequest{
		Port:             strings.TrimSpace(r.FormValue("port")),
		Verify:           r.FormValue("verify") != "false",
		AutoSwapPolarity: r.FormValue("auto_swap_polarity") != "false",
		Unlock:           r.FormValue("unlock") == "true" || r.FormValue("unlock") == "1",
		SkipVectorCheck:  r.FormValue("skip_vector_check") == "true" || r.FormValue("skip_vector_check") == "1",
	}
	if v, err := strconv.Atoi(r.FormValue("boot0_pin")); err == nil && v > 0 {
		req.Boot0Pin = v
	}
	if v, err := strconv.Atoi(r.FormValue("reset_pin")); err == nil && v > 0 {
		req.ResetPin = v
	}

	res, err := b.FlashModem(r.Context(), imageBytes, req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// --- Hardware & Display Preset handlers ---

func (s *Server) hardwareBackend(w http.ResponseWriter) (HardwareBackend, bool) {
	b, ok := s.backend.(HardwareBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "hardware presets not enabled")
		return nil, false
	}
	return b, true
}

func (s *Server) handleHardwarePresets(w http.ResponseWriter, _ *http.Request) {
	b, ok := s.hardwareBackend(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, b.HardwarePresets())
}

func (s *Server) handleHardwareApply(w http.ResponseWriter, r *http.Request) {
	b, ok := s.hardwareBackend(w)
	if !ok {
		return
	}
	var req ApplyHardwareRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.BoardID) == "" && strings.TrimSpace(req.DisplayID) == "" {
		writeError(w, http.StatusBadRequest, "board_id or display_id is required")
		return
	}
	board, disp, err := b.ApplyHardware(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"board":   board,
		"display": disp,
	})
}

func (s *Server) handleHardwareDetect(w http.ResponseWriter, r *http.Request) {
	b, ok := s.hardwareBackend(w)
	if !ok {
		return
	}
	items, err := b.DetectHardware(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []DetectedHardwareItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"detected": items})
}
