// Portions of this file are a Go port of, or are derived from, DMRGateway
// (https://github.com/g4klx/DMRGateway):
//   DMRGateway.cpp
//
// Copyright (C) 2015-2021,2023-2026 Jonathan Naylor G4KLX
// Copyright (C) 2025-2026 Adrian Musceac YO8RZZ
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package network

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

type slotLockState struct {
	networkName string
	expiresAt   time.Time
}

type managedNetwork struct {
	name   string
	client *Client
	engine *RewriteEngine
}

// GatewayOptions overrides timing parameters (primarily for unit tests).
type GatewayOptions struct {
	PingInterval  time.Duration
	PongTimeout   time.Duration
	RetryInterval time.Duration
	MaxBackoff    time.Duration
	RFTimeout     time.Duration // Overrides cfg.DMR.RFTimeout when > 0
	NetTimeout    time.Duration // Overrides cfg.DMR.NetTimeout when > 0
}

// Gateway manages multiple simultaneous DMR Homebrew master Clients with
// DMRGateway rewrite routing and per-slot RF/Net active network locking.
type Gateway struct {
	bus  *model.EventBus
	opts GatewayOptions

	mu         sync.RWMutex
	cfg        *config.Config
	networks   []*managedNetwork
	rfTimeout  time.Duration
	netTimeout time.Duration
	slotLocks  [2]slotLockState
	onNetFrame func(*model.DMRFrame)
	onBeacon   func()
	onProblem  func(network, problem string)
	parentCtx  context.Context
	ctx        context.Context
	cancel     context.CancelFunc
	started    bool
}

// NewGateway creates a multi-network DMR Gateway from the unified Config.
// bus may be nil if event publishing is not needed.
func NewGateway(cfg *config.Config, bus *model.EventBus) *Gateway {
	return NewGatewayWithOptions(cfg, bus, GatewayOptions{})
}

// NewGatewayWithOptions creates a multi-network DMR Gateway with custom timing options.
func NewGatewayWithOptions(cfg *config.Config, bus *model.EventBus, opts GatewayOptions) *Gateway {
	g := &Gateway{
		bus:  bus,
		opts: opts,
	}
	g.applyConfigLocked(cfg)
	return g
}

func (g *Gateway) applyConfigLocked(cfg *config.Config) {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	g.cfg = cfg

	rfTimeout := time.Duration(cfg.DMR.RFTimeout) * time.Second
	if rfTimeout <= 0 {
		rfTimeout = 20 * time.Second
	}
	if g.opts.RFTimeout > 0 {
		rfTimeout = g.opts.RFTimeout
	}
	g.rfTimeout = rfTimeout

	netTimeout := time.Duration(cfg.DMR.NetTimeout) * time.Second
	if netTimeout <= 0 {
		netTimeout = 20 * time.Second
	}
	if g.opts.NetTimeout > 0 {
		netTimeout = g.opts.NetTimeout
	}
	g.netTimeout = netTimeout

	nets := make([]*managedNetwork, 0, len(cfg.Networks))
	for _, nc := range cfg.Networks {
		client := NewClient(ClientConfig{
			Network:       nc,
			RPTC:          RPTCConfigFromApp(cfg, nc),
			PingInterval:  g.opts.PingInterval,
			PongTimeout:   g.opts.PongTimeout,
			RetryInterval: g.opts.RetryInterval,
			MaxBackoff:    g.opts.MaxBackoff,
		})
		engine := NewRewriteEngine(nc)
		mn := &managedNetwork{
			name:   nc.Name,
			client: client,
			engine: engine,
		}
		client.OnFrame(func(f *model.DMRFrame) {
			g.handleNetFrame(mn, f)
		})
		var last atomic.Value // the problem that was reported, until it connects
		last.Store("")
		client.OnStateChange(func(st model.NetworkStatus) {
			if st.Connected || st.LastError != "" {
				if last.Swap(st.LastError) != st.LastError && st.LastError != "" {
					g.mu.RLock()
					fn := g.onProblem
					g.mu.RUnlock()
					if fn != nil {
						fn(nc.Name, st.LastError)
					}
				}
			}
			g.publishStatuses()
		})
		client.OnBeacon(func() {
			g.mu.RLock()
			fn := g.onBeacon
			g.mu.RUnlock()
			if fn != nil {
				fn()
			}
		})
		nets = append(nets, mn)
	}
	g.networks = nets
	g.slotLocks = [2]slotLockState{}
}

// Start begins connecting all configured networks.
func (g *Gateway) Start(ctx context.Context) error {
	g.mu.Lock()
	if g.started {
		g.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	g.parentCtx = ctx
	g.ctx = runCtx
	g.cancel = cancel
	g.started = true
	nets := append([]*managedNetwork(nil), g.networks...)
	g.mu.Unlock()

	for _, mn := range nets {
		if err := mn.client.Start(runCtx); err != nil {
			return err
		}
	}
	g.publishStatuses()
	return nil
}

// Stop gracefully shuts down all master connections.
func (g *Gateway) Stop() {
	g.mu.Lock()
	if !g.started {
		g.mu.Unlock()
		return
	}
	cancel := g.cancel
	nets := append([]*managedNetwork(nil), g.networks...)
	g.started = false
	g.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	for _, mn := range nets {
		mn.client.Stop()
	}
	g.publishStatuses()
}

// Reload stops existing network clients, applies the new configuration, and restarts if running.
func (g *Gateway) Reload(cfg *config.Config) error {
	g.mu.Lock()
	wasStarted := g.started
	oldCancel := g.cancel
	oldNets := append([]*managedNetwork(nil), g.networks...)
	parentCtx := g.parentCtx
	g.mu.Unlock()

	if wasStarted {
		if oldCancel != nil {
			oldCancel()
		}
		for _, mn := range oldNets {
			mn.client.Stop()
		}
	}

	g.mu.Lock()
	g.applyConfigLocked(cfg)
	var newNets []*managedNetwork
	var runCtx context.Context
	if wasStarted {
		if parentCtx == nil {
			parentCtx = context.Background()
		}
		runCtx, g.cancel = context.WithCancel(parentCtx)
		g.ctx = runCtx
		newNets = append([]*managedNetwork(nil), g.networks...)
	}
	g.mu.Unlock()

	if wasStarted {
		for _, mn := range newNets {
			if err := mn.client.Start(runCtx); err != nil {
				return err
			}
		}
	}
	g.publishStatuses()
	return nil
}

// OnNetFrame registers the callback invoked when a network frame passes its Net->RF rewrite rules.
func (g *Gateway) OnNetFrame(fn func(*model.DMRFrame)) {
	g.mu.Lock()
	g.onNetFrame = fn
	g.mu.Unlock()
}

// OnProblem registers the callback that learns why a network is not connected, once for
// each new reason.
func (g *Gateway) OnProblem(fn func(network, problem string)) {
	g.mu.Lock()
	g.onProblem = fn
	g.mu.Unlock()
}

// OnBeacon registers the callback invoked when any master requests an RF beacon (RPTSBKN).
func (g *Gateway) OnBeacon(fn func()) {
	g.mu.Lock()
	g.onBeacon = fn
	g.mu.Unlock()
}

// matchRF finds the network for a frame from the radio and rewrites the frame
// for it. Explicit rules of all networks come before their pass-all rules.
func matchRF(nets []*managedNetwork, f *model.DMRFrame) *managedNetwork {
	for _, mn := range nets {
		if mn.client.IsEnabled() && mn.engine.ProcessRFExplicit(f) {
			return mn
		}
	}
	for _, mn := range nets {
		if mn.client.IsEnabled() && mn.engine.ProcessRFPassAll(f) {
			return mn
		}
	}
	return nil
}

// RFNetwork names the network that a call from the radio goes to. It returns ""
// if no network takes the call or the timeslot is reserved for another one.
func (g *Gateway) RFNetwork(slot uint8, srcID, dstID uint32, flco model.FLCO) string {
	if slot != 1 && slot != 2 {
		return ""
	}
	g.mu.RLock()
	nets := append([]*managedNetwork(nil), g.networks...)
	lock := g.slotLocks[slot-1]
	g.mu.RUnlock()

	f := model.DMRFrame{SlotNo: slot, SrcID: srcID, DstID: dstID, FLCO: flco, DataType: model.DTVoiceLCHeader}
	mn := matchRF(nets, &f)
	if mn == nil || lock.networkName != "" && lock.networkName != mn.name && time.Now().Before(lock.expiresAt) {
		return ""
	}
	return mn.name
}

// WriteRF routes an RF DMRFrame through enabled networks using DMRGateway's two-pass
// rewrite matching (Pass 1: explicit TG/PC/Type rewrites across all networks;
// Pass 2: PassAllTG/PassAllPC across all networks) and enforces per-slot active
// network locking with RFTimeout. Returns true if routed to a network.
func (g *Gateway) WriteRF(frame *model.DMRFrame) bool {
	if frame == nil || (frame.SlotNo != 1 && frame.SlotNo != 2) {
		return false
	}

	g.mu.RLock()
	nets := append([]*managedNetwork(nil), g.networks...)
	rfTimeout := g.rfTimeout
	g.mu.RUnlock()

	// Work on a copy so caller's frame is never mutated.
	f := *frame

	matched := matchRF(nets, &f)
	if matched == nil {
		return false
	}

	// Always allow an explicit TG/PC 4000 disconnect to preempt a locked slot.
	isUnlink := f.DstID == 4000
	if !g.acquireSlot(frame.SlotNo, matched.name, rfTimeout, isUnlink) {
		return false
	}

	f.NetworkName = matched.name
	if err := matched.client.Write(&f); err != nil {
		return false
	}
	if isUnlink && f.DataType == model.DTTerminatorWithLC {
		g.releaseSlot(frame.SlotNo)
	}
	return true
}

func (g *Gateway) handleNetFrame(mn *managedNetwork, frame *model.DMRFrame) {
	if frame == nil || !mn.client.IsEnabled() {
		return
	}
	f := *frame
	if !mn.engine.ProcessNet(&f) {
		return
	}
	if f.SlotNo != 1 && f.SlotNo != 2 {
		return
	}

	g.mu.RLock()
	netTimeout := g.netTimeout
	fn := g.onNetFrame
	g.mu.RUnlock()

	if !g.acquireSlot(f.SlotNo, mn.name, netTimeout, false) {
		return
	}

	f.NetworkName = mn.name
	if fn != nil {
		fn(&f)
	}
}

func (g *Gateway) acquireSlot(slot uint8, netName string, timeout time.Duration, forceRF bool) bool {
	if slot != 1 && slot != 2 {
		return false
	}
	now := time.Now()
	idx := slot - 1

	g.mu.Lock()
	defer g.mu.Unlock()

	lock := &g.slotLocks[idx]
	if !forceRF && lock.networkName != "" && lock.networkName != netName && now.Before(lock.expiresAt) {
		return false
	}
	lock.networkName = netName
	lock.expiresAt = now.Add(timeout)
	return true
}

func (g *Gateway) releaseSlot(slot uint8) {
	if slot != 1 && slot != 2 {
		return
	}
	g.mu.Lock()
	g.slotLocks[slot-1].networkName = ""
	g.slotLocks[slot-1].expiresAt = time.Time{}
	g.mu.Unlock()
}

// Statuses returns the live NetworkStatus of all configured networks in config order.
func (g *Gateway) Statuses() []model.NetworkStatus {
	g.mu.RLock()
	nets := append([]*managedNetwork(nil), g.networks...)
	g.mu.RUnlock()

	out := make([]model.NetworkStatus, 0, len(nets))
	for _, mn := range nets {
		out = append(out, mn.client.Status())
	}
	return out
}

// SetNetworkEnabled enables or disables a configured network by name at runtime.
func (g *Gateway) SetNetworkEnabled(name string, enabled bool) error {
	mn, err := g.findNetwork(name)
	if err != nil {
		return err
	}
	mn.client.SetEnabled(enabled)
	g.publishStatuses()
	return nil
}

// UnlinkNetwork sends a TG 4000 unlink sequence on the specified network and timeslot.
func (g *Gateway) UnlinkNetwork(name string, slot uint8) error {
	mn, err := g.findNetwork(name)
	if err != nil {
		return err
	}
	return mn.client.SendUnlink(slot)
}

// SendDynamicTG activates a dynamic TG (or private control ID) on the specified network and slot.
func (g *Gateway) SendDynamicTG(name string, slot uint8, tg uint32, isPrivate bool) error {
	mn, err := g.findNetwork(name)
	if err != nil {
		return err
	}
	return mn.client.SendDynamicTG(slot, tg, isPrivate)
}

func (g *Gateway) findNetwork(name string) (*managedNetwork, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	for _, mn := range g.networks {
		if mn.name == name {
			return mn, nil
		}
	}
	return nil, fmt.Errorf("network: unknown network %q", name)
}

func (g *Gateway) publishStatuses() {
	if g.bus == nil {
		return
	}
	g.bus.Publish(model.Event{
		Type: "network",
		Data: g.Statuses(),
	})
}
