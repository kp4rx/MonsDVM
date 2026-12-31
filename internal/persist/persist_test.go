package persist

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestAlpineDisklessUnlockCommitRelock(t *testing.T) {
	dir := t.TempDir()
	mountsFile := filepath.Join(dir, "mounts")
	content := `tmpfs / tmpfs rw,relatime 0 0
/dev/mmcblk0p1 /media/mmcblk0p1 vfat ro,relatime 0 0
`
	if err := os.WriteFile(mountsFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	origOS, origMounts, origExec, origLook := goos, procMountsLoc, execCmdFn, lookPathFn
	defer func() {
		goos, procMountsLoc, execCmdFn, lookPathFn = origOS, origMounts, origExec, origLook
	}()

	goos = "linux"
	procMountsLoc = mountsFile
	lookPathFn = func(file string) (string, error) { return "/sbin/lbu", nil }

	var calls [][]string
	execCmdFn = func(name string, args ...string) ([]byte, error) {
		if name == "sh" {
			args = nil
		}
		calls = append(calls, append([]string{name}, args...))
		return []byte("ok"), nil
	}

	st := Detect()
	if st.Mode != ModeAlpineDisklessRO || !st.ReadOnly || !st.HasLBU || st.MountPoint != "/media/mmcblk0p1" {
		t.Fatalf("unexpected status: %+v", st)
	}

	ran := false
	if err := WithWrite(func() error {
		ran = true
		return nil
	}); err != nil {
		t.Fatalf("WithWrite failed: %v", err)
	}
	if !ran {
		t.Fatal("callback did not run")
	}

	want := [][]string{
		{"mount", "-o", "remount,rw", "/media/mmcblk0p1"},
		{"sh"}, // reads the settings of lbu, here without an answer
		{"lbu", "commit", "-d"},
		{"sync"},
		{"mount", "-o", "remount,ro", "/media/mmcblk0p1"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestRootROUnlockAndRelock(t *testing.T) {
	dir := t.TempDir()
	mountsFile := filepath.Join(dir, "mounts")
	content := `/dev/mmcblk0p2 / ext4 ro,noatime 0 0
`
	if err := os.WriteFile(mountsFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	origOS, origMounts, origExec, origLook := goos, procMountsLoc, execCmdFn, lookPathFn
	defer func() {
		goos, procMountsLoc, execCmdFn, lookPathFn = origOS, origMounts, origExec, origLook
	}()

	goos = "linux"
	procMountsLoc = mountsFile
	lookPathFn = func(file string) (string, error) { return "", os.ErrNotExist }

	var calls [][]string
	execCmdFn = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return nil, nil
	}

	st := Detect()
	if st.Mode != ModeRootRO || !st.ReadOnly {
		t.Fatalf("unexpected status: %+v", st)
	}

	if err := WithWrite(func() error { return nil }); err != nil {
		t.Fatalf("WithWrite failed: %v", err)
	}

	want := [][]string{
		{"mount", "-o", "remount,rw", "/"},
		{"sync"},
		{"mount", "-o", "remount,ro", "/"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

// If an earlier relock failed, the card is already writable. The next save must
// still leave it read-only, even when the save itself fails.
func TestAlpineRelocksCardFoundWritable(t *testing.T) {
	mountsFile := filepath.Join(t.TempDir(), "mounts")
	content := "tmpfs / tmpfs rw 0 0\n/dev/mmcblk0p1 /media/mmcblk0p1 vfat rw,relatime 0 0\n"
	if err := os.WriteFile(mountsFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	origOS, origMounts, origExec, origLook := goos, procMountsLoc, execCmdFn, lookPathFn
	defer func() { goos, procMountsLoc, execCmdFn, lookPathFn = origOS, origMounts, origExec, origLook }()
	goos, procMountsLoc = "linux", mountsFile
	lookPathFn = func(string) (string, error) { return "/sbin/lbu", nil }

	for _, fnErr := range []error{nil, os.ErrInvalid} {
		var last []string
		execCmdFn = func(name string, args ...string) ([]byte, error) {
			last = append([]string{name}, args...)
			return nil, nil
		}
		if err := WithWrite(func() error { return fnErr }); err != fnErr {
			t.Fatalf("WithWrite = %v, want %v", err, fnErr)
		}
		if want := []string{"mount", "-o", "remount,ro", "/media/mmcblk0p1"}; !reflect.DeepEqual(last, want) {
			t.Errorf("last command = %v, want %v", last, want)
		}
	}
}

// The updater puts another program into place around each commit.
func TestGuardCommit(t *testing.T) {
	mountsFile := filepath.Join(t.TempDir(), "mounts")
	if err := os.WriteFile(mountsFile, []byte("tmpfs / tmpfs rw 0 0\n/dev/mmcblk0p1 /media/mmcblk0p1 vfat ro 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origOS, origMounts, origExec, origLook := goos, procMountsLoc, execCmdFn, lookPathFn
	defer func() {
		goos, procMountsLoc, execCmdFn, lookPathFn = origOS, origMounts, origExec, origLook
		GuardCommit = nil
	}()
	goos, procMountsLoc = "linux", mountsFile
	lookPathFn = func(string) (string, error) { return "/sbin/lbu", nil }
	var did []string
	execCmdFn = func(name string, _ ...string) ([]byte, error) { did = append(did, name); return nil, nil }
	_ = Exclusive(func() error {
		GuardCommit = func(commit func() error) error {
			did = append(did, "before")
			defer func() { did = append(did, "after") }()
			return commit()
		}
		return nil
	})
	if err := Commit(); err != nil || !reflect.DeepEqual(did, []string{"mount", "sh", "before", "lbu", "after", "sync", "mount"}) {
		t.Errorf("%v, %v", did, err)
	}
}
