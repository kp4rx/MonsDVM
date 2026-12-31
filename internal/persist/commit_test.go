package persist

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// fakeLBU packs like the one of Alpine. Its commit deletes the old archive first.
const fakeLBU = `#!/bin/sh
echo "$*" >>"$T/calls"
case "$1 $2" in
"package -h") [ "$FAIL" != old ] ;;
"package "*)
	case "$FAIL" in
	old|package) echo "no space" >&2; exit 1 ;;
	silent) exit 0 ;;
	empty) tar -czf "$2" -T /dev/null; exit ;;
	esac
	tar -czf "$2" -C "$T/root" etc || exit 1
	[ "$FAIL" = cut ] && { head -c 60 "$2" >"$2.x"; mv "$2.x" "$2"; }
	exit 0 ;;
"commit -d") rm "$T"/card/*.apkovl.tar.gz*; echo "by lbu" >"$T/card/monsdvm.apkovl.tar.gz" ;;
esac
`

type card struct {
	t   *testing.T
	dir string
}

func newCard(t *testing.T, conf string) card {
	c := card{t, t.TempDir()}
	for _, d := range []string{"bin", "card", "tmp", "root/etc"} {
		if err := os.MkdirAll(filepath.Join(c.dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c.write("bin/lbu", fakeLBU)
	c.write("root/etc/monsdvm.json", "new settings")
	c.write("card/monsdvm.apkovl.tar.gz", "old")
	c.write("lbu.conf", strings.ReplaceAll(conf, "$T", c.dir))
	c.write("mounts", "tmpfs / tmpfs rw 0 0\n/dev/mmcblk0p1 "+c.dir+"/card vfat ro 0 0\n")
	t.Setenv("T", c.dir)
	t.Setenv("FAIL", "")
	t.Setenv("TMPDIR", filepath.Join(c.dir, "tmp"))
	t.Setenv("PATH", filepath.Join(c.dir, "bin")+":"+os.Getenv("PATH"))
	origConf := lbuConf
	t.Cleanup(func() { lbuConf, GuardCommit, ConfigFile = origConf, nil, "" })
	lbuConf = filepath.Join(c.dir, "lbu.conf")
	return c
}

func (c card) write(name, text string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, name), []byte(text), 0o755); err != nil {
		c.t.Fatal(err)
	}
}

func (c card) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(c.dir, name))
	return string(b)
}

func (c card) files(dir string) string {
	entries, _ := os.ReadDir(filepath.Join(c.dir, dir))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return strings.Join(names, " ")
}

func (c card) commit() error { return commit(filepath.Join(c.dir, "card")) }

func TestCommitReplacesTheArchive(t *testing.T) {
	for _, conf := range []string{"", "LBU_MEDIA=mmcblk0p1\nLBU_BACKUPDIR=$T/card/\n"} {
		c := newCard(t, conf)
		c.write("card/older.apkovl.tar.gz", "")
		c.write("card/monsdvm.apkovl.tar.gz.aes-256-cbc", "")
		c.write("card/config.txt", "")
		inGuard := false
		GuardCommit = func(pack func() error) error {
			err := pack()
			inGuard = c.read("card/monsdvm.apkovl.tar.gz") == "old" // the card is written later
			return err
		}
		if err := c.commit(); err != nil {
			t.Fatal(err)
		}
		if err := checkArchive(filepath.Join(c.dir, "card/monsdvm.apkovl.tar.gz")); err != nil || !inGuard {
			t.Errorf("%v, guard only around packing: %v", err, inGuard)
		}
		if f := c.files("card"); f != "config.txt monsdvm.apkovl.tar.gz" || c.files("tmp") != "" {
			t.Errorf("card: %s, tmp: %s", f, c.files("tmp"))
		}
		if strings.Contains(c.read("calls"), "commit -d") {
			t.Error("used lbu commit")
		}
	}
}

func TestFailedCommitKeepsTheOldArchive(t *testing.T) {
	check := func(name string, c card) {
		t.Helper()
		if err := c.commit(); err == nil {
			t.Errorf("%s: no error", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
		if c.read("card/monsdvm.apkovl.tar.gz") != "old" && name != "rename" || c.files("tmp") != "" || strings.Contains(c.read("calls"), "commit -d") {
			t.Errorf("%s: card %q, tmp %q, %s", name, c.files("card"), c.files("tmp"), c.read("calls"))
		}
	}
	for _, fail := range []string{"package", "silent", "empty", "cut"} {
		c := newCard(t, "")
		t.Setenv("FAIL", fail)
		check(fail, c)
		if f := c.files("card"); f != "monsdvm.apkovl.tar.gz" {
			t.Errorf("%s: %s", fail, f)
		}
	}

	c := newCard(t, "")
	if err := os.Mkdir(filepath.Join(c.dir, "card", partName), 0o755); err != nil {
		t.Fatal(err)
	}
	c.write("card/"+partName+"/x", "")
	check("copy", c)

	// A folder in place of the archive cannot be replaced.
	c = newCard(t, "")
	old := filepath.Join(c.dir, "card/monsdvm.apkovl.tar.gz")
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(old, 0o755); err != nil {
		t.Fatal(err)
	}
	check("rename", c)
	if f := c.files("card"); f != "monsdvm.apkovl.tar.gz" {
		t.Errorf("rename: %s", f)
	}
}

func TestCommitLeavesItToLBU(t *testing.T) {
	for name, conf := range map[string]string{
		"encrypted": "ENCRYPTION=aes-256-cbc\n", "other medium": "LBU_MEDIA=usb\n", "without package": "",
	} {
		c := newCard(t, conf)
		if name == "without package" {
			t.Setenv("FAIL", "old")
		}
		if err := c.commit(); err != nil || c.read("card/monsdvm.apkovl.tar.gz") != "by lbu\n" {
			t.Errorf("%s: %v, %s", name, err, c.read("calls"))
		}
	}
}

func TestArchiveWithoutTheConfiguration(t *testing.T) {
	c := newCard(t, "")
	ConfigFile = "/etc/hosts" // exists everywhere, but is not in the archive
	if err := c.commit(); err == nil || !strings.Contains(err.Error(), "missing") || c.read("card/monsdvm.apkovl.tar.gz") != "old" {
		t.Error(err)
	}
}

// Hotspots saved by lbu or by older versions have an archive named after the host.
func TestArchiveNamedAfterTheHost(t *testing.T) {
	const host, fixed = "card/shack.apkovl.tar.gz", "card/monsdvm.apkovl.tar.gz"
	hostNamed := func() card {
		c := newCard(t, "")
		if err := os.Rename(filepath.Join(c.dir, fixed), filepath.Join(c.dir, host)); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := hostNamed()
	if err := c.commit(); err != nil || c.files("card") != "monsdvm.apkovl.tar.gz" || c.read(fixed) == "old" {
		t.Errorf("%v, card: %s", err, c.files("card"))
	}

	// Failing before the card is written leaves everything as it was.
	c = hostNamed()
	t.Setenv("FAIL", "cut")
	if err := c.commit(); err == nil || c.files("card") != "shack.apkovl.tar.gz" || c.read(host) != "old" {
		t.Errorf("%v, card: %s", err, c.files("card"))
	}

	// A power cut between the two steps: the old settings under the fixed name, alone.
	c = hostNamed()
	if err := adoptArchive(filepath.Join(c.dir, "card"), filepath.Join(c.dir, fixed)); err != nil {
		t.Fatal(err)
	}
	if c.files("card") != "monsdvm.apkovl.tar.gz" || c.read(fixed) != "old" {
		t.Errorf("card: %s", c.files("card"))
	}
}
