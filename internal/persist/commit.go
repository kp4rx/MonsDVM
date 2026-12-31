package persist

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	overlayExt = ".apkovl.tar.gz"
	// The archive always has this name. lbu names it after the host, but Alpine loads
	// any name, and so changing the host name never touches the file.
	overlayName = "monsdvm" + overlayExt
	// Alpine loads *.apkovl.tar.gz* when it starts, so this name must not match.
	partName = "monsdvm-commit.tmp"
)

var lbuConf = "/etc/lbu/lbu.conf"

// commit saves the files in RAM to the SD card, as "lbu commit -d" does. That one
// deletes the old archive before it packs the new one for 10 to 30 seconds, and a
// power cut meanwhile loses the whole configuration. Here the old archive stays
// until the new one is complete on the card.
func commit(mountPoint string) error {
	guard := GuardCommit
	if guard == nil {
		guard = func(pack func() error) error { return pack() }
	}
	dir, ok := overlayDir(mountPoint)
	if !ok {
		return guard(lbuCommit)
	}
	ram, err := os.MkdirTemp("", "monsdvm-commit")
	if err != nil {
		return err
	}
	defer os.RemoveAll(ram)
	packed, name := filepath.Join(ram, overlayName), filepath.Join(dir, overlayName)

	done := false
	err = guard(func() error {
		err := run("lbu", "package", packed)
		if err != nil && run("lbu", "package", "-h") != nil { // it cannot do that
			done = true
			return lbuCommit()
		}
		return err
	})
	if err != nil || done {
		return err
	}
	if err := checkArchive(packed); err != nil {
		return fmt.Errorf("lbu package made a damaged archive: %w", err)
	}
	part := filepath.Join(dir, partName)
	defer os.Remove(part)
	if err := copySynced(part, packed); err != nil {
		return err
	}
	if err := adoptArchive(dir, name); err != nil {
		return err
	}
	if err := os.Rename(part, name); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	// Alpine does not start with several archives.
	saved, err := os.Stat(name)
	if err != nil {
		return err
	}
	others, _ := filepath.Glob(filepath.Join(dir, "*"+overlayExt+"*"))
	for _, o := range others {
		// FAT ignores upper and lower case, so another name can be the same file.
		if st, serr := os.Stat(o); serr == nil && !os.SameFile(st, saved) {
			err = errors.Join(err, os.Remove(o))
		}
	}
	return err
}

// adoptArchive gives an archive that lbu named after the host the fixed name. Doing this
// before the new one takes its place means that the card has exactly one archive at any
// moment: with two, Alpine would start without any settings after a power cut.
func adoptArchive(dir, name string) error {
	if _, err := os.Lstat(name); err == nil {
		return nil
	}
	old, _ := filepath.Glob(filepath.Join(dir, "*"+overlayExt))
	if len(old) != 1 {
		return nil
	}
	if err := os.Rename(old[0], name); err != nil {
		return err
	}
	return syncDir(dir)
}

func lbuCommit() error { return run("lbu", "commit", "-d") }

func run(name string, args ...string) error {
	if out, err := execCmdFn(name, args...); err != nil {
		return fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// overlayDir returns the folder for the archive. ok is false if only lbu itself
// can save it: encrypted, or to a medium that is not unlocked here.
func overlayDir(mountPoint string) (dir string, ok bool) {
	// lbu reads its settings in the same way.
	out, err := execCmdFn("sh", "-c", `[ ! -f "$1" ] || . "$1" >/dev/null 2>&1; printf '\n%s\n%s\n%s' "$LBU_BACKUPDIR" "$LBU_MEDIA" "$ENCRYPTION"`, "sh", lbuConf)
	v := strings.Split(string(out), "\n")
	if err != nil || len(v) < 4 {
		return "", false
	}
	v = v[len(v)-3:]
	switch {
	case v[2] != "":
		return "", false
	case v[0] != "":
		dir = filepath.Clean(v[0])
	case v[1] != "":
		dir = filepath.Join("/media", v[1])
	default:
		dir = mountPoint
	}
	return dir, dir == mountPoint || strings.HasPrefix(dir, mountPoint+"/")
}

// checkArchive reads the archive to its end and looks for the configuration.
func checkArchive(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	want := ""
	if _, err := os.Stat(ConfigFile); err == nil && strings.HasPrefix(ConfigFile, "/etc/") {
		want = ConfigFile
	}
	files, found := 0, want == ""
	for t := tar.NewReader(z); ; {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			files++
		}
		found = found || filepath.Join("/", h.Name) == want
	}
	if _, err := io.Copy(io.Discard, z); err != nil { // up to the checksum
		return err
	}
	if files == 0 {
		return errors.New("it is empty")
	}
	if !found {
		return fmt.Errorf("%s is missing", want)
	}
	return nil
}

func copySynced(to, from string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	want, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	err = errors.Join(err, out.Sync(), out.Close())
	if err != nil {
		return err
	}
	if st, err := os.Stat(to); err != nil || st.Size() != want.Size() {
		return fmt.Errorf("%s was not written completely", to)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
