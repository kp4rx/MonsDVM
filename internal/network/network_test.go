package network

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

// mockMaster simulates a DMR Homebrew master server on 127.0.0.1:0.
type mockMaster struct {
	t        *testing.T
	conn     *net.UDPConn
	port     int
	password string
	salt     [4]byte

	mu         sync.Mutex
	clientAddr *net.UDPAddr
	clientID   uint32
	loggedIn   bool
	authed     bool
	configured bool
	rptc       []byte
	rpto       string
	pings      int
	pongs      int
	closed     bool
	dropPongs  bool
	rejectAuth bool
	dmrdRx     []*model.DMRFrame
	dmrdCh     chan *model.DMRFrame
	rptcCh     chan []byte
	closeCh    chan struct{}
	pongCh     chan struct{}
	stopCh     chan struct{}
	wg         sync.WaitGroup
}

func newMockMaster(t *testing.T, password string, salt [4]byte) *mockMaster {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen mock master: %v", err)
	}
	m := &mockMaster{
		t:        t,
		conn:     conn,
		port:     conn.LocalAddr().(*net.UDPAddr).Port,
		password: password,
		salt:     salt,
		dmrdCh:   make(chan *model.DMRFrame, 64),
		rptcCh:   make(chan []byte, 4),
		closeCh:  make(chan struct{}, 4),
		pongCh:   make(chan struct{}, 8),
		stopCh:   make(chan struct{}),
	}
	m.wg.Add(1)
	go m.serve()
	t.Cleanup(m.Stop)
	return m
}

func (m *mockMaster) Stop() {
	select {
	case <-m.stopCh:
		return
	default:
		close(m.stopCh)
	}
	_ = m.conn.Close()
	m.wg.Wait()
}

func (m *mockMaster) sendRaw(data []byte) {
	m.mu.Lock()
	addr := m.clientAddr
	m.mu.Unlock()
	if addr != nil {
		_, _ = m.conn.WriteToUDP(data, addr)
	}
}

func (m *mockMaster) sendDMRD(frame *model.DMRFrame) {
	m.mu.Lock()
	addr := m.clientAddr
	id := m.clientID
	m.mu.Unlock()
	if addr == nil {
		m.t.Fatalf("mockMaster.sendDMRD called before client connected")
	}
	pkt := EncodeDMRD(frame, id)
	_, err := m.conn.WriteToUDP(pkt[:], addr)
	if err != nil {
		m.t.Fatalf("mockMaster write DMRD: %v", err)
	}
}

func (m *mockMaster) serve() {
	defer m.wg.Done()
	buf := make([]byte, 512)
	for {
		n, addr, err := m.conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-m.stopCh:
				return
			default:
				return
			}
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])

		switch {
		case n == RPTLLen && bytes.Equal(pkt[0:4], []byte("RPTL")):
			id := binary.BigEndian.Uint32(pkt[4:8])
			m.mu.Lock()
			m.clientAddr = addr
			m.clientID = id
			m.loggedIn = true
			m.authed = false
			m.configured = false
			salt := m.salt
			m.mu.Unlock()

			var ack [10]byte
			copy(ack[0:6], "RPTACK")
			copy(ack[6:10], salt[:])
			_, _ = m.conn.WriteToUDP(ack[:], addr)

		case n == RPTKLen && bytes.Equal(pkt[0:4], []byte("RPTK")):
			id := binary.BigEndian.Uint32(pkt[4:8])
			m.mu.Lock()
			salt := m.salt
			pwd := m.password
			reject := m.rejectAuth
			m.mu.Unlock()

			h := sha256.New()
			h.Write(salt[:])
			h.Write([]byte(pwd))
			expected := h.Sum(nil)

			if reject || !bytes.Equal(pkt[8:40], expected) {
				var nak [10]byte
				copy(nak[0:6], "MSTNAK")
				binary.BigEndian.PutUint32(nak[6:10], id)
				_, _ = m.conn.WriteToUDP(nak[:], addr)
				continue
			}

			m.mu.Lock()
			m.authed = true
			m.mu.Unlock()

			var ack [10]byte
			copy(ack[0:6], "RPTACK")
			binary.BigEndian.PutUint32(ack[6:10], id)
			_, _ = m.conn.WriteToUDP(ack[:], addr)

		case n == RPTCloseLen && bytes.Equal(pkt[0:5], []byte("RPTCL")):
			m.mu.Lock()
			m.closed = true
			m.mu.Unlock()
			select {
			case m.closeCh <- struct{}{}:
			default:
			}

		case n >= 8 && bytes.Equal(pkt[0:4], []byte("RPTC")):
			id := binary.BigEndian.Uint32(pkt[4:8])
			m.mu.Lock()
			m.rptc = pkt
			m.configured = true
			m.mu.Unlock()
			select {
			case m.rptcCh <- pkt:
			default:
			}
			var ack [10]byte
			copy(ack[0:6], "RPTACK")
			binary.BigEndian.PutUint32(ack[6:10], id)
			_, _ = m.conn.WriteToUDP(ack[:], addr)

		case n >= 8 && bytes.Equal(pkt[0:4], []byte("RPTO")):
			id := binary.BigEndian.Uint32(pkt[4:8])
			m.mu.Lock()
			m.rpto = string(pkt[8:])
			m.mu.Unlock()
			var ack [10]byte
			copy(ack[0:6], "RPTACK")
			binary.BigEndian.PutUint32(ack[6:10], id)
			_, _ = m.conn.WriteToUDP(ack[:], addr)

		case n == RPTPingLen && bytes.Equal(pkt[0:7], []byte("RPTPING")):
			id := binary.BigEndian.Uint32(pkt[7:11])
			m.mu.Lock()
			m.pings++
			drop := m.dropPongs
			m.mu.Unlock()
			if !drop {
				var pong [11]byte
				copy(pong[0:7], "MSTPONG")
				binary.BigEndian.PutUint32(pong[7:11], id)
				_, _ = m.conn.WriteToUDP(pong[:], addr)
			}

		case n == RPTPongLen && bytes.Equal(pkt[0:7], []byte("RPTPONG")):
			m.mu.Lock()
			m.pongs++
			m.mu.Unlock()
			select {
			case m.pongCh <- struct{}{}:
			default:
			}

		case n >= DMRDLegacyLen && bytes.Equal(pkt[0:4], []byte("DMRD")):
			frame, _, derr := DecodeDMRD(pkt)
			if derr == nil {
				m.mu.Lock()
				m.dmrdRx = append(m.dmrdRx, frame)
				m.mu.Unlock()
				select {
				case m.dmrdCh <- frame:
				default:
				}
			}
		}
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func makeTestVoiceHeader(slot uint8, flco model.FLCO, srcID, dstID uint32, seq uint8, streamID uint32) *model.DMRFrame {
	var burst [DMRPayloadLen]byte
	lc := dmrLC{flco: flco, srcID: srcID, dstID: dstID}
	encodeFullLC(lc, burst[:], model.DTVoiceLCHeader)
	encodeSlotType(1, model.DTVoiceLCHeader, burst[:])
	addDMRDataSync(burst[:], true)
	return &model.DMRFrame{
		SlotNo:   slot,
		SrcID:    srcID,
		DstID:    dstID,
		FLCO:     flco,
		DataType: model.DTVoiceLCHeader,
		SeqNo:    seq,
		StreamID: streamID,
		Data:     burst,
	}
}

func TestBuildRPTCExact302Bytes(t *testing.T) {
	pkt := BuildRPTC(RPTCConfig{
		ID:          3112345,
		Callsign:    "W1AW",
		RXFrequency: 439450000,
		TXFrequency: 434450000,
		Power:       1,
		ColorCode:   1,
		Latitude:    41.714775,
		Longitude:   -72.727260,
		Height:      25,
		Location:    "Newington, CT",
		Description: "MonsDVM Dual Hat",
		Duplex:      true,
		Slot1:       true,
		Slot2:       true,
		URL:         "https://example.org",
		SoftwareID:  "MonsDVM-1.0",
		PackageID:   "MMDVM",
		SendLoc:     true,
	})

	if len(pkt) != 302 {
		t.Fatalf("RPTC length = %d, want 302", len(pkt))
	}
	if string(pkt[0:4]) != "RPTC" {
		t.Errorf("magic = %q, want RPTC", pkt[0:4])
	}
	if gotID := binary.BigEndian.Uint32(pkt[4:8]); gotID != 3112345 {
		t.Errorf("id = %d, want 3112345", gotID)
	}
	if string(pkt[8:16]) != "W1AW    " {
		t.Errorf("callsign = %q, want %q", pkt[8:16], "W1AW    ")
	}
	if string(pkt[16:25]) != "439450000" {
		t.Errorf("rxfreq = %q", pkt[16:25])
	}
	if string(pkt[25:34]) != "434450000" {
		t.Errorf("txfreq = %q", pkt[25:34])
	}
	if string(pkt[34:36]) != "01" {
		t.Errorf("power = %q, want 01", pkt[34:36])
	}
	if string(pkt[36:38]) != "01" {
		t.Errorf("cc = %q, want 01", pkt[36:38])
	}
	if string(pkt[38:46]) != "41.71477" {
		t.Errorf("lat = %q, want 41.71477", pkt[38:46])
	}
	if string(pkt[46:55]) != "-72.72726" {
		t.Errorf("lon = %q, want -72.72726", pkt[46:55])
	}
	if string(pkt[55:58]) != "025" {
		t.Errorf("height = %q, want 025", pkt[55:58])
	}
	if string(pkt[58:78]) != "Newington, CT       " {
		t.Errorf("location = %q", pkt[58:78])
	}
	if string(pkt[78:97]) != "MonsDVM Dual Hat   " {
		t.Errorf("description = %q", pkt[78:97])
	}
	if pkt[97] != '3' {
		t.Errorf("slots = %q, want '3'", pkt[97])
	}
	if string(pkt[98:117]) != "https://example.org" {
		t.Errorf("url prefix = %q", pkt[98:117])
	}
	if string(pkt[222:233]) != "MonsDVM-1.0" {
		t.Errorf("softwareID = %q", pkt[222:262])
	}
	if string(pkt[262:267]) != "MMDVM" {
		t.Errorf("packageID = %q", pkt[262:302])
	}

	// Verify SendLoc=false zeroes lat/lon to exact DMRGateway 17-byte mask.
	noLoc := BuildRPTC(RPTCConfig{
		ID:        3112345,
		Latitude:  41.714775,
		Longitude: -72.727260,
		Duplex:    false,
		SendLoc:   false,
	})
	if string(noLoc[38:55]) != "0.00000000.000000" {
		t.Errorf("no-location lat/lon = %q, want 0.00000000.000000", noLoc[38:55])
	}
	if noLoc[97] != '4' {
		t.Errorf("simplex slots = %q, want '4'", noLoc[97])
	}
}

func TestDMRDEncodeDecodeFlags(t *testing.T) {
	cases := []struct {
		name      string
		frame     model.DMRFrame
		wantFlags byte
	}{
		{
			name: "Slot1 Group VoiceLCHeader",
			frame: model.DMRFrame{
				SlotNo: 1, FLCO: model.FLCOGroup, DataType: model.DTVoiceLCHeader,
				SrcID: 3112345, DstID: 3100, SeqNo: 7, StreamID: 0x11223344, BER: 2, RSSI: 95,
			},
			wantFlags: 0x21, // slot1(0x00) | group(0x00) | dataSync(0x20) | 0x01
		},
		{
			name: "Slot2 Private TerminatorWithLC",
			frame: model.DMRFrame{
				SlotNo: 2, FLCO: model.FLCOUserUser, DataType: model.DTTerminatorWithLC,
				SrcID: 3112345, DstID: 9990, SeqNo: 42, StreamID: 0xAABBCCDD, BER: 0, RSSI: 80,
			},
			wantFlags: 0xE2, // slot2(0x80) | private(0x40) | dataSync(0x20) | 0x02
		},
		{
			name: "Slot2 Group VoiceSync",
			frame: model.DMRFrame{
				SlotNo: 2, FLCO: model.FLCOGroup, DataType: model.DTVoiceSync,
				SrcID: 3112345, DstID: 9050, SeqNo: 1, StreamID: 0xDEADBEEF, BER: 1, RSSI: 100,
			},
			wantFlags: 0x90, // slot2(0x80) | group(0x00) | voiceSync(0x10)
		},
		{
			name: "Slot1 Private Voice N=5",
			frame: model.DMRFrame{
				SlotNo: 1, FLCO: model.FLCOUserUser, DataType: model.DTVoice, N: 5,
				SrcID: 123456, DstID: 654321, SeqNo: 6, StreamID: 0xCAFEBABE, BER: 3, RSSI: 110,
			},
			wantFlags: 0x45, // slot1(0x00) | private(0x40) | voice(0x00) | N(5)
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for i := range tc.frame.Data {
				tc.frame.Data[i] = byte(i * 7)
			}
			pkt := EncodeDMRD(&tc.frame, 311234501)
			if len(pkt) != 55 {
				t.Fatalf("len = %d, want 55", len(pkt))
			}
			if pkt[15] != tc.wantFlags {
				t.Errorf("flags = 0x%02X, want 0x%02X", pkt[15], tc.wantFlags)
			}
			if pkt[53] != tc.frame.BER {
				t.Errorf("byte 53 BER = %d, want %d", pkt[53], tc.frame.BER)
			}
			if pkt[54] != tc.frame.RSSI {
				t.Errorf("byte 54 RSSI = %d, want %d", pkt[54], tc.frame.RSSI)
			}

			got, rptID, err := DecodeDMRD(pkt[:])
			if err != nil {
				t.Fatalf("DecodeDMRD: %v", err)
			}
			if rptID != 311234501 {
				t.Errorf("repeaterID = %d, want 311234501", rptID)
			}
			if got.SlotNo != tc.frame.SlotNo || got.FLCO != tc.frame.FLCO ||
				got.DataType != tc.frame.DataType || got.N != tc.frame.N ||
				got.SrcID != tc.frame.SrcID || got.DstID != tc.frame.DstID ||
				got.SeqNo != tc.frame.SeqNo || got.StreamID != tc.frame.StreamID ||
				got.BER != tc.frame.BER || got.RSSI != tc.frame.RSSI ||
				got.Data != tc.frame.Data {
				t.Errorf("round-trip mismatch:\ngot  %+v\nwant %+v", *got, tc.frame)
			}

			// Verify legacy 53-byte DMRD decode also succeeds.
			legacy, _, err := DecodeDMRD(pkt[:53])
			if err != nil {
				t.Fatalf("legacy 53-byte decode: %v", err)
			}
			if legacy.DstID != tc.frame.DstID || legacy.BER != 0 || legacy.RSSI != 0 {
				t.Errorf("legacy decode mismatch: %+v", *legacy)
			}
		})
	}
}

func TestClientFullHandshakeKeepaliveAndClose(t *testing.T) {
	salt := [4]byte{0xDE, 0xAD, 0xBE, 0xEF}
	master := newMockMaster(t, "s3cr3tPass", salt)

	client := NewClient(ClientConfig{
		Network: config.NetworkConfig{
			Name:     "BrandMeister",
			Enabled:  true,
			Address:  "127.0.0.1",
			Port:     master.port,
			Password: "s3cr3tPass",
			ID:       311234501,
			Options:  "TS2_1=3100;",
			Location: true,
		},
		RPTC: RPTCConfig{
			ID:          311234501,
			Callsign:    "K1ABC",
			RXFrequency: 439450000,
			TXFrequency: 434450000,
			Power:       1,
			ColorCode:   1,
			Latitude:    37.7749,
			Longitude:   -122.4194,
			Height:      50,
			Location:    "San Francisco",
			Description: "MonsDVM Test",
			Duplex:      true,
			Slot1:       true,
			Slot2:       true,
			URL:         "https://monsdvm.local",
			SendLoc:     true,
		},
		PingInterval:  40 * time.Millisecond,
		PongTimeout:   500 * time.Millisecond,
		RetryInterval: 30 * time.Millisecond,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	waitForCondition(t, 2*time.Second, "client connected", client.IsConnected)

	// Verify exact 302-byte RPTC and RPTO received by master.
	master.mu.Lock()
	rptcLen := len(master.rptc)
	rpto := master.rpto
	authed := master.authed
	master.mu.Unlock()

	if !authed {
		t.Fatalf("master did not record valid SHA-256 auth")
	}
	if rptcLen != 302 {
		t.Fatalf("master received RPTC len %d, want 302", rptcLen)
	}
	if rpto != "TS2_1=3100;" {
		t.Fatalf("master received RPTO %q, want %q", rpto, "TS2_1=3100;")
	}

	// Wait for at least one RPTPING/MSTPONG keepalive exchange.
	waitForCondition(t, 1*time.Second, "keepalive ping/pong", func() bool {
		st := client.Status()
		return !st.LastPing.IsZero()
	})
	st := client.Status()
	if st.State != StateConnected || !st.Connected {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Master sends MSTPING -> client must reply with RPTPONG.
	var mstPing [11]byte
	copy(mstPing[0:7], "MSTPING")
	binary.BigEndian.PutUint32(mstPing[7:11], 311234501)
	master.sendRaw(mstPing[:])

	select {
	case <-master.pongCh:
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for RPTPONG reply to MSTPING")
	}

	// Test SendUnlink emits 7 valid DMRD frames (3x VoiceLCHeader + VoiceSync + Voice + 2x TerminatorWithLC to TG 4000).
	if err := client.SendUnlink(2); err != nil {
		t.Fatalf("SendUnlink: %v", err)
	}
	wantDTs := []model.DataType{
		model.DTVoiceLCHeader, model.DTVoiceLCHeader, model.DTVoiceLCHeader,
		model.DTVoiceSync, model.DTVoice,
		model.DTTerminatorWithLC, model.DTTerminatorWithLC,
	}
	for i, wantDT := range wantDTs {
		select {
		case f := <-master.dmrdCh:
			if f.SlotNo != 2 || f.DstID != 4000 || f.FLCO != model.FLCOGroup {
				t.Errorf("unlink frame %d: slot=%d dst=%d flco=%v", i, f.SlotNo, f.DstID, f.FLCO)
			}
			if f.DataType != wantDT {
				t.Errorf("unlink frame %d: dt=%v want %v", i, f.DataType, wantDT)
			}
			if wantDT == model.DTVoiceLCHeader || wantDT == model.DTTerminatorWithLC {
				flco, src, dst, ok := DecodeFullLC(f.Data[:], f.DataType)
				if !ok || flco != model.FLCOGroup || src != 3112345 || dst != 4000 {
					t.Errorf("unlink frame %d FullLC invalid: ok=%v flco=%v src=%d dst=%d", i, ok, flco, src, dst)
				}
			}
		case <-time.After(1 * time.Second):
			t.Fatalf("timed out waiting for unlink frame %d", i)
		}
	}

	// Graceful Stop must send RPTCL.
	client.Stop()
	select {
	case <-master.closeCh:
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for RPTCL on graceful close")
	}
}

func TestClientReconnectOnTimeoutAndMSTNAK(t *testing.T) {
	master := newMockMaster(t, "passw0rd", [4]byte{1, 2, 3, 4})

	client := NewClient(ClientConfig{
		Network: config.NetworkConfig{
			Name:     "RetryNet",
			Enabled:  true,
			Address:  "127.0.0.1",
			Port:     master.port,
			Password: "passw0rd",
			ID:       3112345,
		},
		RPTC:          RPTCConfig{ID: 3112345, Callsign: "N0CALL"},
		PingInterval:  30 * time.Millisecond,
		PongTimeout:   120 * time.Millisecond,
		RetryInterval: 30 * time.Millisecond,
		MaxBackoff:    60 * time.Millisecond,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = client.Start(ctx)
	defer client.Stop()

	waitForCondition(t, 2*time.Second, "initial connect", client.IsConnected)

	// 1. Send MSTNAK while running -> client must re-authenticate and come back connected.
	var nak [10]byte
	copy(nak[0:6], "MSTNAK")
	binary.BigEndian.PutUint32(nak[6:10], 3112345)
	master.sendRaw(nak[:])

	select {
	case <-master.rptcCh:
		// First RPTC was already queued; wait for re-auth RPTC.
	default:
	}
	select {
	case <-master.rptcCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for RPTC after MSTNAK re-auth")
	}
	waitForCondition(t, 2*time.Second, "connected after MSTNAK", client.IsConnected)

	// 2. Drop pongs -> client must time out and reconnect when pongs resume.
	master.mu.Lock()
	master.dropPongs = true
	master.mu.Unlock()

	waitForCondition(t, 2*time.Second, "disconnect on pong timeout", func() bool {
		return !client.IsConnected()
	})

	master.mu.Lock()
	master.dropPongs = false
	master.mu.Unlock()

	waitForCondition(t, 2*time.Second, "reconnect after pongs resume", client.IsConnected)
}

func TestMultiNetworkGatewayHotspotRouting(t *testing.T) {
	bmMaster := newMockMaster(t, "bmPass", [4]byte{0x11, 0x22, 0x33, 0x44})
	tgifMaster := newMockMaster(t, "tgifPass", [4]byte{0x55, 0x66, 0x77, 0x88})

	cfg := config.DefaultConfig()
	cfg.General.Callsign = "W1TEST"
	cfg.General.ID = 3112345
	cfg.DMR.ID = 3112345
	cfg.Networks = []config.NetworkConfig{
		{
			Name:     "BrandMeister",
			Enabled:  true,
			Address:  "127.0.0.1",
			Port:     bmMaster.port,
			Password: "bmPass",
			Location: true,
			TGRewrites: []config.RewriteRule{
				{FromSlot: 2, FromID: 9, ToSlot: 2, ToID: 9, Range: 1},
			},
			PCRewrites: []config.RewriteRule{
				{FromSlot: 2, FromID: 94000, ToSlot: 2, ToID: 4000, Range: 1001},
			},
			TypeRewrites: []config.RewriteRule{
				{FromSlot: 2, FromID: 9990, ToSlot: 2, ToID: 9990, Range: 1},
			},
			SrcRewrites: []config.RewriteRule{
				{FromSlot: 2, FromID: 4000, ToSlot: 2, ToID: 9, Range: 1001},
			},
			PassAllTG: []uint8{1, 2},
			PassAllPC: []uint8{1, 2},
		},
		{
			Name:     "TGIF",
			Enabled:  true,
			Address:  "127.0.0.1",
			Port:     tgifMaster.port,
			Password: "tgifPass",
			Location: false,
			TGRewrites: []config.RewriteRule{
				// Exact hotspot TGIF prefix 5000001..5999999 -> 1..999999
				// Maps TG 5009050 -> TG 9050 and TG 5057527 -> TG 57527!
				{FromSlot: 2, FromID: 5000001, ToSlot: 2, ToID: 1, Range: 999999},
			},
		},
	}

	bus := model.NewEventBus()
	subID, evCh := bus.Subscribe(32)
	defer bus.Unsubscribe(subID)

	gw := NewGatewayWithOptions(cfg, bus, GatewayOptions{
		PingInterval:  100 * time.Millisecond,
		PongTimeout:   1 * time.Second,
		RetryInterval: 30 * time.Millisecond,
		RFTimeout:     120 * time.Millisecond,
		NetTimeout:    120 * time.Millisecond,
	})

	netRxCh := make(chan *model.DMRFrame, 32)
	gw.OnNetFrame(func(f *model.DMRFrame) {
		netRxCh <- f
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := gw.Start(ctx); err != nil {
		t.Fatalf("Gateway.Start: %v", err)
	}
	defer gw.Stop()

	waitForCondition(t, 2*time.Second, "both masters connected", func() bool {
		statuses := gw.Statuses()
		return len(statuses) == 2 && statuses[0].Connected && statuses[1].Connected
	})

	// Confirm network status event was published to EventBus.
	select {
	case ev := <-evCh:
		if ev.Type != "network" {
			t.Errorf("event type = %q, want network", ev.Type)
		}
	default:
		t.Errorf("expected network event on EventBus")
	}

	// --- Case 1: RF Slot 2 TG 5009050 -> TGIF Slot 2 TG 9050 (explicit rewrite beats BM PassAllTG!) ---
	rf1 := makeTestVoiceHeader(2, model.FLCOGroup, 3112345, 5009050, 0, 0x1001)
	if !gw.WriteRF(rf1) {
		t.Fatalf("WriteRF TG 5009050 returned false")
	}
	select {
	case got := <-tgifMaster.dmrdCh:
		if got.SlotNo != 2 || got.DstID != 9050 || got.FLCO != model.FLCOGroup {
			t.Fatalf("TGIF received slot=%d dst=%d flco=%v, want slot=2 dst=9050 Group", got.SlotNo, got.DstID, got.FLCO)
		}
		flco, src, dst, ok := DecodeFullLC(got.Data[:], got.DataType)
		if !ok || flco != model.FLCOGroup || src != 3112345 || dst != 9050 {
			t.Fatalf("TGIF rewritten FullLC mismatch: ok=%v flco=%v src=%d dst=%d", ok, flco, src, dst)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for TG 9050 on TGIF")
	}

	// --- Case 2: RF Slot 2 TG 5057527 -> TGIF Slot 2 TG 57527 ---
	rf2 := makeTestVoiceHeader(2, model.FLCOGroup, 3112345, 5057527, 1, 0x1002)
	if !gw.WriteRF(rf2) {
		t.Fatalf("WriteRF TG 5057527 returned false")
	}
	select {
	case got := <-tgifMaster.dmrdCh:
		if got.SlotNo != 2 || got.DstID != 57527 || got.FLCO != model.FLCOGroup {
			t.Fatalf("TGIF received slot=%d dst=%d, want slot=2 dst=57527", got.SlotNo, got.DstID)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for TG 57527 on TGIF")
	}

	// --- Case 3: Slot 2 is currently locked to TGIF; RF Slot 2 TG 3100 (BM) must be blocked until RFTimeout ---
	rfBlocked := makeTestVoiceHeader(2, model.FLCOGroup, 3112345, 3100, 2, 0x1003)
	if gw.WriteRF(rfBlocked) {
		t.Fatalf("expected Slot 2 TG 3100 to be blocked while Slot 2 is locked to TGIF")
	}

	// Meanwhile Slot 1 is FREE -> RF Slot 1 TG 3100 routes immediately to BrandMeister via PassAllTG!
	rfSlot1 := makeTestVoiceHeader(1, model.FLCOGroup, 3112345, 3100, 3, 0x1004)
	if !gw.WriteRF(rfSlot1) {
		t.Fatalf("expected Slot 1 TG 3100 to route to BrandMeister while Slot 2 is locked to TGIF")
	}
	select {
	case got := <-bmMaster.dmrdCh:
		if got.SlotNo != 1 || got.DstID != 3100 || got.FLCO != model.FLCOGroup {
			t.Fatalf("BM Slot 1 got slot=%d dst=%d flco=%v", got.SlotNo, got.DstID, got.FLCO)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for Slot 1 TG 3100 on BrandMeister")
	}

	// Wait for Slot 2 RFTimeout to expire (120ms).
	time.Sleep(150 * time.Millisecond)

	// --- Case 4: RF Slot 2 TG 3100 -> BrandMeister via PassAllTG ---
	rf3 := makeTestVoiceHeader(2, model.FLCOGroup, 3112345, 3100, 4, 0x1005)
	if !gw.WriteRF(rf3) {
		t.Fatalf("WriteRF Slot 2 TG 3100 returned false after timeout")
	}
	select {
	case got := <-bmMaster.dmrdCh:
		if got.SlotNo != 2 || got.DstID != 3100 || got.FLCO != model.FLCOGroup {
			t.Fatalf("BM received slot=%d dst=%d flco=%v", got.SlotNo, got.DstID, got.FLCO)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for TG 3100 on BrandMeister")
	}

	// --- Case 5: RF Slot 2 PC 94000 -> BrandMeister PC 4000 via PCRewrite ---
	rf4 := makeTestVoiceHeader(2, model.FLCOUserUser, 3112345, 94000, 5, 0x1006)
	if !gw.WriteRF(rf4) {
		t.Fatalf("WriteRF PC 94000 returned false")
	}
	select {
	case got := <-bmMaster.dmrdCh:
		if got.SlotNo != 2 || got.DstID != 4000 || got.FLCO != model.FLCOUserUser {
			t.Fatalf("BM PCRewrite got slot=%d dst=%d flco=%v, want slot=2 dst=4000 Private", got.SlotNo, got.DstID, got.FLCO)
		}
		flco, _, dst, ok := DecodeFullLC(got.Data[:], got.DataType)
		if !ok || flco != model.FLCOUserUser || dst != 4000 {
			t.Fatalf("BM PCRewrite FullLC mismatch: ok=%v flco=%v dst=%d", ok, flco, dst)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for PC 4000 on BrandMeister")
	}

	// --- Case 6: RF Slot 2 TG 9990 (Group) -> BrandMeister PC 9990 (Private) via TypeRewrite ---
	rf5 := makeTestVoiceHeader(2, model.FLCOGroup, 3112345, 9990, 6, 0x1007)
	if !gw.WriteRF(rf5) {
		t.Fatalf("WriteRF TG 9990 returned false")
	}
	select {
	case got := <-bmMaster.dmrdCh:
		if got.SlotNo != 2 || got.DstID != 9990 || got.FLCO != model.FLCOUserUser {
			t.Fatalf("BM TypeRewrite got slot=%d dst=%d flco=%v, want slot=2 dst=9990 Private", got.SlotNo, got.DstID, got.FLCO)
		}
		flco, _, dst, ok := DecodeFullLC(got.Data[:], got.DataType)
		if !ok || flco != model.FLCOUserUser || dst != 9990 {
			t.Fatalf("BM TypeRewrite FullLC mismatch: ok=%v flco=%v dst=%d", ok, flco, dst)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for PC 9990 on BrandMeister")
	}

	// --- Case 7: Net -> RF SrcRewrite: BrandMeister Private Src=4000 Dst=3112345 -> RF Slot 2 Group TG 9 ---
	netBM := makeTestVoiceHeader(2, model.FLCOUserUser, 4000, 3112345, 1, 0x2001)
	bmMaster.sendDMRD(netBM)
	select {
	case got := <-netRxCh:
		if got.NetworkName != "BrandMeister" || got.SlotNo != 2 || got.FLCO != model.FLCOGroup || got.DstID != 9 || got.SrcID != 4000 {
			t.Fatalf("BM SrcRewrite Net->RF got %+v", *got)
		}
		flco, src, dst, ok := DecodeFullLC(got.Data[:], got.DataType)
		if !ok || flco != model.FLCOGroup || src != 4000 || dst != 9 {
			t.Fatalf("BM SrcRewrite FullLC mismatch: ok=%v flco=%v src=%d dst=%d", ok, flco, src, dst)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for BM SrcRewrite Net->RF frame")
	}

	// Wait for Slot 2 NetTimeout to expire before TGIF sends Net -> RF on Slot 2.
	time.Sleep(150 * time.Millisecond)

	// --- Case 8: Net -> RF reverse TGRewrite: TGIF Slot 2 TG 9050 -> RF Slot 2 TG 5009050 ---
	netTGIF := makeTestVoiceHeader(2, model.FLCOGroup, 3199999, 9050, 2, 0x2002)
	tgifMaster.sendDMRD(netTGIF)
	select {
	case got := <-netRxCh:
		if got.NetworkName != "TGIF" || got.SlotNo != 2 || got.FLCO != model.FLCOGroup || got.DstID != 5009050 || got.SrcID != 3199999 {
			t.Fatalf("TGIF Net->RF got %+v", *got)
		}
		flco, src, dst, ok := DecodeFullLC(got.Data[:], got.DataType)
		if !ok || flco != model.FLCOGroup || src != 3199999 || dst != 5009050 {
			t.Fatalf("TGIF Net->RF FullLC mismatch: ok=%v flco=%v src=%d dst=%d", ok, flco, src, dst)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for TGIF reverse TGRewrite Net->RF frame")
	}

	// --- Case 9: UnlinkNetwork & SetNetworkEnabled ---
	if err := gw.UnlinkNetwork("TGIF", 2); err != nil {
		t.Fatalf("UnlinkNetwork(TGIF, 2): %v", err)
	}
	for i := 0; i < 5; i++ {
		select {
		case f := <-tgifMaster.dmrdCh:
			if f.DstID != 4000 || f.SlotNo != 2 {
				t.Errorf("TGIF unlink frame %d: slot=%d dst=%d", i, f.SlotNo, f.DstID)
			}
		case <-time.After(1 * time.Second):
			t.Fatalf("timed out waiting for TGIF unlink frame %d", i)
		}
	}

	if err := gw.SetNetworkEnabled("TGIF", false); err != nil {
		t.Fatalf("SetNetworkEnabled(TGIF, false): %v", err)
	}
	waitForCondition(t, 2*time.Second, "TGIF disabled & disconnected", func() bool {
		statuses := gw.Statuses()
		return !statuses[1].Enabled && !statuses[1].Connected
	})

	if err := gw.SetNetworkEnabled("UnknownNet", true); err == nil {
		t.Errorf("expected error for unknown network")
	}

	// --- Case 10: Reload with updated network configuration ---
	newCfg := config.DefaultConfig()
	newCfg.General.Callsign = "W1TEST"
	newCfg.General.ID = 3112345
	newCfg.DMR.ID = 3112345
	newCfg.Networks = []config.NetworkConfig{
		{
			Name:      "BrandMeister-Reloaded",
			Enabled:   true,
			Address:   "127.0.0.1",
			Port:      bmMaster.port,
			Password:  "bmPass",
			PassAllTG: []uint8{1, 2},
		},
	}
	if err := gw.Reload(newCfg); err != nil {
		t.Fatalf("Gateway.Reload: %v", err)
	}
	waitForCondition(t, 2*time.Second, "reloaded master connected", func() bool {
		statuses := gw.Statuses()
		return len(statuses) == 1 && statuses[0].Name == "BrandMeister-Reloaded" && statuses[0].Connected
	})
}

func TestRewriteEngineEmbeddedLCAndSymmetricPC(t *testing.T) {
	eng := NewRewriteEngine(config.NetworkConfig{
		Name: "TestNet",
		TGRewrites: []config.RewriteRule{
			{FromSlot: 2, FromID: 5000001, ToSlot: 2, ToID: 1, Range: 999999},
		},
		PCRewrites: []config.RewriteRule{
			{FromSlot: 2, FromID: 94000, ToSlot: 2, ToID: 4000, Range: 1001},
		},
	})

	// Verify symmetric PCRewrite Net -> RF (4000 -> 94000).
	pcNet := makeTestVoiceHeader(2, model.FLCOUserUser, 3100001, 4005, 0, 0x3001)
	if !eng.ProcessNet(pcNet) {
		t.Fatalf("expected symmetric PCRewrite Net->RF match")
	}
	if pcNet.DstID != 94005 || pcNet.FLCO != model.FLCOUserUser {
		t.Fatalf("PCRewrite Net->RF got dst=%d flco=%v, want dst=94005 Private", pcNet.DstID, pcNet.FLCO)
	}

	// Verify voice frame embedded LC rewriting across bursts A(VoiceSync), B..E(N=1..4), F(N=5).
	hdr := makeTestVoiceHeader(2, model.FLCOGroup, 3112345, 5009050, 0, 0x3002)
	if !eng.ProcessRF(hdr) {
		t.Fatalf("expected TGRewrite RF match on header")
	}
	syncFrame := &model.DMRFrame{SlotNo: 2, FLCO: model.FLCOGroup, SrcID: 3112345, DstID: 5009050, DataType: model.DTVoiceSync}
	if !eng.ProcessRF(syncFrame) {
		t.Fatalf("expected TGRewrite RF match on voice sync")
	}

	var receiver embeddedData
	for n := uint8(1); n <= 4; n++ {
		vf := &model.DMRFrame{
			SlotNo:   2,
			FLCO:     model.FLCOGroup,
			SrcID:    3112345,
			DstID:    5009050,
			DataType: model.DTVoice,
			N:        n,
		}
		if !eng.ProcessRF(vf) {
			t.Fatalf("expected TGRewrite RF match on voice N=%d", n)
		}
		var emb dmrEMB
		emb.decode(vf.Data[:])
		valid := receiver.addData(vf.Data[:], emb.lcss)
		if n == 4 && !valid {
			t.Fatalf("expected valid decoded embedded LC after 4 voice bursts")
		}
	}
	if receiver.flco != model.FLCOGroup {
		t.Errorf("embedded FLCO = %v, want Group", receiver.flco)
	}
	var rawLC [9]byte
	for i := 0; i < 9; i++ {
		rawLC[i] = bitsToByteBE(receiver.data[i*8 : i*8+8])
	}
	gotDst := uint32(rawLC[3])<<16 | uint32(rawLC[4])<<8 | uint32(rawLC[5])
	gotSrc := uint32(rawLC[6])<<16 | uint32(rawLC[7])<<8 | uint32(rawLC[8])
	if gotDst != 9050 || gotSrc != 3112345 {
		t.Errorf("embedded LC got src=%d dst=%d, want src=3112345 dst=9050", gotSrc, gotDst)
	}
}

func TestRFNetwork(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Networks = nil
	for _, p := range config.NetworkPresets() {
		if p.ID == "brandmeister" || p.ID == "tgif" || p.ID == "freedmr" {
			p.Network.Enabled, p.Network.Address = p.ID != "freedmr", "127.0.0.1"
			cfg.Networks = append(cfg.Networks, p.Network)
		}
	}
	g := NewGateway(cfg, nil)
	check := func(slot uint8, dst uint32, want string) {
		t.Helper()
		if got := g.RFNetwork(slot, 3100001, dst, model.FLCOGroup); got != want {
			t.Errorf("TS%d TG %d goes to %q, want %q", slot, dst, got, want)
		}
	}
	check(1, 91, "BrandMeister")
	check(1, 5000091, "TGIF_Network")
	check(3, 91, "")
	if !g.acquireSlot(2, "TGIF_Network", time.Minute, false) {
		t.Fatal("timeslot not free")
	}
	check(2, 91, "") // reserved for a call on the other network
	check(2, 5000091, "TGIF_Network")
}

// Whatever prefix a network gets, its talkgroups reach it with that prefix and do not
// disturb BrandMeister.
func TestEveryPrefix(t *testing.T) {
	bm := config.NetworkPresets()[0].Network
	for prefix := uint32(0); prefix <= config.MaxNetworkPrefix; prefix++ {
		for _, p := range config.NetworkPresetsWith(prefix) {
			cfg := config.DefaultConfig()
			n := p.Network
			n.Name, n.Enabled, n.Address = "new", true, "127.0.0.1"
			cfg.Networks = []config.NetworkConfig{n}
			if prefix != 0 {
				bm.Name, bm.Enabled, bm.Address = "first", true, "127.0.0.1"
				cfg.Networks = []config.NetworkConfig{bm, n}
			}
			g := NewGateway(cfg, nil)
			for slot := uint8(1); slot <= 2; slot++ {
				for _, tg := range []uint32{91, 31665, 999999, 9990} {
					if got := g.RFNetwork(slot, 3100001, prefix*1000000+tg, model.FLCOGroup); got != "new" {
						t.Errorf("%s with prefix %d: TS%d TG %d goes to %q", p.ID, prefix, slot, tg, got)
					}
				}
				if got := g.RFNetwork(slot, 3100001, 91, model.FLCOGroup); prefix != 0 && got != "first" {
					t.Errorf("%s with prefix %d takes TG 91 away: %q", p.ID, prefix, got)
				}
			}
			if got := g.RFNetwork(2, 3100001, 9, model.FLCOGroup); prefix != 0 && got != "first" {
				t.Errorf("%s with prefix %d takes TG 9 away: %q", p.ID, prefix, got)
			}
		}
	}
}

// A server refuses an ID that is in use already. The user must be told, but only once.
func TestProblemIsReportedOnce(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	logins := make(chan struct{}, 100)
	go func() {
		b := make([]byte, 500)
		for {
			n, from, err := conn.ReadFromUDP(b)
			if err != nil {
				return
			}
			if n >= 4 && string(b[:4]) == "RPTL" {
				_, _ = conn.WriteToUDP(append([]byte("MSTNAK"), b[4:8]...), from)
				logins <- struct{}{}
			}
		}
	}()
	cfg := config.DefaultConfig()
	cfg.Networks = []config.NetworkConfig{{Name: "TGIF", Enabled: true, Address: "127.0.0.1", Port: conn.LocalAddr().(*net.UDPAddr).Port, ID: 3112345}}
	gw := NewGatewayWithOptions(cfg, nil, GatewayOptions{RetryInterval: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond})
	problems := make(chan string, 100)
	gw.OnProblem(func(network, problem string) { problems <- network + ": " + problem })
	if err := gw.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		select {
		case <-logins:
		case <-time.After(5 * time.Second):
			t.Fatal("no further login")
		}
	}
	gw.Stop()
	if p := <-problems; !strings.Contains(p, "TGIF: the server refuses the ID 3112345") || len(problems) != 0 {
		t.Errorf("%q and %d more", p, len(problems))
	}
}
