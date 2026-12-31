package rootpart

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"monsdvm/internal/persist"
	"monsdvm/internal/wifi"
)

// Windows hides ".txt", so that some files get it twice.
var wifiFiles = []string{"wifi.txt", "wifi.txt.txt"}

const maxWiFiFile = 4 << 10

// ImportWiFi takes over the Wi-Fi network that the user has written to wifi.txt on the SD
// card, and then deletes the file. A file with a mistake stays, and the log says why.
func ImportWiFi() {
	st := persist.Detect()
	if st.Mode != persist.ModeAlpineDisklessRO || !st.HasLBU {
		return
	}
	importWiFi(st.MountPoint, wifi.NewManager(wifi.Options{}), persist.WithWrite, persist.OnCard)
}

type wifiImporter interface {
	Import(context.Context, wifi.AddNetworkRequest) error
}

func importWiFi(card string, m wifiImporter, save, onCard func(func() error) error) {
	for _, name := range wifiFiles {
		path := filepath.Join(card, name)
		b, err := readSmall(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var req wifi.AddNetworkRequest
		if err == nil {
			req, err = wifi.ParseCardFile(b)
		}
		if err == nil {
			err = save(func() error { return m.Import(context.Background(), req) })
		}
		if err != nil {
			log.Printf("Wi-Fi from %s on the SD card was not taken over: %v", name, err)
			continue
		}
		log.Printf("Wi-Fi network %q taken over from %s on the SD card", req.SSID, name)
		// Only now, or a power cut could lose both.
		if err := onCard(func() error { return os.Remove(path) }); err != nil {
			log.Printf("Could not delete %s: %v", name, err)
		}
		return
	}
}

func readSmall(path string) ([]byte, error) {
	if fi, err := os.Lstat(path); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() || fi.Size() > maxWiFiFile {
		return nil, errors.New("not a small text file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxWiFiFile))
}
