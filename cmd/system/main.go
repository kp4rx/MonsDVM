// Command system makes the signed system releases: Alpine Linux for the SD card.
// See docs/system-updates.md.
//
//	go run ./cmd/system pack -version 2027.1.0 -alpine alpine-rpi-3.25.1-armhf.tar.gz -packages dist/apks \
//	    -url https://github.com/kp4rx/MonsDVM-system/releases/download -o dist/system [-security] [-min-app 1.2] [-notes FILE]
//
// SPDX-License-Identifier: GPL-2.0-only
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"monsdvm/internal/release"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 || os.Args[1] != "pack" {
		log.Fatal("usage: system pack -version V -alpine FILE -packages FOLDER -url ADDRESS -o FOLDER")
	}
	if err := pack(os.Args[2:]); err != nil {
		log.Fatal(err)
	}
}

func pack(args []string) error {
	fs := flag.NewFlagSet("pack", flag.ExitOnError)
	m := release.System{Product: release.SystemProduct, Arch: release.Arch, Date: time.Now().Format(time.DateOnly)}
	fs.StringVar(&m.Version, "version", "", "year.month.number")
	fs.StringVar(&m.MinApp, "min-app", "", "oldest MonsDVM for it")
	fs.BoolVar(&m.Security, "security", false, "it fixes a security fault")
	alpine := fs.String("alpine", "", "alpine-rpi-*-armhf.tar.gz")
	apks := fs.String("packages", "", "folder made by alpine/fetch-packages.sh")
	address := fs.String("url", "", "where the releases are, without the version")
	notes := fs.String("notes", "", "text file: what is new")
	out := fs.String("o", "", "folder to write")
	_ = fs.Parse(args)
	if *alpine == "" || *apks == "" || *address == "" || *out == "" {
		return errors.New("pack needs -version, -alpine, -packages, -url and -o")
	}
	boot, err := bootFiles(*alpine, &m)
	if err != nil {
		return err
	}
	packages := map[string][]byte{}
	found, err := filepath.Glob(filepath.Join(*apks, "armhf", "*"))
	if err != nil {
		return err
	}
	for _, f := range found {
		if packages["apks/armhf/"+filepath.Base(f)], err = os.ReadFile(f); err != nil {
			return err
		}
	}
	if packages["apks/armhf/APKINDEX.tar.gz"] == nil {
		return fmt.Errorf("no packages in %s", *apks)
	}
	if *notes != "" {
		b, err := os.ReadFile(*notes)
		if err != nil {
			return err
		}
		m.Notes = strings.TrimSpace(string(b))
	}
	key, err := loadKey()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	for _, p := range []struct {
		name  string
		files map[string][]byte
	}{{release.PartBoot, boot}, {release.PartPackages, packages}} {
		var order []string
		for n := range p.files {
			order = append(order, n)
		}
		sort.Strings(order)
		var b bytes.Buffer
		index, err := release.WritePart(&b, p.name, p.files, order)
		if err != nil {
			return err
		}
		file := "monsdvm-system-" + m.Version + "-" + p.name + ".tar"
		if err := os.WriteFile(filepath.Join(*out, file), b.Bytes(), 0o644); err != nil {
			return err
		}
		m.Parts = append(m.Parts, release.Part{Name: p.name, URL: strings.TrimRight(*address, "/") + "/" + m.Version + "/" + file,
			Size: int64(b.Len()), SHA256: fmt.Sprintf("%x", sha256.Sum256(b.Bytes())), Index: index})
		fmt.Printf("%s: %d files, %.1f MB\n", file, len(order), float64(b.Len())/1e6)
	}
	signed, err := release.SignSystem(key, m)
	if err != nil {
		return err
	}
	if !ed25519.Verify(release.PublicKey, append([]byte("monsdvm system v1\x00"), signed.Manifest...), signed.Signature) {
		fmt.Println("WARNING: signed with another key than the one in the program. Hotspots refuse this; it is only good for tests.")
	}
	b, err := json.Marshal(signed)
	if err != nil {
		return err
	}
	fmt.Printf("System %s: Alpine %s, kernel %s\n", m.Version, m.Alpine, m.Kernel)
	return os.WriteFile(filepath.Join(*out, "monsdvm-system-"+m.Version+".json"), b, 0o644)
}

var (
	wanted = regexp.MustCompile(`^(boot/(vmlinuz|initramfs|modloop)-rpi|overlays/[^/]+\.(dtbo|dtb)|bcm2708-rpi-zero-w\.dtb|bcm2835-rpi-zero-w\.dtb)$`)
	sysmap = regexp.MustCompile(`^boot/System\.map-(.+)$`)
)

// bootFiles takes the files for the Pi Zero W out of an Alpine release.
func bootFiles(archive string, m *release.System) (map[string][]byte, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for t := tar.NewReader(z); ; {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(h.Name, "./")
		if s := sysmap.FindStringSubmatch(name); s != nil {
			m.Kernel = s[1]
		}
		if name != ".alpine-release" && !wanted.MatchString(name) {
			continue
		}
		b, err := io.ReadAll(t)
		if err != nil {
			return nil, err
		}
		if name == ".alpine-release" { // alpine-rpi-3.25.1 261215
			m.Alpine = strings.TrimPrefix(strings.Fields(string(b) + " ?")[0], "alpine-rpi-")
			continue
		}
		files[name] = b
	}
	for _, n := range []string{"boot/vmlinuz-rpi", "boot/initramfs-rpi", "boot/modloop-rpi", "bcm2708-rpi-zero-w.dtb", "overlays/miniuart-bt.dtbo", "overlays/vc4-kms-v3d.dtbo"} {
		if files[n] == nil {
			return nil, fmt.Errorf("%s is missing in %s", n, archive)
		}
	}
	return files, nil
}

// loadKey reads the key of cmd/release.
func loadKey() (ed25519.PrivateKey, error) {
	file := os.Getenv("MONSDVM_RELEASE_KEY")
	if file == "" {
		home, _ := os.UserHomeDir()
		file = filepath.Join(home, ".config", "monsdvm", "release.key")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the key file is damaged")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
