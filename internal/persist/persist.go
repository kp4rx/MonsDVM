package persist

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Mode describes how the host filesystem handles read-only persistence.
type Mode string

const (
	ModeAlpineDisklessRO Mode = "alpine-ram-ro" // Root in tmpfs, /media/mmcblk0p1 mounted ro, saved with lbu
	ModeRootRO           Mode = "root-ro"       // Root filesystem mounted ro, temporarily remounted rw on save
	ModeReadWrite        Mode = "rw"            // Standard writable filesystem (or non-Linux dev host)
)

// Status reports the detected filesystem protection mode.
type Status struct {
	Mode       Mode   `json:"mode"`
	MountPoint string `json:"mount_point"`
	ReadOnly   bool   `json:"read_only"`
	HasLBU     bool   `json:"has_lbu"`
}

// GuardCommit, if set, runs while the files for the SD card are collected and must
// call pack. Change it only inside Exclusive. The updater uses it to keep a program
// that is still on trial off the card.
var GuardCommit func(pack func() error) error

// ConfigFile is the active configuration. If it is in /etc, a commit without it is
// taken for incomplete.
var ConfigFile string

// CommitElsewhere, if set, saves the files in RAM to the SD card in place of this
// process, which has no right to. Set it once, before anything is written.
var CommitElsewhere func() error

var (
	persistMu sync.Mutex
	// Hooks for unit testing.
	execCmdFn     = defaultExecCmd
	lookPathFn    = exec.LookPath
	procMountsLoc = "/proc/mounts"
	goos          = runtime.GOOS
)

func defaultExecCmd(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

// Detect inspects /proc/mounts and checks for Alpine's lbu utility.
func Detect() Status {
	if goos != "linux" {
		return Status{Mode: ModeReadWrite, MountPoint: "/", ReadOnly: false}
	}

	mounts := readMounts(procMountsLoc)
	_, lbuErr := lookPathFn("lbu")
	hasLBU := lbuErr == nil

	// Check Alpine diskless mode: root is tmpfs and /media/mmcblk0p1 (or /media/sd*) exists.
	if root, ok := mounts["/"]; ok && root.fsType == "tmpfs" {
		for _, mp := range []string{"/media/mmcblk0p1", "/media/usb", "/boot"} {
			if m, exists := mounts[mp]; exists {
				return Status{
					Mode:       ModeAlpineDisklessRO,
					MountPoint: mp,
					ReadOnly:   m.isRO,
					HasLBU:     hasLBU,
				}
			}
		}
		if hasLBU {
			return Status{
				Mode:       ModeAlpineDisklessRO,
				MountPoint: "/media/mmcblk0p1",
				ReadOnly:   true,
				HasLBU:     true,
			}
		}
	}

	// Traditional read-only rootfs (e.g., Pi-Star / Alpine sys with ro root).
	if root, ok := mounts["/"]; ok && root.isRO {
		return Status{
			Mode:       ModeRootRO,
			MountPoint: "/",
			ReadOnly:   true,
			HasLBU:     hasLBU,
		}
	}

	return Status{Mode: ModeReadWrite, MountPoint: "/", ReadOnly: false, HasLBU: hasLBU}
}

// Exclusive runs fn while nothing is being written or committed.
func Exclusive(fn func() error) error {
	persistMu.Lock()
	defer persistMu.Unlock()
	return fn()
}

// WithWrite executes fn while ensuring the backing filesystem is unlocked for
// writing, then commits (Alpine diskless, see commit) and unconditionally
// remounts read-only. Safe for concurrent callers.
func WithWrite(fn func() error) error {
	persistMu.Lock()
	defer persistMu.Unlock()

	if CommitElsewhere != nil {
		if err := fn(); err != nil {
			return err
		}
		return CommitElsewhere()
	}

	st := Detect()
	switch st.Mode {
	case ModeAlpineDisklessRO:
		lock, err := unlockCard(st)
		if err != nil {
			return err
		}
		defer lock()
		if err := fn(); err != nil {
			return err
		}
		if !st.HasLBU {
			return nil
		}
		return commit(st.MountPoint)

	case ModeRootRO:
		if out, err := execCmdFn("mount", "-o", "remount,rw", st.MountPoint); err != nil {
			return fmt.Errorf("unlock %s rw: %w (%s)", st.MountPoint, err, strings.TrimSpace(string(out)))
		}
		var fnErr error
		func() {
			defer func() {
				_, _ = execCmdFn("sync")
				_, _ = execCmdFn("mount", "-o", "remount,ro", st.MountPoint)
			}()
			fnErr = fn()
		}()
		return fnErr

	default:
		return fn()
	}
}

// unlockCard makes the SD card writable until lock is called.
func unlockCard(st Status) (lock func(), err error) {
	if st.ReadOnly {
		if out, err := execCmdFn("mount", "-o", "remount,rw", st.MountPoint); err != nil {
			return nil, fmt.Errorf("unlock %s rw: %w (%s)", st.MountPoint, err, strings.TrimSpace(string(out)))
		}
	}
	// Relock even if the card was already writable: an earlier relock may have failed.
	return func() {
		_, _ = execCmdFn("sync")
		_, _ = execCmdFn("mount", "-o", "remount,ro", st.MountPoint)
	}, nil
}

// OnCard runs fn while the SD card is writable, without saving the configuration.
func OnCard(fn func() error) error {
	persistMu.Lock()
	defer persistMu.Unlock()
	if st := Detect(); st.Mode == ModeAlpineDisklessRO {
		lock, err := unlockCard(st)
		if err != nil {
			return err
		}
		defer lock()
	}
	return fn()
}

// Commit explicitly persists pending RAM config changes to the SD card on
// Alpine diskless mode, unlocking the SD partition only for the duration of
// the commit and immediately relocking it read-only.
func Commit() error {
	return WithWrite(func() error { return nil })
}

// WriteFileAtomic writes data to path atomically inside a WithWrite guard.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	return WithWrite(func() error {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, data, perm); err != nil {
			return err
		}
		return os.Rename(tmp, path)
	})
}

type mountInfo struct {
	fsType string
	isRO   bool
}

func readMounts(path string) map[string]mountInfo {
	out := make(map[string]mountInfo)
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			continue
		}
		mp := fields[1]
		fsType := fields[2]
		opts := strings.Split(fields[3], ",")
		isRO := false
		for _, o := range opts {
			if o == "ro" {
				isRO = true
				break
			}
		}
		out[mp] = mountInfo{fsType: fsType, isRO: isRO}
	}
	return out
}
