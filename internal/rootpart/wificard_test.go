package rootpart

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"monsdvm/internal/wifi"
)

type importer struct{ got []wifi.AddNetworkRequest }

func (i *importer) Import(_ context.Context, r wifi.AddNetworkRequest) error {
	i.got = append(i.got, r)
	return nil
}

func TestImportWiFi(t *testing.T) {
	run := func(fn func() error) error { return fn() }
	full := func(fn func() error) error { _ = fn(); return errors.New("card is full") }
	for name, c := range map[string]struct {
		file, text  string
		save        func(func() error) error
		taken, gone bool
	}{
		"normal":         {"wifi.txt", "ssid=Home\npassword=12345678", run, true, true},
		"hidden ending":  {"wifi.txt.txt", "ssid=Home\npassword=12345678", run, true, true},
		"mistake":        {"wifi.txt", "ssid=Home\npassword=1", run, false, false},
		"huge":           {"wifi.txt", "ssid=Home\npassword=12345678\n#" + strings.Repeat("x", maxWiFiFile), run, false, false},
		"not saved":      {"wifi.txt", "ssid=Home\npassword=12345678", full, true, false},
		"only the model": {"wifi-example.txt", "ssid=Home\npassword=12345678", run, false, false},
	} {
		card, m := t.TempDir(), &importer{}
		path := filepath.Join(card, c.file)
		if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		importWiFi(card, m, c.save, run)
		if (len(m.got) == 1) != c.taken {
			t.Errorf("%s: imported %+v", name, m.got)
		}
		if _, err := os.Stat(path); (err != nil) != c.gone {
			t.Errorf("%s: file deleted: %v", name, err != nil)
		}
	}
}

// The file that comes with the image must work once it is filled in.
func TestWiFiExample(t *testing.T) {
	b, err := os.ReadFile("../../alpine/wifi-example.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wifi.ParseCardFile(b); err == nil {
		t.Error("the unchanged example is accepted")
	}
	text := strings.NewReplacer("ssid=\r\n", "ssid=Home\r\n", "password=\r\n", "password=12345678\r\n").Replace(string(b))
	if req, err := wifi.ParseCardFile([]byte(text)); err != nil || req.SSID != "Home" || req.PSK != "12345678" || req.Country != "US" {
		t.Errorf("%+v %v", req, err)
	}
}
