package qr

import (
	"bytes"
	"errors"
	"flag"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write testdata again; check it with another decoder afterwards")

// The codes in testdata were read correctly by an independent decoder (Core Image of macOS).
func TestKnownCodes(t *testing.T) {
	for name, c := range map[string]struct {
		text  string
		level Level
	}{
		"v1-L": {"MonsDVM", L}, // sizes from the smallest to the largest, and every level
		"v2-L": {WiFi("MonsDVM-Setup"), L},
		"v3-M": {WiFi("MonsDVM-Setup"), M},
		"v3-Q": {WiFi("MonsDVM-Setup"), Q},
		"v4-Q": {"http://monsdvm.local/setup?from=screen", Q},
		"v5-Q": {"http://192.168.100.100:8080/portal?" + strings.Repeat("x", 20), Q},
		"v5-M": {WiFi(strings.Repeat(";", 32)), M},
		"v6-M": {strings.Repeat("0123456789", 9), M},
		"v7-M": {strings.Repeat("0123456789", 12), M},
		"v8-Q": {strings.Repeat("abcdefghij", 10) + "Zürich", Q},
		"v9-M": {strings.Repeat("Hotspot 1:", 18), M},
	} {
		code, err := Encode(c.text, c.level)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := 17 + 4*int(name[1]-'0'); code.Size != want {
			t.Errorf("%s: %d modules, want %d", name, code.Size, want)
		}
		var got bytes.Buffer
		for y := 0; y < code.Size; y++ {
			for x := 0; x < code.Size; x++ {
				if code.Dark(x, y) {
					got.WriteByte('#')
				} else {
					got.WriteByte('.')
				}
			}
			got.WriteByte('\n')
		}
		file := filepath.Join("testdata", name+".txt")
		if *update {
			_ = os.MkdirAll("testdata", 0o755)
			_ = os.WriteFile(file, got.Bytes(), 0o644)
		}
		if want, err := os.ReadFile(file); err != nil || !bytes.Equal(got.Bytes(), want) {
			t.Errorf("%s: differs from the known code (%v)", name, err)
		}
		if dir := os.Getenv("QR_PNG"); dir != "" { // to check them with a decoder
			writePNG(t, filepath.Join(dir, name+".png"), code)
			_ = os.WriteFile(filepath.Join(dir, name+".txt"), []byte(c.text), 0o644)
		}
	}
}

func writePNG(t *testing.T, name string, c *Code) {
	const scale = 6
	n := (c.Size + 2*Quiet) * scale
	img := image.NewGray(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if !c.Dark(x/scale-Quiet, y/scale-Quiet) {
				img.SetGray(x, y, color.Gray{Y: 255})
			}
		}
	}
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

// A published example: the check words of "HELLO WORLD" in version 1-M.
func TestReedSolomon(t *testing.T) {
	data := []byte{32, 91, 11, 120, 209, 114, 220, 77, 67, 64, 236, 17, 236, 17, 236, 17}
	want := []byte{196, 35, 39, 119, 235, 215, 231, 226, 93, 23}
	if got := reedSolomon(data, 10); !bytes.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestLimits(t *testing.T) {
	for _, l := range []Level{L, M, Q} {
		n := dataWords(maxVersion, l) - 2
		if c, err := Encode(strings.Repeat("x", n), l); err != nil || c.Size != 53 {
			t.Errorf("level %d: %d bytes should fit: %v", l, n, err)
		}
		if _, err := Encode(strings.Repeat("x", n+1), l); !errors.Is(err, ErrTooLong) {
			t.Errorf("level %d: %v", l, err)
		}
	}
	if c, err := Encode("", M); err != nil || c.Size != 21 {
		t.Errorf("empty text: %v", err)
	}
}

func TestWiFiText(t *testing.T) {
	for ssid, want := range map[string]string{
		"MonsDVM-Setup": `WIFI:T:nopass;S:MonsDVM-Setup;;`,
		`a;b,c:d"e\f`:   `WIFI:T:nopass;S:a\;b\,c\:d\"e\\f;;`,
	} {
		if got := WiFi(ssid); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}
