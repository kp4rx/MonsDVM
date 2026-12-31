// Package release is the format of MonsDVM updates: which program belongs to a
// version, signed by the maintainer. The console only passes releases on; what
// counts for a hotspot is the signature (docs/remote-protocol.md, Updates).
//
// The master copy is in the MonsDVM repository; monsdvm-remote has a copy.
//
// SPDX-License-Identifier: GPL-2.0-only
package release

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	Product = "monsdvm"
	Arch    = "linux-armv6" // of the Pi Zero W, the only one so far

	MaxManifest = 16 << 10
	MaxProgram  = 64 << 20 // unpacked; the packed file must be smaller too
	maxNotes    = 4000     // bytes

	magic   = "MDVMUPD1"
	context = "monsdvm release v1\x00" // so that a signature fits nothing else
)

// PublicKey checks the releases (the private one is made with `go run
// ./cmd/release keygen` and never leaves the maintainer's computer). Tests may
// replace it.
var PublicKey = mustKey("824c9c2837bccddfd2e061a0924a46518dc85e0e040ed86a78420a629ad83271")

func mustKey(s string) ed25519.PublicKey {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		panic("release: bad public key")
	}
	return b
}

// Manifest describes one release.
type Manifest struct {
	Product string `json:"product"`
	Version string `json:"version"` // "0.9" or "0.9.1"
	Arch    string `json:"arch"`
	Date    string `json:"date"` // YYYY-MM-DD
	Notes   string `json:"notes,omitempty"`
	Size    int64  `json:"size"`   // of the unpacked program
	SHA256  string `json:"sha256"` // of the unpacked program, lowercase hexadecimal
	GzSize  int64  `json:"gz_size"`
}

// Signed is a manifest as it travels: the exact bytes that were signed. In JSON
// both are base64.
type Signed struct {
	Manifest  []byte `json:"manifest"`
	Signature []byte `json:"signature"`
}

// Sign makes the signed form of m.
func Sign(key ed25519.PrivateKey, m Manifest) (Signed, error) {
	if err := m.check(); err != nil {
		return Signed{}, err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return Signed{}, err
	}
	return Signed{Manifest: b, Signature: ed25519.Sign(key, append([]byte(context), b...))}, nil
}

// Open checks the signature and only then reads the manifest.
func (s Signed) Open() (Manifest, error) {
	var m Manifest
	if len(s.Manifest) > MaxManifest {
		return m, errors.New("the description of the release is too large")
	}
	if !ed25519.Verify(PublicKey, append([]byte(context), s.Manifest...), s.Signature) {
		return m, errors.New("the release is not signed with the MonsDVM key")
	}
	if err := json.Unmarshal(s.Manifest, &m); err != nil {
		return Manifest{}, fmt.Errorf("the description of the release cannot be read: %w", err)
	}
	if err := m.check(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

var hexSum = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (m Manifest) check() error {
	_, dateErr := time.Parse(time.DateOnly, m.Date)
	switch {
	case m.Product != Product:
		return errors.New("this is not a MonsDVM release")
	case m.Arch != Arch:
		return fmt.Errorf("unknown kind of computer %q", m.Arch)
	case !ValidVersion(m.Version):
		return fmt.Errorf("%q is not a version like 0.9 or 0.9.1", m.Version)
	case dateErr != nil:
		return errors.New("the release has no valid date")
	case m.Size <= 0 || m.Size > MaxProgram || m.GzSize <= 0 || m.GzSize > MaxProgram:
		return errors.New("the release has an impossible size")
	case !hexSum.MatchString(m.SHA256):
		return errors.New("the release has no valid checksum")
	case len(m.Notes) > maxNotes || !utf8.ValidString(m.Notes) || strings.ContainsFunc(m.Notes, func(r rune) bool { return r != '\n' && unicode.IsControl(r) }):
		return fmt.Errorf("the notes must be plain text of at most %d bytes", maxNotes)
	}
	return nil
}

// A bundle is the one file that the maintainer uploads to the console:
// magic | length of the signed part (4 bytes, big endian) | Signed as JSON | gzip of the program

// WriteBundle writes the header; the packed program must follow.
func WriteBundle(w io.Writer, s Signed) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	head := binary.BigEndian.AppendUint32([]byte(magic), uint32(len(b)))
	_, err = w.Write(append(head, b...))
	return err
}

// ReadBundle checks the header and leaves r at the packed program, which the
// caller must still compare with GzSize, Size and SHA256.
func ReadBundle(r io.Reader) (Signed, Manifest, error) {
	head := make([]byte, len(magic)+4)
	if _, err := io.ReadFull(r, head); err != nil || !bytes.HasPrefix(head, []byte(magic)) {
		return Signed{}, Manifest{}, errors.New("this is not a MonsDVM update file")
	}
	n := binary.BigEndian.Uint32(head[len(magic):])
	if n > 2*MaxManifest {
		return Signed{}, Manifest{}, errors.New("this is not a MonsDVM update file")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return Signed{}, Manifest{}, errors.New("the update file is incomplete")
	}
	var s Signed
	if err := json.Unmarshal(b, &s); err != nil {
		return Signed{}, Manifest{}, errors.New("this is not a MonsDVM update file")
	}
	m, err := s.Open()
	return s, m, err
}

var version = regexp.MustCompile(`^(0|[1-9][0-9]{0,4})(\.(0|[1-9][0-9]{0,4})){1,2}$`)

func ValidVersion(v string) bool { return version.MatchString(v) }

// Newer reports whether version a is newer than b. 0.9 and 0.9.0 are the same.
// An invalid version is never newer, and nothing is newer than an invalid one.
func Newer(a, b string) bool {
	if !ValidVersion(a) || !ValidVersion(b) {
		return false
	}
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range 3 {
		var p, q int
		if i < len(x) {
			p, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			q, _ = strconv.Atoi(y[i])
		}
		if p != q {
			return p > q
		}
	}
	return false
}
