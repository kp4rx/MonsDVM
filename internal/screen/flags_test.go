package screen

import "testing"

func TestFlags(t *testing.T) {
	files, err := flagFiles.ReadDir("flags")
	if err != nil || len(files) < 250 {
		t.Fatalf("%d flags, %v", len(files), err)
	}
	p := newPage(1280, 720)
	for _, f := range files {
		for _, h := range []int{1, 13, 32, 60} {
			if fl := p.flag(f.Name()[:2], h); fl == nil || fl.h != h {
				t.Fatalf("%s at height %d: %v", f.Name(), h, fl)
			}
		}
	}
	// Austria: red, white, red.
	at := p.flag("AT", 12)
	if top, mid := at.pix[2*16+8], at.pix[6*16+8]; top>>16 < 150 || top&0xFF > 90 || mid != 0xffffff {
		t.Errorf("Austria: %06x over %06x", top, mid)
	}
	for _, code := range []string{"", "U", "ZZ", "../", "USA"} {
		if p.flag(code, 12) != nil {
			t.Errorf("flag for %q", code)
		}
	}
}

func BenchmarkNewFlag(b *testing.B) {
	for i := 0; i < b.N; i++ {
		loadFlag("mx", 13)
	}
}
