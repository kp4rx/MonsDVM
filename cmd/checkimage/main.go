// Command checkimage makes sure that an SD card image for everybody says nothing about the
// person who builds it. alpine/build-sd-image.sh uses it.
//
//	checkimage config FILE   writes the configuration of such an image
//	checkimage check DIR     checks the folder that becomes the SD card
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"monsdvm/internal/config"
)

const overlayName = "monsdvm.apkovl.tar.gz"

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: checkimage config FILE | check DIR")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "config":
		if err := config.SaveJSON(os.Args[2], config.ForImage()); err != nil {
			fmt.Fprintln(os.Stderr, "checkimage:", err)
			os.Exit(1)
		}
	case "check":
		found := checkCard(os.Args[2])
		for _, f := range found {
			fmt.Fprintln(os.Stderr, "checkimage:", f)
		}
		if len(found) > 0 {
			fmt.Fprintln(os.Stderr, "This image must not be shared.")
			os.Exit(1)
		}
		fmt.Println("Nothing personal found in", os.Args[2])
	default:
		os.Exit(2)
	}
}

// overlayFiles are all files that the overlay may have. Anything else is an error, so that
// a file that someone adds to the build is noticed.
var overlayFiles = map[string]func([]byte) error{
	"etc/apk/protected_paths.d/lbu.list":     nil,
	"etc/apk/repositories":                   nil,
	"etc/apk/world":                          nil,
	"etc/conf.d/syslog":                      nil,
	"etc/conf.d/wpa_supplicant":              nil,
	"etc/dhcpcd.conf":                        nil,
	"etc/fstab":                              nil,
	"etc/hostname":                           same("monsdvm\n"),
	"etc/hosts":                              same("127.0.0.1\tlocalhost.localdomain localhost monsdvm\n::1\t\tlocalhost localhost.localdomain\n"),
	"etc/init.d/monsdvm":                     nil,
	"etc/lbu/include":                        nil,
	"etc/lbu/lbu.conf":                       nil,
	"etc/local.d/10-monsdvm-tools.start":     nil,
	"etc/local.d/20-monsdvm-ssh.start":       nil,
	"etc/modules":                            hasLine("vc4"),
	"etc/monsdvm/monsdvm.json":               checkConfig,
	"etc/network/interfaces":                 nil,
	"etc/shadow":                             checkShadow,
	"etc/ssh/sshd_config.d/monsdvm.conf":     hasLine("PasswordAuthentication no"),
	"etc/wpa_supplicant/wpa_supplicant.conf": checkWPA,
	"usr/local/bin/monsdvm":                  checkProgram,
}

var overlayServices = []string{
	"bootmisc", "chronyd", "devfs", "dhcpcd", "dmesg", "hostname", "hwdrivers", "killprocs", "local", "localmount", "mdev",
	"modloop", "modules", "monsdvm", "mount-ro", "networking", "savecache", "seedrng", "swclock", "sysctl", "syslog", "wpa_supplicant",
}

func same(want string) func([]byte) error {
	return func(b []byte) error {
		if string(b) != want {
			return errors.New("is not the standard one")
		}
		return nil
	}
}

func hasLine(line string) func([]byte) error {
	return func(b []byte) error {
		if !slices.Contains(strings.Split(string(b), "\n"), line) {
			return fmt.Errorf("%q is missing", line)
		}
		return nil
	}
}

func checkConfig(b []byte) error {
	dir, err := os.MkdirTemp("", "checkimage")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "monsdvm.json")
	if err := config.SaveJSON(file, config.ForImage()); err != nil {
		return err
	}
	if want, err := os.ReadFile(file); err != nil || !bytes.Equal(b, want) {
		return errors.New("is not the clean configuration")
	}
	return nil
}

func checkShadow(b []byte) error {
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if f := strings.Split(line, ":"); len(f) < 2 || f[1] != "*" && f[1] != "!" {
			return fmt.Errorf("%s has a password", f[0])
		}
	}
	return nil
}

func checkWPA(b []byte) error {
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		switch key, _, _ := strings.Cut(line, "="); key {
		case "ctrl_interface", "ap_scan", "update_config", "country":
		default:
			return errors.New("has a Wi-Fi network or an unknown setting")
		}
	}
	return nil
}

func checkProgram(b []byte) error {
	f, err := elf.NewFile(bytes.NewReader(b))
	if err != nil || f.Machine != elf.EM_ARM {
		return errors.New("is not a program for the Raspberry Pi Zero")
	}
	return nil
}

// checkCard returns everything in dir that does not belong into an image for everybody.
func checkCard(dir string) (found []string) {
	add := func(name, format string, args ...any) {
		found = append(found, name+": "+fmt.Sprintf(format, args...))
	}
	overlay := false
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		name := strings.ToLower(d.Name())
		switch {
		case rel == overlayName:
			overlay = true
		case strings.HasPrefix(name, "._"), name == ".ds_store", name == ".trashes", name == ".fseventsd", strings.HasPrefix(name, ".spotlight"):
			add(rel, "comes from a Mac")
		case d.IsDir():
		case strings.HasPrefix(rel, "monsdvm/") && rel != "monsdvm/DMRIds.dat" && rel != "monsdvm/stm32flash.apk",
			strings.HasPrefix(name, "wifi.txt"), strings.HasPrefix(name, "ssh-key.txt"), strings.HasPrefix(name, "id_"),
			strings.HasPrefix(name, "ssh_host_"), strings.Contains(name, ".apkovl."), strings.Contains(name, "wpa_supplicant") && strings.Contains(name, ".conf"),
			slices.Contains([]string{".json", ".key", ".pem", ".img", ".bak"}, path.Ext(name)), name == "authorized_keys", name == "machine-id", name == "rssi.dat":
			add(rel, "does not belong into an image for everybody")
		}
		return nil
	})
	if err != nil {
		add(dir, "%v", err)
	}
	if !overlay {
		return append(found, overlayName+": is missing")
	}
	f, err := os.Open(filepath.Join(dir, overlayName))
	if err != nil {
		add(overlayName, "%v", err)
		return found
	}
	defer f.Close()
	return append(found, checkOverlay(f)...)
}

func checkOverlay(r io.Reader) (found []string) {
	add := func(name, format string, args ...any) {
		found = append(found, overlayName+": "+name+": "+fmt.Sprintf(format, args...))
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		add("gzip", "%v", err)
		return found
	}
	seen := map[string]bool{}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			add("tar", "%v", err)
			return found
		}
		name := path.Clean(h.Name)
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "root" && h.Uname != "" || h.Gname != "root" && h.Gname != "" {
			add(name, "belongs to the user %q (%d), group %q", h.Uname, h.Uid, h.Gname)
		}
		for k := range h.PAXRecords {
			if strings.Contains(strings.ToLower(k), "xattr") {
				add(name, "has extended attributes")
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
		case tar.TypeSymlink:
			service := path.Base(name)
			if !strings.HasPrefix(name, "etc/runlevels/") || h.Linkname != "/etc/init.d/"+service || !slices.Contains(overlayServices, service) {
				add(name, "is an unexpected link or service")
			}
		case tar.TypeReg:
			check, ok := overlayFiles[name]
			if !ok {
				add(name, "is not on the list of files")
				continue
			}
			seen[name] = true
			b, err := io.ReadAll(tr)
			if err == nil && check != nil {
				err = check(b)
			}
			if err != nil {
				add(name, "%v", err)
			}
		default:
			add(name, "has the unexpected type %q", h.Typeflag)
		}
	}
	for name := range overlayFiles {
		if !seen[name] {
			add(name, "is missing")
		}
	}
	slices.Sort(found)
	return found
}
