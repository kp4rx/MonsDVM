// Command alpinecheck compares the packages of the last system release with what Alpine
// offers today, and tells whether a new system release is worth it.
//
//	go run ./cmd/alpinecheck [-branch v3.25] dist/apks alpine-rpi-3.25.1-armhf.tar.gz
//
// It ends with 0 if everything is up to date, 3 if there is something new and 4 if that
// fixes a security fault. Only Alpine's servers are asked.
//
// SPDX-License-Identifier: GPL-2.0-only
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const mirror = "https://dl-cdn.alpinelinux.org/alpine/"

// pkg is a package of an index. Origin is the source that security notes name.
type pkg struct{ version, origin string }

func main() {
	log.SetFlags(0)
	branch := flag.String("branch", "v3.25", "branch of Alpine")
	flag.Parse()
	if flag.NArg() != 2 {
		log.Fatal("usage: alpinecheck [-branch v3.25] FOLDER-WITH-PACKAGES ALPINE-RELEASE.tar.gz")
	}
	code, err := check(*branch, flag.Arg(0), filepath.Base(flag.Arg(1)))
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
	os.Exit(code)
}

func check(branch, folder, archive string) (int, error) {
	files, err := filepath.Glob(filepath.Join(folder, "armhf", "*.apk"))
	if err != nil || len(files) == 0 {
		return 0, fmt.Errorf("no packages in %s", folder)
	}
	ours, err := os.ReadFile(filepath.Join(folder, "armhf", "APKINDEX.tar.gz"))
	if err != nil {
		return 0, err
	}
	old, err := readIndex(ours)
	if err != nil {
		return 0, err
	}
	b, err := get(mirror + branch + "/main/armhf/APKINDEX.tar.gz")
	if err != nil {
		return 0, err
	}
	now, err := readIndex(b)
	if err != nil {
		return 0, err
	}
	if b, err = get("https://secdb.alpinelinux.org/" + branch + "/main.json"); err != nil {
		return 0, err
	}
	fixes, err := readFixes(b)
	if err != nil {
		return 0, err
	}
	release, err := get(mirror + branch + "/releases/armhf/latest-releases.yaml")
	if err != nil {
		return 0, err
	}
	// The kernel comes with the Alpine release, but is listed in the index as well.
	var names []string
	for n, p := range old {
		if slices.ContainsFunc(files, func(f string) bool { return filepath.Base(f) == n+"-"+p.version+".apk" }) {
			names = append(names, n)
		}
	}
	if len(names) != len(files) {
		return 0, fmt.Errorf("%d packages are in the folder, but its index knows %d of them", len(files), len(names))
	}
	names = append(names, "linux-rpi", "linux-firmware-brcm", "linux-firmware-cypress")
	sort.Strings(names)

	code := 0
	for _, n := range names {
		was, is := old[n], now[n]
		if is.version == "" {
			fmt.Printf("%-28s is gone from Alpine\n", n)
			code = max(code, 3)
			continue
		}
		if was.version == is.version {
			continue
		}
		code = max(code, 3)
		cves := newFixes(fixes[is.origin], was.version, is.version)
		if len(cves) > 0 {
			code = 4
			fmt.Printf("%-28s %s -> %s  SECURITY: %s\n", n, was.version, is.version, strings.Join(cves, " "))
		} else {
			fmt.Printf("%-28s %s -> %s\n", n, was.version, is.version)
		}
	}
	if m := regexp.MustCompile(`file: (alpine-rpi-[0-9.]+-armhf\.tar\.gz)`).FindSubmatch(release); m == nil {
		return 0, errors.New("Alpine's list of releases was not understood")
	} else if string(m[1]) != archive {
		fmt.Printf("A newer Alpine release with its kernel: %s (now %s)\n", m[1], archive)
		code = max(code, 3)
	}
	switch code {
	case 0:
		fmt.Println("Everything is up to date.")
	case 3:
		fmt.Println("There is something new, without known security faults. The next monthly release is soon enough.")
	case 4:
		fmt.Println("Security faults were fixed. Read what they are about, and release a new system soon.")
	}
	return code, nil
}

func get(address string) ([]byte, error) {
	c := http.Client{Timeout: 2 * time.Minute}
	res, err := c.Get(address)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", address, res.Status)
	}
	return io.ReadAll(io.LimitReader(res.Body, 64<<20))
}

// readIndex reads APKINDEX.tar.gz: gzip streams after each other, one of them the signature.
func readIndex(b []byte) (map[string]pkg, error) {
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	for t := tar.NewReader(z); ; {
		h, err := t.Next()
		if err != nil {
			return nil, fmt.Errorf("no index of packages: %w", err)
		}
		if h.Name != "APKINDEX" {
			continue
		}
		all := map[string]pkg{}
		var name string
		var p pkg
		sc := bufio.NewScanner(t)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			key, value, _ := strings.Cut(sc.Text(), ":")
			switch key {
			case "P":
				name = value
			case "V":
				p.version = value
			case "o":
				p.origin = value
			case "":
				if name != "" {
					all[name] = p
				}
				name, p = "", pkg{}
			}
		}
		if name != "" {
			all[name] = p
		}
		return all, sc.Err()
	}
}

// readFixes returns, for each source, which faults each of its versions fixed.
func readFixes(b []byte) (map[string]map[string][]string, error) {
	var db struct {
		Packages []struct {
			Pkg struct {
				Name     string              `json:"name"`
				Secfixes map[string][]string `json:"secfixes"`
			} `json:"pkg"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(b, &db); err != nil {
		return nil, fmt.Errorf("Alpine's security list was not understood: %w", err)
	}
	all := map[string]map[string][]string{}
	for _, p := range db.Packages {
		all[p.Pkg.Name] = p.Pkg.Secfixes
	}
	return all, nil
}

// newFixes returns what was fixed after version was, up to version is.
func newFixes(fixes map[string][]string, was, is string) (cves []string) {
	for v, list := range fixes {
		if v != "0" && compare(v, was) > 0 && compare(v, is) <= 0 {
			for _, c := range list {
				cves = append(cves, strings.Fields(c)[0])
			}
		}
	}
	sort.Strings(cves)
	return slices.Compact(cves)
}

var pieces = regexp.MustCompile(`[0-9]+|[a-z]+`)

// compare orders versions of Alpine packages well enough for a hint: numbers by value,
// and _alpha, _beta, _pre and _rc before the version without them.
func compare(a, b string) int {
	x, y := pieces.FindAllString(a, -1), pieces.FindAllString(b, -1)
	for i := 0; i < len(x) || i < len(y); i++ {
		if c := rank(x, i) - rank(y, i); c != 0 {
			return c
		}
		if i < len(x) && i < len(y) && x[i] != y[i] {
			p, q := strings.TrimLeft(x[i], "0"), strings.TrimLeft(y[i], "0")
			if x[i][0] <= '9' && len(p) != len(q) {
				return len(p) - len(q)
			}
			if c := strings.Compare(p, q); c != 0 {
				return c
			}
		}
	}
	return 0
}

func rank(v []string, i int) int {
	switch {
	case i >= len(v) || v[i] == "r":
		return 1
	case slices.Contains([]string{"alpha", "beta", "pre", "rc"}, v[i]):
		return 0
	case v[i][0] > '9':
		return 2
	}
	return 3
}
