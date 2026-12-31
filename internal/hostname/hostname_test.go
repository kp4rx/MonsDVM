package hostname

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"monsdvm": "monsdvm", " Shack-Pi ": "shack-pi", "a": "a", "2m": "2m", strings.Repeat("a", 32): strings.Repeat("a", 32),
		"": "", "-a": "", "a-": "", "a b": "", "a.b": "", "a_b": "", "a\nb": "", "a\n": "a", "../x": "", "$(id)": "", "ñu": "", "123": "",
		"localhost": "", strings.Repeat("a", 33): "",
	} {
		got, err := Clean(in)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
}

func TestSet(t *testing.T) {
	origEtc, origSet := etc, set
	t.Cleanup(func() { etc, set = origEtc, origSet })
	kernel := ""
	set = func(n string) error { kernel = n; return nil }
	const v6 = "::1\t\tlocalhost localhost.localdomain\n"
	for name, c := range map[string]struct{ hosts, want string }{
		"image":   {"127.0.0.1\tlocalhost.localdomain localhost monsdvm\n" + v6, "127.0.0.1\tlocalhost.localdomain localhost shack\n" + v6},
		"no name": {"127.0.0.1 localhost\n192.0.2.7 nas monsdvm\n", "127.0.0.1\tlocalhost shack\n192.0.2.7 nas monsdvm\n"},
		"comment": {"# mine\n127.0.0.1 localhost # x\n127.0.1.1 monsdvm\n", "# mine\n127.0.0.1\tlocalhost shack # x\n127.0.1.1\tshack\n"},
		"empty":   {"", "127.0.0.1\tlocalhost shack\n"},
	} {
		etc = t.TempDir()
		for f, text := range map[string]string{"hosts": c.hosts, "hostname": "monsdvm\n"} {
			if err := os.WriteFile(filepath.Join(etc, f), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 { // the second time changes nothing
			if err := Set("Shack"); err != nil {
				t.Fatal(err)
			}
			hosts, _ := os.ReadFile(filepath.Join(etc, "hosts"))
			host, _ := os.ReadFile(filepath.Join(etc, "hostname"))
			left, _ := os.ReadDir(etc)
			if string(hosts) != c.want || string(host) != "shack\n" || kernel != "shack" || len(left) != 2 {
				t.Errorf("%s: %q %q %q %v", name, hosts, host, kernel, left)
			}
		}
		if Set("a\nb") == nil {
			t.Error("bad name accepted")
		}
	}
}
