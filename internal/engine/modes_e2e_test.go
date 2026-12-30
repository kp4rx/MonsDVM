package engine

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/display"
	"monsdvm/internal/modem"
)

func base40(s string) []byte {
	const chars = " ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-/."
	var v uint64
	for i := len(s) - 1; i >= 0; i-- {
		v = v*40 + uint64(strings.IndexByte(chars, s[i]))
	}
	return binary.BigEndian.AppendUint64(nil, v)[2:]
}

// A call from an M17 reflector and a page from DAPNET, with every mode on,
// from the network connection to the modem and the dashboard.
func TestModesEndToEnd(t *testing.T) {
	refl, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip(err)
	}
	defer refl.Close()
	core, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer core.Close()

	cfg := config.DefaultConfig()
	cfg.General.Callsign, cfg.General.ID = "N0CALL", 1234567
	cfg.DMR.DMRIdFile, cfg.Modem.RSSIMappingFile = "", ""
	cfg.Networks = nil
	m := &cfg.Modes
	m.RFHang, m.NetHang = 1, 1
	m.DStar.Enable, m.YSF.Enable, m.P25.Enable, m.NXDN.Enable = true, true, true, true
	m.M17.Enable, m.M17.Reflector = true, "M17-TST C"
	m.POCSAG.Enable, m.POCSAG.AuthKey = true, "test"
	m.POCSAG.Server, m.POCSAG.Port = "127.0.0.1", core.Addr().(*net.TCPAddr).Port
	m.Hosts = []config.HostConfig{{List: "m17", ID: "M17-TST", Name: "Test", Host: "127.0.0.1", Port: refl.LocalAddr().(*net.UDPAddr).Port}}

	// Nothing here may reach the internet.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	mock := modem.NewAutoMockTransport()
	eng := New(cfg, Options{ModemTx: mock, DisableI2C: true, OLEDBus: display.NopBus{}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer eng.Stop()

	if n := len(eng.Status().Modes); n != len(modeHandlers) {
		t.Fatalf("%d of %d modes started", n, len(modeHandlers))
	}
	// sent returns the modes the modem was put in and the data it got.
	sent := func(cmd byte) (modes []byte, frames int) {
		for _, f := range mock.WrittenFrames() {
			if f[2] == modem.CmdSetMode {
				modes = append(modes, f[3])
			}
			if f[2] == cmd {
				frames++
			}
		}
		return
	}

	buf := make([]byte, 100)
	refl.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, peer, err := refl.ReadFromUDP(buf)
	if err != nil || string(buf[:4]) != "CONN" {
		t.Fatalf("%q %v", buf[:n], err)
	}
	refl.WriteToUDP([]byte("ACKN"), peer)
	for i := range 10 {
		p := append([]byte("M17 \x12\x34"), base40("ALL")...)
		p = append(append(p, base40("W1AW")...), 0, 5)
		p = append(p, make([]byte, 14)...)
		p = binary.BigEndian.AppendUint16(p, uint16(i))
		if i == 9 {
			p[len(p)-2] |= 0x80
		}
		refl.WriteToUDP(append(p, make([]byte, 18)...), peer)
		time.Sleep(20 * time.Millisecond)
	}
	waitFor(t, "the M17 call", func() bool {
		h := eng.Status().LastHeard
		return len(h) == 1 && !h[0].Active && h[0].Mode == "M17" && h[0].SrcCallsign == "W1AW"
	})
	waitFor(t, "the M17 call at the modem", func() bool {
		modes, frames := sent(modem.CmdM17Stream)
		_, ends := sent(modem.CmdM17EOT)
		return slices.Contains(modes, modem.ModeM17) && frames == 10 && ends == 1
	})

	core.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	conn, err := core.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if s, _ := bufio.NewReader(conn).ReadString('\n'); !strings.HasSuffix(s, " n0call test]\r\n") {
		t.Fatalf("login %q", s)
	}
	// All time slots, so that the page goes out as soon as the M17 call is over.
	fmt.Fprintf(conn, "4:0123456789ABCDEF\r\n#01 6:1:12D687:3:Hello\r\n")
	for deadline := time.Now().Add(20 * time.Second); len(eng.Pages()) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("page not sent: %+v", eng.Status().Modes)
		}
	}
	if p := eng.Pages()[0]; p.Text != "Hello" {
		t.Errorf("%+v", p)
	}
	waitFor(t, "the page at the modem", func() bool {
		modes, frames := sent(modem.CmdPOCSAGData)
		return slices.Contains(modes, modem.ModePOCSAG) && frames > 0
	})
	// Then the modem listens for all modes again.
	waitFor(t, "the idle mode", func() bool { modes, _ := sent(0); return modes[len(modes)-1] == modem.ModeIdle })
}
