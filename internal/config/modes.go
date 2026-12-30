package config

import "strings"

// ModesConfig holds the digital modes other than DMR.
type ModesConfig struct {
	// Seconds a mode keeps the modem after a call from the radio or the network,
	// so that a reply is not lost to another mode.
	RFHang  int `json:"rf_hang"`
	NetHang int `json:"net_hang"`

	DStar  DStarConfig  `json:"dstar"`
	YSF    YSFConfig    `json:"ysf"`
	P25    P25Config    `json:"p25"`
	NXDN   NXDNConfig   `json:"nxdn"`
	M17    M17Config    `json:"m17"`
	POCSAG POCSAGConfig `json:"pocsag"`

	// Reflectors that are not in the public lists, or that replace an entry.
	Hosts []HostConfig `json:"hosts,omitempty"`
}

// HostConfig is a reflector added by the user.
type HostConfig struct {
	List string `json:"list"` // "ysf", "p25", "nxdn", "m17", "ref", "xrf", "dcs", "xlx" or "fcs"
	ID   string `json:"id"`   // as chosen in the settings, e.g. "12345" or "M17-ABC"
	Name string `json:"name,omitempty"`
	Host string `json:"host"`
	Port int    `json:"port,omitempty"` // 0: the usual one
}

type DStarConfig struct {
	Enable      bool    `json:"enable"`
	Module      string  `json:"module"`    // A to D; B is 70 cm, C is 2 m
	Reflector   string  `json:"reflector"` // linked at start, e.g. "REF030 C"; "" for none
	SelfOnly    bool    `json:"self_only"`
	AckReply    bool    `json:"ack_reply"`    // answer a call from the radio with its status
	URCallLinks bool    `json:"urcall_links"` // the radio may link and unlink with its URCALL
	TXLevel     float64 `json:"tx_level"`     // percent
}

type YSFConfig struct {
	Enable       bool    `json:"enable"`
	Reflector    string  `json:"reflector"` // YSF reflector or FCS room, "" for none
	SelfOnly     bool    `json:"self_only"`
	LowDeviation bool    `json:"low_deviation"`
	WiresX       bool    `json:"wires_x"` // the radio may choose reflectors
	TXHang       int     `json:"tx_hang"`
	TXLevel      float64 `json:"tx_level"`
}

type P25Config struct {
	Enable    bool    `json:"enable"`
	ID        uint32  `json:"id"`        // 0: the DMR ID
	NAC       uint16  `json:"nac"`       // decimal; 659 is 0x293
	Talkgroup uint16  `json:"talkgroup"` // linked at start, 0 for none
	SelfOnly  bool    `json:"self_only"`
	TXHang    int     `json:"tx_hang"`
	TXLevel   float64 `json:"tx_level"`
}

type NXDNConfig struct {
	Enable    bool    `json:"enable"`
	ID        uint16  `json:"id"`
	RAN       uint8   `json:"ran"` // 0 to 63
	Talkgroup uint16  `json:"talkgroup"`
	SelfOnly  bool    `json:"self_only"`
	TXHang    int     `json:"tx_hang"`
	TXLevel   float64 `json:"tx_level"`
}

type M17Config struct {
	Enable    bool    `json:"enable"`
	CAN       uint8   `json:"can"` // 0 to 15
	Module    string  `json:"module"`
	Reflector string  `json:"reflector"` // e.g. "M17-M17 C"
	SelfOnly  bool    `json:"self_only"`
	TXHang    int     `json:"tx_hang"`
	TXLevel   float64 `json:"tx_level"`
}

type POCSAGConfig struct {
	Enable    bool     `json:"enable"`
	Frequency uint32   `json:"frequency"` // Hz
	Server    string   `json:"server"`    // DAPNET core
	Port      int      `json:"port"`
	AuthKey   string   `json:"auth_key"`
	WhiteList []uint32 `json:"white_list,omitempty"` // send only to these pagers
	BlackList []uint32 `json:"black_list,omitempty"`
	TXLevel   float64  `json:"tx_level"`
}

// Any reports whether a mode other than DMR is on.
func (m *ModesConfig) Any() bool {
	return m.DStar.Enable || m.YSF.Enable || m.P25.Enable || m.NXDN.Enable || m.M17.Enable || m.POCSAG.Enable
}

func (m *ModesConfig) normalize() {
	seconds := func(v *int, def int) {
		if *v <= 0 || *v > 600 {
			*v = def
		}
	}
	level := func(v *float64) {
		if *v <= 0 || *v > 100 {
			*v = 50
		}
	}
	module := func(s *string, last byte, def string) {
		*s = strings.ToUpper(strings.TrimSpace(*s))
		if len(*s) != 1 || (*s)[0] < 'A' || (*s)[0] > last {
			*s = def
		}
	}
	seconds(&m.RFHang, 20)
	seconds(&m.NetHang, 20)
	seconds(&m.YSF.TXHang, 4)
	seconds(&m.P25.TXHang, 5)
	seconds(&m.NXDN.TXHang, 5)
	seconds(&m.M17.TXHang, 5)
	for _, v := range []*float64{&m.DStar.TXLevel, &m.YSF.TXLevel, &m.P25.TXLevel, &m.NXDN.TXLevel, &m.M17.TXLevel, &m.POCSAG.TXLevel} {
		level(v)
	}
	module(&m.DStar.Module, 'D', "B")
	module(&m.M17.Module, 'Z', "B")
	for _, s := range []*string{&m.DStar.Reflector, &m.YSF.Reflector, &m.M17.Reflector, &m.POCSAG.AuthKey, &m.POCSAG.Server} {
		*s = strings.TrimSpace(*s)
	}
	if m.P25.NAC == 0 || m.P25.NAC > 0xFFF {
		m.P25.NAC = 0x293
	}
	if m.NXDN.RAN > 63 {
		m.NXDN.RAN = 1
	}
	if m.M17.CAN > 15 {
		m.M17.CAN = 0
	}
	if m.POCSAG.Frequency == 0 {
		m.POCSAG.Frequency = 439987500
	}
	if m.POCSAG.Server == "" {
		m.POCSAG.Server = "dapnet.afu.rwth-aachen.de"
	}
	if m.POCSAG.Port <= 0 || m.POCSAG.Port > 65535 {
		m.POCSAG.Port = 43434
	}
}
