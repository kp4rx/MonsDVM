// Command release makes the signing key and the update files that are uploaded
// to the console. See docs/updates.md.
//
//	go run ./cmd/release keygen
//	go run ./cmd/release pack -version 0.9.1 -notes notes.txt -o dist/monsdvm-0.9.1.mdvm dist/monsdvm-linux-armv6
//
// SPDX-License-Identifier: GPL-2.0-only
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"monsdvm/internal/release"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		log.Fatal("usage: release keygen | release pack -version V [-notes FILE] -o FILE PROGRAM")
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen()
	case "pack":
		err = pack(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
}

func keyFile() string {
	if f := os.Getenv("MONSDVM_RELEASE_KEY"); f != "" {
		return f
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "monsdvm", "release.key")
}

// keygen never replaces a key: hotspots would refuse everything signed with a new one.
func keygen() error {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(keyFile()), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(keyFile(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(f, hex.EncodeToString(key.Seed())); err != nil {
		return err
	}
	fmt.Println(hex.EncodeToString(pub))
	return f.Close()
}

func loadKey() (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(keyFile())
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the key file is damaged")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func pack(args []string) error {
	fs := flag.NewFlagSet("pack", flag.ExitOnError)
	version := fs.String("version", "", "version, like 0.9.1")
	notes := fs.String("notes", "", "text file: what is new")
	out := fs.String("o", "", "update file to write")
	_ = fs.Parse(args)
	if fs.NArg() != 1 || *out == "" {
		return errors.New("pack needs -version, -o and the program")
	}
	program, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	if f, err := elf.NewFile(bytes.NewReader(program)); err != nil || f.Machine != elf.EM_ARM {
		return fmt.Errorf("%s is not a Linux program for the Pi Zero", fs.Arg(0))
	}
	// The hotspot asks the new program for its version before it installs it.
	if !bytes.Contains(program, []byte(*version)) {
		return fmt.Errorf("%s was not built as version %s", fs.Arg(0), *version)
	}
	var gz bytes.Buffer
	z, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	if _, err := z.Write(program); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	m := release.Manifest{Product: release.Product, Version: *version, Arch: release.Arch, Date: time.Now().Format(time.DateOnly),
		Size: int64(len(program)), SHA256: fmt.Sprintf("%x", sha256.Sum256(program)), GzSize: int64(gz.Len())}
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
	signed, err := release.Sign(key, m)
	if err != nil {
		return err
	}
	if _, err := signed.Open(); err != nil { // as the hotspot will do it
		return err
	}
	var b bytes.Buffer
	if err := release.WriteBundle(&b, signed); err != nil {
		return err
	}
	b.Write(gz.Bytes())
	if err := os.WriteFile(*out, b.Bytes(), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: MonsDVM %s, %.1f MB\n", *out, m.Version, float64(b.Len())/1e6)
	return nil
}
