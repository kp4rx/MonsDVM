package modem

import (
	"slices"
	"testing"

	"monsdvm/internal/config"
	"monsdvm/internal/mode"
)

func allModes() *config.Config {
	cfg := config.DefaultConfig()
	m := &cfg.Modes
	m.DStar.Enable, m.YSF.Enable, m.P25.Enable, m.NXDN.Enable, m.M17.Enable, m.POCSAG.Enable = true, true, true, true, true, true
	cfg.Normalize()
	m.DStar.TXLevel, m.YSF.TXLevel, m.P25.TXLevel, m.NXDN.TXLevel, m.M17.TXLevel, m.POCSAG.TXLevel = 10, 20, 30, 40, 60, 70
	m.YSF.TXHang, m.P25.TXHang, m.NXDN.TXHang, m.M17.TXHang = 4, 5, 6, 7
	m.YSF.LowDeviation = true
	return cfg
}

func TestModeConfigFrames(t *testing.T) {
	cfg := allModes()
	v1 := BuildSetConfig1Frame(cfg)
	if v1[3]&0x08 == 0 || v1[4] != 0x7F {
		t.Errorf("v1 flags %02X %02X", v1[3], v1[4])
	}
	want := []byte{LevelToByte(40), 4, LevelToByte(70), 0, 5, 6, LevelToByte(60), 7}
	if !slices.Equal(v1[18:26], want) || v1[12] != LevelToByte(10) || v1[14] != LevelToByte(20) || v1[15] != LevelToByte(30) {
		t.Errorf("v1 % X", v1)
	}
	v2 := BuildSetConfig2Frame(cfg)
	if v2[4] != 0x5F || v2[5] != 0x01 || v2[17] != LevelToByte(60) || v2[18] != LevelToByte(70) || !slices.Equal(v2[23:27], []byte{4, 5, 6, 7}) {
		t.Errorf("v2 % X", v2)
	}
}

func TestModeFrames(t *testing.T) {
	mock := NewAutoMockTransport()
	m := New(allModes(), mock)
	if err := m.Open(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Clock(250); err != nil {
		t.Fatal(err)
	}
	_ = m.Clock(10)
	if missing := m.Unsupported(); len(missing) != 0 {
		t.Errorf("reported as missing: %v", missing)
	}
	// From here on a firmware without NXDN, M17 and POCSAG.
	mock.mu.Lock()
	mock.enabled = Cap1DStar | Cap1DMR | Cap1YSF | Cap1P25
	mock.mu.Unlock()
	if err := m.Clock(250); err != nil {
		t.Fatal(err)
	}
	_ = m.Clock(10)
	for _, id := range []mode.ID{mode.NXDN, mode.M17, mode.POCSAG} {
		if !slices.Contains(m.Unsupported(), id) {
			t.Errorf("%s is not reported as missing: %v", id, m.Unsupported())
		}
	}
	mock.ResetWritten()
	for _, f := range [][]byte{{mode.TagHeader, 1}, {mode.TagData, 2}, {mode.TagEOT}} {
		if err := m.WriteMode(mode.DStar, f); err != nil {
			t.Fatal(err)
		}
	}
	_ = m.WriteMode(mode.NXDN, []byte{mode.TagData, 1})
	if m.WriteMode(mode.YSF, []byte{mode.TagHeader, 1}) == nil || m.WriteMode(mode.P25, make([]byte, 254)) == nil || m.WriteMode(mode.YSF, nil) == nil {
		t.Error("bad frame accepted")
	}
	for range 10 {
		_ = m.Clock(10)
	}
	var got []byte
	for _, f := range mock.WrittenFrames() {
		if f[2] >= CmdDStarHeader && f[2] <= CmdPOCSAGData {
			got = append(got, f[2])
		}
	}
	if !slices.Equal(got, []byte{CmdDStarHeader, CmdDStarData, CmdDStarEOT}) {
		t.Errorf("sent % X", got)
	}

	mock.InjectFrame(CmdM17EOT)
	mock.InjectFrame(CmdNXDNLost)
	mock.InjectFrame(CmdP25Header, 5, 6)
	_ = m.Clock(10)
	for id, want := range map[mode.ID][]byte{mode.M17: {mode.TagEOT}, mode.NXDN: {mode.TagLost}, mode.P25: {mode.TagHeader, 5, 6}} {
		if f, ok := m.ReadMode(id); !ok || !slices.Equal(f, want) {
			t.Errorf("%s: % X, want % X", id, f, want)
		}
	}
}
