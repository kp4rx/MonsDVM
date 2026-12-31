package persist

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDataFiles(t *testing.T) {
	card := filepath.Join(t.TempDir(), "card")
	mounts := filepath.Join(t.TempDir(), "mounts")
	os.WriteFile(mounts, []byte("tmpfs / tmpfs rw 0 0\n/dev/x /media/mmcblk0p1 vfat ro 0 0\n"), 0o600)
	origOS, origMounts, origExec, origLook := goos, procMountsLoc, execCmdFn, lookPathFn
	defer func() {
		goos, procMountsLoc, execCmdFn, lookPathFn, SaveElsewhere = origOS, origMounts, origExec, origLook, nil
	}()
	goos, procMountsLoc = "linux", mounts
	lookPathFn = func(string) (string, error) { return "/sbin/lbu", nil }
	var calls []string
	execCmdFn = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	src, _ := os.Create(filepath.Join(t.TempDir(), "new"))
	defer src.Close()
	src.WriteString("a list") // its offset is now at the end
	file := card + "/monsdvm/DMRIds.dat"

	if err := onCard(Status{Mode: ModeAlpineDisklessRO, MountPoint: card, ReadOnly: true, HasLBU: true}, file, src); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); string(b) != "a list" {
		t.Errorf("content: %q", b)
	}
	if got := strings.Join(calls, "; "); got != "mount -o remount,rw "+card+"; sync ; mount -o remount,ro "+card {
		t.Errorf("commands: %s", got)
	}
	if left, _ := filepath.Glob(card + "/monsdvm/*.tmp"); len(left) != 0 {
		t.Error("the temporary file is still there")
	}

	calls = nil
	for _, p := range []string{"", "/etc/passwd", "/media/mmcblk0p1/config.txt", "/media/mmcblk0p1/x.apkovl.tar.gz", "/media/mmcblk0p1/monsdvm/other",
		"/media/mmcblk0p1/monsdvm/../DMRIds.dat", "/media/mmcblk0p1/monsdvm/x/../DMRIds.dat", "/media/mmcblk0p1/monsdvm/DMRIds.dat/", "/etc/monsdvm/DMRIds.dat"} {
		if err := SaveDataFile(p, src); err == nil {
			t.Errorf("%q was accepted", p)
		}
	}
	if len(calls) != 0 {
		t.Errorf("the card was unlocked: %v", calls)
	}
	r, w, _ := os.Pipe() // nobody ever writes to it
	defer r.Close()
	defer w.Close()
	if err := replace(file, r); err == nil {
		t.Error("a pipe was accepted")
	}

	asked := ""
	SaveElsewhere = func(path string, _ *os.File) error { asked = path; return nil }
	if err := SaveFile("/media/mmcblk0p1/monsdvm/DMRIds.dat", src); err != nil || asked == "" || len(calls) != 0 {
		t.Errorf("SaveFile: %v, asked %q, commands %v", err, asked, calls)
	}
}
