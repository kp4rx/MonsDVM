// Package hostname changes the name of the hotspot in the network.
package hostname

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Max is the longest name. The rest of the 63 characters is for "-2" and the like.
const Max = 32

var (
	valid  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	digits = regexp.MustCompile(`^[0-9]+$`)

	// ErrInvalid says what a name may be.
	ErrInvalid = errors.New("the hotspot name may have up to 32 letters, digits and hyphens, with a letter or digit at both ends, and not only digits")

	etc = "/etc"
	set = setKernel
)

// Clean returns the name as it is used, or ErrInvalid.
func Clean(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if len(name) > Max || !valid.MatchString(name) || digits.MatchString(name) || name == "localhost" {
		return "", ErrInvalid
	}
	return name, nil
}

// Set gives the system a new name at once and after a restart, once /etc is saved to
// the SD card. It needs root rights.
func Set(name string) error {
	clean, err := Clean(name)
	if err != nil {
		return err
	}
	hostsFile, nameFile := filepath.Join(etc, "hosts"), filepath.Join(etc, "hostname")
	b, err := os.ReadFile(nameFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	old := strings.TrimSpace(string(b))
	hosts, err := os.ReadFile(hostsFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := replace(hostsFile, rename(string(hosts), old, clean)); err != nil {
		return err
	}
	if err := replace(nameFile, clean+"\n"); err != nil {
		return err
	}
	return set(clean)
}

// rename changes the name in the lines for this computer and keeps everything else.
func rename(hosts, old, name string) string {
	lines, found := strings.Split(strings.TrimRight(hosts, "\n"), "\n"), false
	for i, l := range lines {
		l, comment, hasComment := strings.Cut(l, "#")
		f := strings.Fields(l)
		if len(f) < 2 || !strings.HasPrefix(f[0], "127.") && f[0] != "::1" {
			continue
		}
		names := slices.DeleteFunc(f[1:], func(n string) bool { return n == name || n == old && old != "localhost" })
		had := len(names) < len(f)-1
		if had || f[0] == "127.0.0.1" && !found {
			names, found = append(names, name), true
		} else {
			continue
		}
		lines[i] = f[0] + "\t" + strings.Join(names, " ")
		if hasComment {
			lines[i] += " #" + comment
		}
	}
	if !found {
		lines = append(lines, "127.0.0.1\tlocalhost "+name)
	}
	return strings.TrimLeft(strings.Join(lines, "\n"), "\n") + "\n"
}

func replace(path, text string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".hostname-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(text)
	if err = errors.Join(err, f.Chmod(0o644), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
