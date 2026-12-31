package wifi

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDHCPServerDiscoverRequestRelease(t *testing.T) {
	srv, err := NewDHCPServer(net.ParseIP("192.168.50.1"), "http://192.168.50.1/portal")
	if err != nil {
		t.Fatalf("NewDHCPServer: %v", err)
	}

	makeClientPkt := func(msgType byte, mac [6]byte, reqIP net.IP) []byte {
		pkt := make([]byte, 240, 270)
		pkt[0] = dhcpOpRequest
		pkt[1] = 1
		pkt[2] = 6
		binary.BigEndian.PutUint32(pkt[4:8], 0x12345678)
		copy(pkt[28:34], mac[:])
		copy(pkt[236:240], dhcpMagicCookie[:])
		pkt = append(pkt, dhcpOptMessageType, 1, msgType)
		if reqIP != nil {
			pkt = append(pkt, dhcpOptRequestedIP, 4)
			pkt = append(pkt, reqIP.To4()...)
		}
		pkt = append(pkt, dhcpOptEnd)
		return pkt
	}

	mac := [6]byte{0xAA, 0xBB, 0xCC, 0x11, 0x22, 0x33}
	offer, bcast := srv.HandlePacket(makeClientPkt(dhcpMsgDiscover, mac, nil))
	if !bcast || len(offer) < 245 {
		t.Fatalf("expected DHCP OFFER packet, got len=%d bcast=%v", len(offer), bcast)
	}
	offeredIP := net.IP(offer[16:20]).String()
	if offeredIP != "192.168.50.10" {
		t.Fatalf("expected first pool IP 192.168.50.10, got %s", offeredIP)
	}
	if !strings.Contains(string(offer[240:]), "http://192.168.50.1/portal") {
		t.Fatal("expected RFC 8910 captive portal URI in DHCP OFFER options")
	}

	ack, _ := srv.HandlePacket(makeClientPkt(dhcpMsgRequest, mac, net.ParseIP(offeredIP)))
	if len(ack) < 245 || ack[242] != dhcpMsgAck {
		t.Fatalf("expected DHCP ACK, got len=%d", len(ack))
	}
	if srv.LeaseCount() != 1 {
		t.Fatalf("expected 1 active lease, got %d", srv.LeaseCount())
	}

	// Wrong subnet REQUEST should receive NAK
	nak, _ := srv.HandlePacket(makeClientPkt(dhcpMsgRequest, [6]byte{1, 2, 3, 4, 5, 6}, net.ParseIP("10.0.0.55")))
	if len(nak) < 243 || nak[242] != dhcpMsgNak {
		t.Fatalf("expected DHCP NAK for wrong subnet request")
	}

	// RELEASE frees lease
	srv.HandlePacket(makeClientPkt(dhcpMsgRelease, mac, nil))
	if srv.LeaseCount() != 0 {
		t.Fatalf("expected 0 leases after release, got %d", srv.LeaseCount())
	}
}

func TestCaptiveDNSWildcardResponse(t *testing.T) {
	dns, err := NewCaptiveDNS(net.ParseIP("192.168.50.1"))
	if err != nil {
		t.Fatalf("NewCaptiveDNS: %v", err)
	}

	// Build DNS query for "captive.apple.com" type A (1) class IN (1)
	buildQuery := func(qtype uint16) []byte {
		req := make([]byte, 12)
		binary.BigEndian.PutUint16(req[0:2], 0xCAFE)
		req[2] = 0x01 // RD=1
		binary.BigEndian.PutUint16(req[4:6], 1)
		for _, lbl := range []string{"captive", "apple", "com"} {
			req = append(req, byte(len(lbl)))
			req = append(req, lbl...)
		}
		req = append(req, 0)
		var tail [4]byte
		binary.BigEndian.PutUint16(tail[0:2], qtype)
		binary.BigEndian.PutUint16(tail[2:4], dnsClassIN)
		req = append(req, tail[:]...)
		return req
	}

	respA := dns.HandleQuery(buildQuery(dnsTypeA))
	if len(respA) < 16 {
		t.Fatalf("expected A response, got len=%d", len(respA))
	}
	if binary.BigEndian.Uint16(respA[0:2]) != 0xCAFE {
		t.Fatal("transaction ID mismatch")
	}
	if binary.BigEndian.Uint16(respA[6:8]) != 1 {
		t.Fatalf("expected ANCOUNT=1, got %d", binary.BigEndian.Uint16(respA[6:8]))
	}
	gotIP := net.IP(respA[len(respA)-4:]).String()
	if gotIP != "192.168.50.1" {
		t.Fatalf("expected wildcard IP 192.168.50.1, got %s", gotIP)
	}

	// AAAA query (type 28) should return NOERROR with 0 answers
	respAAAA := dns.HandleQuery(buildQuery(28))
	if len(respAAAA) == 0 || binary.BigEndian.Uint16(respAAAA[6:8]) != 0 {
		t.Fatalf("expected 0 answers for AAAA query")
	}
}

func TestAPConfigValidationAndMockLifecycle(t *testing.T) {
	cfg := NormalizeAPConfig(APConfig{Enabled: true})
	if err := ValidateAPConfig(cfg); err != nil {
		t.Fatalf("default APConfig should be valid: %v", err)
	}
	conf := BuildWPASupplicantAPConf(cfg, "US")
	if !strings.Contains(conf, "mode=2") || !strings.Contains(conf, "frequency=2437") || !strings.Contains(conf, `ssid="MonsDVM-Setup"`) {
		t.Fatalf("unexpected wpa_supplicant AP conf:\n%s", conf)
	}

	// Short password fails
	bad := cfg
	bad.Password = "short"
	if err := ValidateAPConfig(bad); err == nil {
		t.Fatal("expected error for <8 char AP password")
	}
	// Empty password (open AP) succeeds
	open := cfg
	open.Password = ""
	if err := ValidateAPConfig(open); err != nil {
		t.Fatalf("open AP should be valid: %v", err)
	}
	if !strings.Contains(BuildWPASupplicantAPConf(open, "US"), "key_mgmt=NONE") {
		t.Fatal("expected key_mgmt=NONE for open AP")
	}

	// Mock Start/Stop lifecycle
	mgr := NewManager(Options{Mock: true})
	var changes int
	ap := NewAPController(mgr, cfg, func(APStatus) { changes++ }, nil)
	ctx := context.Background()
	if err := ap.StartAP(ctx, "manual"); err != nil {
		t.Fatalf("StartAP: %v", err)
	}
	if !ap.IsActive() {
		t.Fatal("expected AP active")
	}
	if err := ap.StopAP(ctx); err != nil {
		t.Fatalf("StopAP: %v", err)
	}
	if ap.IsActive() || changes < 2 {
		t.Fatalf("expected AP stopped and callbacks fired, active=%v changes=%d", ap.IsActive(), changes)
	}
}

// Saving a network must not disconnect the phone that sends it.
func TestSavingDuringSetupKeepsTheAP(t *testing.T) {
	old := apConfPath
	apConfPath = filepath.Join(t.TempDir(), "ap.conf")
	t.Cleanup(func() { apConfPath = old })
	runner := &mockRunner{}
	conf := filepath.Join(t.TempDir(), "wpa_supplicant.conf")
	mgr := NewManager(Options{Interface: "wlan0", ConfPath: conf, Runner: runner})
	if err := os.WriteFile(apConfPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := mgr.AddOrUpdateNetwork(ctx, AddNetworkRequest{SSID: "Home", PSK: "12345678"}); err != nil {
		t.Fatal(err)
	}
	if runner.hasCall("wpa_cli", "-i", "wlan0", "reconfigure") {
		t.Error("the access point is restarted")
	}
	if err := os.Remove(apConfPath); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AddOrUpdateNetwork(ctx, AddNetworkRequest{SSID: "Home", PSK: "12345679"}); err != nil {
		t.Fatal(err)
	}
	if !runner.hasCall("wpa_cli", "-i", "wlan0", "reconfigure") {
		t.Error("the client does not get the new password")
	}
}

func TestPortalTellsWhatDidNotWork(t *testing.T) {
	mgr := NewManager(Options{Mock: true, ConfPath: filepath.Join(t.TempDir(), "wpa.conf")})
	ap := NewAPController(mgr, NormalizeAPConfig(APConfig{Enabled: true}), nil, nil)
	ctx := context.Background()
	ap.Tried("Home")
	if ap.Status().FailedSSID != "" || ap.Joined() != "Home" {
		t.Error("too early")
	}
	if err := ap.StartAP(ctx, reasonUnreachable); err != nil {
		t.Fatal(err)
	}
	if ap.Status().FailedSSID != "Home" || ap.Joined() != "" {
		t.Errorf("%+v", ap.Status())
	}
	ap.Tried("Other")
	_ = ap.StopAP(ctx)
	if ap.Status().FailedSSID != "" || ap.Joined() != "Other" {
		t.Error("the old failure is still shown")
	}
}
