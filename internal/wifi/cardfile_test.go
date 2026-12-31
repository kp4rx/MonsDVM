package wifi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCardFile(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		want AddNetworkRequest
	}{
		"plain":   {"ssid=Home\npassword=12345678\n", AddNetworkRequest{SSID: "Home", PSK: "12345678"}},
		"windows": {"\xef\xbb\xbf# comment\r\nSSID = Home net \r\nPassword= a=b #c 12 \r\ncountry=de\r\nhidden=Yes\r\n", AddNetworkRequest{SSID: "Home net", PSK: "a=b #c 12", Country: "DE", Hidden: true}},
		"quotes":  {"ssid=\" Home \"\npassword=\"12345678 \"", AddNetworkRequest{SSID: " Home ", PSK: "12345678 "}},
		"open":    {"ssid=Café\npassword=\nhidden=no", AddNetworkRequest{SSID: "Café"}},
	} {
		c.want.Priority = 10
		if got, err := ParseCardFile([]byte(c.text)); err != nil || got != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	for name, text := range map[string]string{
		"empty":         "",
		"unfilled":      "ssid=\npassword=\n",
		"short":         "ssid=Home\npassword=1234567",
		"quote inside":  "ssid=Home\"\npassword=12345678",
		"backslash":     "ssid=Home\npassword=12345678\\",
		"tab":           "ssid=Ho\tme\npassword=12345678",
		"country":       "ssid=Home\npassword=12345678\ncountry=USA",
		"twice":         "ssid=Home\nssid=Other\npassword=12345678",
		"other setting": "ssid=Home\npassword=12345678\nopensc_engine_path=/tmp/x.so",
		"no value":      "ssid=Home\nsecret-word",
		"UTF-16":        "s\x00s\x00i\x00d\x00=\x00H\x00",
		"rich text":     "{\\rtf1 ssid=Home}",
	} {
		if got, err := ParseCardFile([]byte(text)); err == nil {
			t.Errorf("%s: accepted as %+v", name, got)
		} else if strings.Contains(err.Error(), "secret-word") || strings.Contains(err.Error(), "1234567") {
			t.Errorf("%s: the log would show the password: %v", name, err)
		}
	}
}

// Whatever the file says, wpa_supplicant.conf gets one network and no other line.
func FuzzCardFile(f *testing.F) {
	f.Add("Home", "12345678", "US")
	f.Add("x\"\n}\nopensc_engine_path=/x", "12345678\"\nnetwork={", "U\n")
	f.Fuzz(func(t *testing.T, ssid, psk, country string) {
		req, err := ParseCardFile([]byte("ssid=" + ssid + "\npassword=" + psk + "\ncountry=" + country))
		if err != nil {
			return
		}
		conf := filepath.Join(t.TempDir(), "wpa.conf")
		m := NewManager(Options{ConfPath: conf, Runner: &mockRunner{}})
		if err := m.Import(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(conf)
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			key, _, _ := strings.Cut(strings.TrimSpace(line), "=")
			switch key {
			case "ctrl_interface", "ap_scan", "update_config", "country", "network", "ssid", "psk", "key_mgmt", "priority", "scan_ssid", "}", "":
			default:
				t.Fatalf("line %q", line)
			}
		}
		saved, err := m.ListSaved()
		if err != nil || len(saved) != 1 || saved[0].SSID != req.SSID {
			t.Fatalf("%+v %v", saved, err)
		}
	})
}

func TestImportBeforeTheClientRuns(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "wpa.conf")
	m := NewManager(Options{ConfPath: conf, Runner: &mockRunner{handler: func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("wpa_supplicant is not running")
	}}})
	if err := m.Import(context.Background(), AddNetworkRequest{SSID: "Home", PSK: "12345678"}); err != nil {
		t.Fatal(err)
	}
	if saved, err := m.ListSaved(); err != nil || len(saved) != 1 {
		t.Errorf("%+v %v", saved, err)
	}
}
