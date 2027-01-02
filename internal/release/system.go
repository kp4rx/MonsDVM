package release

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// A system release is Alpine Linux for the SD card: kernel, drivers and packages. It
// is signed with the same key as the program, but one signature never fits the other.

const (
	SystemProduct = "monsdvm-system"
	PartBoot      = "boot"     // kernel, drivers, device settings
	PartPackages  = "packages" // the packages that the start installs into RAM

	MaxPart       = 128 << 20
	MaxIndex      = 128 << 10
	IndexName     = "INDEX" // first file of a part: checksum, size and name of the others
	systemContext = "monsdvm system v1\x00"
)

// System describes one system release.
type System struct {
	Product  string `json:"product"`
	Version  string `json:"version"` // year.month.number, like 2027.1.0
	Arch     string `json:"arch"`
	Alpine   string `json:"alpine"`
	Kernel   string `json:"kernel"`
	Date     string `json:"date"`
	Notes    string `json:"notes,omitempty"`
	Security bool   `json:"security,omitempty"` // fixes a security fault
	MinApp   string `json:"min_app,omitempty"`  // oldest MonsDVM that can run on it
	Parts    []Part `json:"parts"`
}

// Part is one file to download, an uncompressed tar archive.
type Part struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Index  string `json:"index"` // checksum of its INDEX: equal content has an equal index
}

func SignSystem(key ed25519.PrivateKey, m System) (Signed, error) {
	if err := m.check(); err != nil {
		return Signed{}, err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return Signed{}, err
	}
	return Signed{Manifest: b, Signature: ed25519.Sign(key, append([]byte(systemContext), b...))}, nil
}

// OpenSystem checks the signature and only then reads the description.
func (s Signed) OpenSystem() (System, error) {
	var m System
	if len(s.Manifest) > MaxManifest {
		return m, errors.New("the description of the system is too large")
	}
	if !ed25519.Verify(PublicKey, append([]byte(systemContext), s.Manifest...), s.Signature) {
		return m, errors.New("the system is not signed with the MonsDVM key")
	}
	if err := json.Unmarshal(s.Manifest, &m); err != nil {
		return System{}, fmt.Errorf("the description of the system cannot be read: %w", err)
	}
	if err := m.check(); err != nil {
		return System{}, err
	}
	return m, nil
}

var plain = regexp.MustCompile(`^[0-9a-zA-Z._-]{1,40}$`)

func (m System) check() error {
	_, dateErr := time.Parse(time.DateOnly, m.Date)
	switch {
	case m.Product != SystemProduct:
		return errors.New("this is not a MonsDVM system")
	case m.Arch != Arch:
		return fmt.Errorf("unknown kind of computer %q", m.Arch)
	case !ValidVersion(m.Version):
		return fmt.Errorf("%q is not a version like 2027.1.0", m.Version)
	case m.MinApp != "" && !ValidVersion(m.MinApp):
		return fmt.Errorf("%q is not a version of MonsDVM", m.MinApp)
	case !plain.MatchString(m.Alpine) || !plain.MatchString(m.Kernel):
		return errors.New("the system has no valid Alpine or kernel version")
	case dateErr != nil:
		return errors.New("the system has no valid date")
	case len(m.Notes) > maxNotes || !utf8.ValidString(m.Notes) || strings.ContainsFunc(m.Notes, func(r rune) bool { return r != '\n' && r < ' ' || r == 0x7f }):
		return fmt.Errorf("the notes must be plain text of at most %d bytes", maxNotes)
	case len(m.Parts) != 2 || m.Parts[0].Name != PartBoot || m.Parts[1].Name != PartPackages:
		return errors.New("the system must have the parts boot and packages")
	}
	for _, p := range m.Parts {
		u, err := url.Parse(p.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return fmt.Errorf("the part %s has no https address", p.Name)
		}
		if p.Size <= 0 || p.Size > MaxPart || !hexSum.MatchString(p.SHA256) || !hexSum.MatchString(p.Index) {
			return fmt.Errorf("the part %s has no valid size or checksum", p.Name)
		}
	}
	return nil
}

// File is one line of an INDEX.
type File struct {
	SHA256 string
	Size   int64
	Name   string
}

// The names that a part may contain. They cannot leave the folder of the system.
var partNames = map[string]*regexp.Regexp{
	PartBoot:     regexp.MustCompile(`^((boot|overlays)/[A-Za-z0-9][A-Za-z0-9._+-]{0,120}|bcm[a-z0-9-]{1,60}\.dtb)$`),
	PartPackages: regexp.MustCompile(`^apks/armhf/[A-Za-z0-9][A-Za-z0-9._+-]{0,120}$`),
}

// ParseIndex reads and checks the INDEX of a part.
func ParseIndex(part string, b []byte) ([]File, error) {
	allowed := partNames[part]
	if allowed == nil || len(b) > MaxIndex {
		return nil, errors.New("the list of files is not valid")
	}
	var files []File
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Split(sc.Text(), " ")
		if len(f) != 3 {
			return nil, errors.New("the list of files is not valid")
		}
		size, err := strconv.ParseInt(f[1], 10, 64)
		name := strings.ToLower(f[2]) // as the file system of the card compares them
		if err != nil || size < 0 || size > MaxPart || !hexSum.MatchString(f[0]) || !allowed.MatchString(f[2]) || seen[name] {
			return nil, fmt.Errorf("the list of files has a wrong entry %q", f[2])
		}
		seen[name] = true
		files = append(files, File{SHA256: f[0], Size: size, Name: f[2]})
	}
	if len(files) == 0 || sc.Err() != nil {
		return nil, errors.New("the list of files is not valid")
	}
	return files, nil
}

// WritePart writes files as a part, always with the same bytes for the same files.
func WritePart(w io.Writer, name string, files map[string][]byte, order []string) (index string, err error) {
	var list bytes.Buffer
	for _, n := range order {
		fmt.Fprintf(&list, "%x %d %s\n", sha256.Sum256(files[n]), len(files[n]), n)
	}
	if _, err := ParseIndex(name, list.Bytes()); err != nil {
		return "", err
	}
	t := tar.NewWriter(w)
	put := func(n string, b []byte) error {
		if err := t.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: 0o644, Size: int64(len(b)), Format: tar.FormatUSTAR}); err != nil {
			return err
		}
		_, err := t.Write(b)
		return err
	}
	if err := put(IndexName, list.Bytes()); err != nil {
		return "", err
	}
	for _, n := range order {
		if err := put(n, files[n]); err != nil {
			return "", err
		}
	}
	sum := sha256.Sum256(list.Bytes())
	return hex.EncodeToString(sum[:]), t.Close()
}

// ReadPart checks a part while it is read and hands every file to put in pieces. The
// caller must not use anything of it unless the error is nil.
func ReadPart(r io.Reader, p Part, index func([]byte) error, put func(name string, piece []byte) error) error {
	whole := sha256.New()
	in := &io.LimitedReader{R: r, N: p.Size + 1}
	all := io.TeeReader(in, whole)
	t := tar.NewReader(all)
	h, err := t.Next()
	if err != nil || h.Name != IndexName || h.Size > MaxIndex {
		return damaged(err)
	}
	list, err := io.ReadAll(io.LimitReader(t, MaxIndex+1))
	if err != nil {
		return damaged(err)
	}
	if sum := sha256.Sum256(list); hex.EncodeToString(sum[:]) != p.Index {
		return errors.New("the download is not the announced system: wrong list of files")
	}
	files, err := ParseIndex(p.Name, list)
	if err != nil {
		return err
	}
	if err := index(list); err != nil {
		return err
	}
	buf := make([]byte, 64<<10)
	for _, f := range files {
		h, err := t.Next()
		if err != nil {
			return damaged(err)
		}
		if h.Typeflag != tar.TypeReg || h.Name != f.Name || h.Size != f.Size {
			return fmt.Errorf("the download is not the announced system: unexpected file %q", path.Base(h.Name))
		}
		if err := CopyChecked(t, f, buf, put); err != nil {
			return err
		}
	}
	if _, err := t.Next(); err != io.EOF {
		return errors.New("the download is not the announced system: too many files")
	}
	if _, err := io.Copy(io.Discard, all); err != nil {
		return damaged(err)
	}
	if in.N != 1 || hex.EncodeToString(whole.Sum(nil)) != p.SHA256 {
		return errors.New("the download is not the announced system: wrong size or checksum")
	}
	return nil
}

// CopyChecked reads exactly the file f from r.
func CopyChecked(r io.Reader, f File, buf []byte, put func(name string, piece []byte) error) error {
	sum := sha256.New()
	r = io.LimitReader(r, f.Size+1)
	var size int64
	if f.Size == 0 {
		if err := put(f.Name, nil); err != nil {
			return err
		}
	}
	for {
		n, err := r.Read(buf)
		if n > 0 {
			size += int64(n)
			sum.Write(buf[:n])
			if size > f.Size {
				break
			}
			if err := put(f.Name, buf[:n]); err != nil {
				return err
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return damaged(err)
		}
	}
	if size != f.Size || hex.EncodeToString(sum.Sum(nil)) != f.SHA256 {
		return fmt.Errorf("the file %s is damaged", f.Name)
	}
	return nil
}

func damaged(err error) error {
	if err == nil || err == io.EOF || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("the download is incomplete or damaged")
	}
	return fmt.Errorf("the download is damaged: %w", err)
}
