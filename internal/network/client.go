// Portions of this file are a Go port of, or are derived from, DMRGateway
// (https://github.com/g4klx/DMRGateway):
//   DMRNetwork.cpp
//
// Copyright (C) 2015-2018,2020-2021,2023,2025-2026 Jonathan Naylor G4KLX
// Copyright (C) 2025-2026 Adrian Musceac YO8RZZ
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package network

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

// Client connection states matching model.NetworkStatus.State.
const (
	StateDisconnected   = "disconnected"
	StateAuthenticating = "authenticating"
	StateConfiguring    = "configuring"
	StateConnected      = "connected"
)

type handshakeStage uint8

const (
	stageWaitingConnect handshakeStage = iota
	stageWaitingLogin
	stageWaitingAuth
	stageWaitingConfig
	stageWaitingOptions
	stageRunning
)

// ClientConfig configures a single DMR Homebrew master Client.
type ClientConfig struct {
	Network       config.NetworkConfig
	RPTC          RPTCConfig
	PingInterval  time.Duration // Default 5s
	PongTimeout   time.Duration // Default 30s
	RetryInterval time.Duration // Default 2s (initial reconnect/handshake retry)
	MaxBackoff    time.Duration // Default 30s
}

// Client implements the DMR Homebrew / MMDVM UDP protocol for a single master server.
type Client struct {
	cfg           ClientConfig
	rptcPkt       [RPTCLen]byte
	id            uint32
	pingInterval  time.Duration
	pongTimeout   time.Duration
	retryInterval time.Duration
	maxBackoff    time.Duration

	mu         sync.RWMutex
	conn       *net.UDPConn
	remoteAddr *net.UDPAddr
	stage      handshakeStage
	enabled    bool
	rttMs      float64
	lastPing   time.Time
	lastError  string
	slot1TG    uint32
	slot2TG    uint32
	txFrames   uint64
	rxFrames   uint64
	onFrame    func(*model.DMRFrame)
	onState    func(model.NetworkStatus)
	onBeacon   func()
	cancel     context.CancelFunc
	doneCh     chan struct{}
	started    bool
}

// NewClient creates a new DMR Homebrew master client.
func NewClient(cfg ClientConfig) *Client {
	id := cfg.RPTC.ID
	if id == 0 {
		id = cfg.Network.ID
		cfg.RPTC.ID = id
	}
	pingInt := cfg.PingInterval
	if pingInt <= 0 {
		pingInt = 5 * time.Second
	}
	pongTimeout := cfg.PongTimeout
	if pongTimeout <= 0 {
		pongTimeout = 30 * time.Second
	}
	retryInt := cfg.RetryInterval
	if retryInt <= 0 {
		retryInt = 2 * time.Second
	}
	maxBackoff := cfg.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = 30 * time.Second
	}

	return &Client{
		cfg:           cfg,
		rptcPkt:       BuildRPTC(cfg.RPTC),
		id:            id,
		pingInterval:  pingInt,
		pongTimeout:   pongTimeout,
		retryInterval: retryInt,
		maxBackoff:    maxBackoff,
		enabled:       cfg.Network.Enabled,
		stage:         stageWaitingConnect,
	}
}

// Name returns the configured network name.
func (c *Client) Name() string {
	return c.cfg.Network.Name
}

// OnFrame sets the callback invoked when a DMRD frame arrives from the master.
func (c *Client) OnFrame(fn func(*model.DMRFrame)) {
	c.mu.Lock()
	c.onFrame = fn
	c.mu.Unlock()
}

// OnStateChange sets the callback invoked whenever connection status changes.
func (c *Client) OnStateChange(fn func(model.NetworkStatus)) {
	c.mu.Lock()
	c.onState = fn
	c.mu.Unlock()
}

// OnBeacon sets the callback invoked when the master sends RPTSBKN.
func (c *Client) OnBeacon(fn func()) {
	c.mu.Lock()
	c.onBeacon = fn
	c.mu.Unlock()
}

// Start launches the client's background connection, handshake, keepalive, and receive loop.
func (c *Client) Start(ctx context.Context) error {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	c.doneCh = make(chan struct{})
	c.started = true
	c.mu.Unlock()

	go c.runLoop(runCtx)
	return nil
}

// Stop gracefully closes the master connection (sending RPTCL if connected) and waits for shutdown.
func (c *Client) Stop() {
	c.mu.Lock()
	if !c.started {
		c.mu.Unlock()
		return
	}
	cancel := c.cancel
	doneCh := c.doneCh
	c.mu.Unlock()

	cancel()
	<-doneCh

	c.mu.Lock()
	c.started = false
	c.mu.Unlock()
}

// SetEnabled enables or disables traffic processing for this client.
func (c *Client) SetEnabled(enabled bool) {
	c.mu.Lock()
	changed := c.enabled != enabled
	c.enabled = enabled
	c.mu.Unlock()
	if changed {
		c.notifyState()
	}
}

// IsEnabled reports whether this client is enabled.
func (c *Client) IsEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.enabled
}

// IsConnected reports whether the client has completed login/auth/config and is running.
func (c *Client) IsConnected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.stage == stageRunning
}

// Status returns a snapshot of the client's current NetworkStatus.
func (c *Client) Status() model.NetworkStatus {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.statusLocked()
}

func (c *Client) statusLocked() model.NetworkStatus {
	state := StateDisconnected
	switch c.stage {
	case stageWaitingLogin, stageWaitingAuth:
		state = StateAuthenticating
	case stageWaitingConfig, stageWaitingOptions:
		state = StateConfiguring
	case stageRunning:
		state = StateConnected
	}
	return model.NetworkStatus{
		Name:      c.cfg.Network.Name,
		Address:   c.cfg.Network.Address,
		Port:      c.cfg.Network.Port,
		Enabled:   c.enabled,
		State:     state,
		Connected: c.stage == stageRunning,
		RTTMs:     c.rttMs,
		LastPing:  c.lastPing,
		LastError: c.lastError,
		Slot1TG:   c.slot1TG,
		Slot2TG:   c.slot2TG,
		TXFrames:  c.txFrames,
		RXFrames:  c.rxFrames,
	}
}

func (c *Client) notifyState() {
	c.mu.RLock()
	fn := c.onState
	st := c.statusLocked()
	c.mu.RUnlock()
	if fn != nil {
		fn(st)
	}
}

// Write encodes and transmits a DMRFrame as a 55-byte DMRD packet to the master.
func (c *Client) Write(frame *model.DMRFrame) error {
	c.mu.Lock()
	if c.stage != stageRunning || c.conn == nil || c.remoteAddr == nil {
		c.mu.Unlock()
		return errors.New("network: client not connected")
	}
	conn := c.conn
	raddr := c.remoteAddr
	pkt := EncodeDMRD(frame, c.id)
	c.txFrames++
	tgChanged := c.updateSlotTGLocked(frame)
	c.mu.Unlock()
	if tgChanged {
		c.notifyState()
	}

	_, err := conn.WriteToUDP(pkt[:], raddr)
	return err
}

func (c *Client) updateSlotTGLocked(frame *model.DMRFrame) bool {
	if frame == nil || (frame.SlotNo != 1 && frame.SlotNo != 2) {
		return false
	}
	var next uint32
	switch {
	case frame.DstID == 4000 || frame.SrcID == 4000:
		next = 0
	case frame.FLCO == model.FLCOGroup && frame.DstID != 0 && frame.DstID != 9:
		next = frame.DstID
	default:
		return false
	}
	if frame.SlotNo == 1 {
		if c.slot1TG == next {
			return false
		}
		c.slot1TG = next
		return true
	}
	if c.slot2TG == next {
		return false
	}
	c.slot2TG = next
	return true
}

// SendOptions sends an RPTO options packet to the connected master.
func (c *Client) SendOptions(options string) error {
	c.mu.RLock()
	if c.stage != stageRunning || c.conn == nil || c.remoteAddr == nil {
		c.mu.RUnlock()
		return errors.New("network: client not connected")
	}
	conn := c.conn
	raddr := c.remoteAddr
	c.mu.RUnlock()

	pkt := BuildOptions(c.id, options)
	_, err := conn.WriteToUDP(pkt, raddr)
	return err
}

// subscriberID returns a 24-bit DMR source ID derived from the repeater ID.
// For 9-digit ESSID repeater IDs (e.g. 311234501 -> 3112345), the 2-digit ESSID
// suffix is stripped so the resulting ID fits in DMR's 24-bit SrcID field.
func (c *Client) subscriberID() uint32 {
	id := c.id
	for id > 0xFFFFFF {
		id /= 100
	}
	return id
}

// SendDynamicTG transmits a paced Voice LC Header + silence voice + TerminatorWithLC
// sequence to activate a dynamic talkgroup (isPrivate=false) or private control call
// (isPrivate=true) on the specified timeslot (1 or 2).
func (c *Client) SendDynamicTG(slot uint8, tg uint32, isPrivate bool) error {
	if slot != 1 && slot != 2 {
		slot = 2
	}
	flco := model.FLCOGroup
	if isPrivate {
		flco = model.FLCOUserUser
	}
	frames := BuildControlCallFrames(slot, c.subscriberID(), tg, flco, c.cfg.RPTC.ColorCode, c.cfg.RPTC.Duplex)
	pace := 60 * time.Millisecond
	if c.pingInterval < 500*time.Millisecond {
		pace = 0 // Keep fast unit tests instantaneous
	}
	for i := range frames {
		if i > 0 && pace > 0 {
			time.Sleep(pace)
		}
		if err := c.Write(&frames[i]); err != nil {
			return err
		}
	}
	return nil
}

// SendUnlink transmits a TG 4000 unlink sequence on the given slot (Private Call
// for BrandMeister, Group Call for TGIF/FreeDMR/DMR+) and clears the tracked slot TG.
func (c *Client) SendUnlink(slot uint8) error {
	if slot != 1 && slot != 2 {
		slot = 2
	}
	isPrivate := strings.Contains(strings.ToLower(c.cfg.Network.Address), "brandmeister")
	if err := c.SendDynamicTG(slot, 4000, isPrivate); err != nil {
		return err
	}
	c.mu.Lock()
	if slot == 1 {
		c.slot1TG = 0
	} else {
		c.slot2TG = 0
	}
	c.mu.Unlock()
	c.notifyState()
	return nil
}

func (c *Client) runLoop(ctx context.Context) {
	defer close(c.doneCh)

	backoff := c.retryInterval
	for {
		if ctx.Err() != nil {
			return
		}

		// Wait until enabled before opening a master connection.
		if !c.IsEnabled() {
			c.setStage(stageWaitingConnect, "")
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}

		connectedOnce, err := c.runSession(ctx)
		if ctx.Err() != nil {
			return
		}

		if err != nil {
			c.setStage(stageWaitingConnect, err.Error())
		} else {
			c.setStage(stageWaitingConnect, "")
		}

		if !c.IsEnabled() {
			backoff = c.retryInterval
			continue
		}

		if connectedOnce {
			backoff = c.retryInterval
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}

		backoff *= 2
		if backoff > c.maxBackoff {
			backoff = c.maxBackoff
		}
	}
}

func (c *Client) setStage(stage handshakeStage, lastErr string) {
	c.mu.Lock()
	changed := c.stage != stage || (lastErr != "" && c.lastError != lastErr)
	c.stage = stage
	if lastErr != "" {
		c.lastError = lastErr
	} else if stage == stageRunning {
		c.lastError = ""
	}
	c.mu.Unlock()
	if changed {
		c.notifyState()
	}
}

func (c *Client) runSession(ctx context.Context) (bool, error) {
	addrStr := net.JoinHostPort(c.cfg.Network.Address, fmt.Sprintf("%d", c.cfg.Network.Port))
	raddr, err := net.ResolveUDPAddr("udp", addrStr)
	if err != nil {
		return false, fmt.Errorf("resolve %s: %w", addrStr, err)
	}

	network := "udp6"
	if raddr.IP.To4() != nil {
		network = "udp4"
	}
	var laddr *net.UDPAddr
	if c.cfg.Network.LocalPort > 0 {
		laddr = &net.UDPAddr{Port: c.cfg.Network.LocalPort}
	}
	conn, err := net.ListenUDP(network, laddr)
	if err != nil {
		return false, fmt.Errorf("listen %s: %w", network, err)
	}

	c.mu.Lock()
	c.conn = conn
	c.remoteAddr = raddr
	c.stage = stageWaitingLogin
	c.mu.Unlock()
	c.notifyState()

	defer func() {
		c.mu.Lock()
		wasRunning := c.stage == stageRunning
		c.conn = nil
		c.remoteAddr = nil
		c.stage = stageWaitingConnect
		c.mu.Unlock()
		if wasRunning {
			closePkt := BuildClose(c.id)
			_, _ = conn.WriteToUDP(closePkt[:], raddr)
		}
		_ = conn.Close()
		c.notifyState()
	}()

	// Close the socket when ctx is cancelled to unblock ReadFromUDP immediately.
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.SetReadDeadline(time.Now())
		case <-stopWatch:
		}
	}()

	type rxPacket struct {
		data []byte
		addr *net.UDPAddr
		err  error
	}
	rxCh := make(chan rxPacket, 64)

	go func() {
		buf := make([]byte, 512)
		for {
			n, from, rerr := conn.ReadFromUDP(buf)
			if rerr != nil {
				select {
				case rxCh <- rxPacket{err: rerr}:
				case <-stopWatch:
				}
				return
			}
			pkt := make([]byte, n)
			copy(pkt, buf[:n])
			select {
			case rxCh <- rxPacket{data: pkt, addr: from}:
			case <-stopWatch:
				return
			}
		}
	}()

	var salt [4]byte
	var lastPingSent time.Time
	lastActivity := time.Now()
	connectedOnce := false

	sendRaw := func(p []byte) error {
		_, werr := conn.WriteToUDP(p, raddr)
		return werr
	}

	sendLogin := func() error {
		p := BuildLogin(c.id)
		return sendRaw(p[:])
	}
	sendAuth := func() error {
		p := BuildAuth(c.id, salt, c.cfg.Network.Password)
		return sendRaw(p[:])
	}
	sendConfig := func() error {
		return sendRaw(c.rptcPkt[:])
	}
	sendOptions := func() error {
		return sendRaw(BuildOptions(c.id, c.cfg.Network.Options))
	}
	sendPing := func() error {
		lastPingSent = time.Now()
		p := BuildPing(c.id)
		return sendRaw(p[:])
	}

	if err := sendLogin(); err != nil {
		return false, fmt.Errorf("send RPTL: %w", err)
	}

	// Timer tick drives handshake retries, periodic RPTPING, enabled checks, and pong timeout.
	tickInterval := minDuration(c.retryInterval, c.pingInterval)
	if tickInterval > 500*time.Millisecond {
		tickInterval = 500 * time.Millisecond
	}
	if tickInterval < 20*time.Millisecond {
		tickInterval = 20 * time.Millisecond
	}
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()

	lastRetrySent := time.Now()
	nextPingAt := time.Now().Add(c.pingInterval)

	for {
		select {
		case <-ctx.Done():
			return connectedOnce, nil

		case <-ticker.C:
			if !c.IsEnabled() {
				return connectedOnce, nil
			}
			now := time.Now()
			c.mu.RLock()
			stage := c.stage
			c.mu.RUnlock()

			if now.Sub(lastActivity) > c.pongTimeout {
				return connectedOnce, errors.New("master heartbeat timeout")
			}

			if stage == stageRunning {
				if !now.Before(nextPingAt) {
					if err := sendPing(); err != nil {
						return connectedOnce, fmt.Errorf("send RPTPING: %w", err)
					}
					nextPingAt = now.Add(c.pingInterval)
				}
			} else if now.Sub(lastRetrySent) >= c.retryInterval {
				var serr error
				switch stage {
				case stageWaitingLogin:
					serr = sendLogin()
				case stageWaitingAuth:
					serr = sendAuth()
				case stageWaitingConfig:
					serr = sendConfig()
				case stageWaitingOptions:
					serr = sendOptions()
				}
				if serr != nil {
					return connectedOnce, serr
				}
				lastRetrySent = now
			}

		case pkt := <-rxCh:
			if pkt.err != nil {
				if ctx.Err() != nil {
					return connectedOnce, nil
				}
				return connectedOnce, fmt.Errorf("udp read: %w", pkt.err)
			}
			if !udpAddrMatches(raddr, pkt.addr) {
				continue
			}

			data := pkt.data
			switch {
			case len(data) >= 4 && bytes.Equal(data[0:4], []byte("DMRD")):
				c.mu.RLock()
				running := c.stage == stageRunning
				enabled := c.enabled
				fn := c.onFrame
				c.mu.RUnlock()
				if !running || !enabled {
					continue
				}
				frame, _, derr := DecodeDMRD(data)
				if derr != nil {
					continue
				}
				frame.NetworkName = c.cfg.Network.Name
				frame.Timestamp = time.Now()
				c.mu.Lock()
				c.rxFrames++
				tgChanged := c.updateSlotTGLocked(frame)
				c.mu.Unlock()
				if tgChanged {
					c.notifyState()
				}
				if fn != nil {
					fn(frame)
				}

			case len(data) >= 6 && bytes.Equal(data[0:6], []byte("RPTACK")):
				lastActivity = time.Now()
				lastRetrySent = lastActivity
				c.mu.RLock()
				stage := c.stage
				c.mu.RUnlock()

				switch stage {
				case stageWaitingLogin:
					if len(data) < 10 {
						continue
					}
					copy(salt[:], data[6:10])
					if err := sendAuth(); err != nil {
						return connectedOnce, fmt.Errorf("send RPTK: %w", err)
					}
					c.setStage(stageWaitingAuth, "")

				case stageWaitingAuth:
					if err := sendConfig(); err != nil {
						return connectedOnce, fmt.Errorf("send RPTC: %w", err)
					}
					c.setStage(stageWaitingConfig, "")

				case stageWaitingConfig:
					if c.cfg.Network.Options != "" {
						if err := sendOptions(); err != nil {
							return connectedOnce, fmt.Errorf("send RPTO: %w", err)
						}
						c.setStage(stageWaitingOptions, "")
					} else {
						connectedOnce = true
						nextPingAt = time.Now().Add(c.pingInterval)
						c.setStage(stageRunning, "")
					}

				case stageWaitingOptions:
					connectedOnce = true
					nextPingAt = time.Now().Add(c.pingInterval)
					c.setStage(stageRunning, "")
				}

			case len(data) >= 7 && bytes.Equal(data[0:7], []byte("MSTPONG")):
				now := time.Now()
				lastActivity = now
				var rtt float64
				if !lastPingSent.IsZero() {
					rtt = float64(now.Sub(lastPingSent).Microseconds()) / 1000.0
				}
				c.mu.Lock()
				c.rttMs = rtt
				c.lastPing = now
				c.mu.Unlock()

			case len(data) >= 7 && bytes.Equal(data[0:7], []byte("MSTPING")):
				lastActivity = time.Now()
				pong := BuildPong(c.id)
				if err := sendRaw(pong[:]); err != nil {
					return connectedOnce, fmt.Errorf("send RPTPONG: %w", err)
				}

			case len(data) >= 6 && bytes.Equal(data[0:6], []byte("MSTNAK")):
				c.mu.RLock()
				stage := c.stage
				c.mu.RUnlock()
				switch stage {
				case stageRunning:
					// Re-authenticate immediately on session NAK (matches DMRNetwork.cpp).
					c.setStage(stageWaitingLogin, "session rejected (MSTNAK)")
					lastActivity = time.Now()
					lastRetrySent = lastActivity
					if err := sendLogin(); err != nil {
						return connectedOnce, err
					}
				case stageWaitingAuth:
					return connectedOnce, errors.New("wrong password (security key)")
				case stageWaitingLogin:
					return connectedOnce, fmt.Errorf("the server refuses the ID %d: another hotspot may be connected with the same ID, or it is not registered there", c.id)
				default:
					return connectedOnce, errors.New("config rejected (MSTNAK)")
				}

			case len(data) >= 5 && bytes.Equal(data[0:5], []byte("MSTCL")):
				return connectedOnce, errors.New("master closing connection (MSTCL)")

			case len(data) >= 7 && bytes.Equal(data[0:7], []byte("RPTSBKN")):
				c.mu.RLock()
				fn := c.onBeacon
				c.mu.RUnlock()
				if fn != nil {
					fn()
				}
			}
		}
	}
}

func udpAddrMatches(expected, actual *net.UDPAddr) bool {
	if expected == nil || actual == nil {
		return false
	}
	return expected.Port == actual.Port && expected.IP.Equal(actual.IP)
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
