package rootpart

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"monsdvm/internal/persist"
	"monsdvm/internal/update"
)

const (
	// StateDir has what the root part keeps about updates. The worker owns the folder of
	// the configuration, so root must not write there: a link could lead anywhere.
	StateDir = "/etc/monsdvm-update"
	dataDir  = "/var/lib/monsdvm"

	capNetBindService = 10
	stopLimit         = 20 * time.Second
)

// Possible reports whether this process should be the root part. The folder of the
// configuration is given to the worker, so it must belong to MonsDVM alone.
func Possible(configPath string) bool {
	path, err := filepath.Abs(configPath)
	return err == nil && os.Geteuid() == 0 && filepath.Base(filepath.Dir(path)) == "monsdvm" &&
		persist.Detect().Mode != persist.ModeRootRO
}

// Migrate takes over what an older version kept next to the configuration.
func Migrate(configPath string) {
	if err := os.MkdirAll(StateDir, 0o755); err != nil {
		log.Printf("Root part: %v", err)
		return
	}
	old := filepath.Join(filepath.Dir(configPath), "update.json")
	if _, err := os.Lstat(filepath.Join(StateDir, "update.json")); errors.Is(err, os.ErrNotExist) {
		if fi, err := os.Lstat(old); err == nil && fi.Mode().IsRegular() && fi.Size() < 64<<10 {
			if b, err := os.ReadFile(old); err == nil {
				_ = os.WriteFile(filepath.Join(StateDir, "update.json"), b, 0o644)
			}
		}
	}
	_ = os.Remove(old)
	_ = os.Remove(filepath.Join(filepath.Dir(configPath), "update-offer.json"))
}

// Run starts the worker and serves it. It does not return.
func Run(updates *update.System, sys update.SystemRoot, configPath string, limitLog func()) {
	// Linux ends the worker when the thread that started it ends, so stay on this one.
	runtime.LockOSThread()
	debug.SetGCPercent(25) // this part has little to do; keep it small
	stop := make(chan os.Signal, 4)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	// Alpine sets these too. Without them, handOver could be tricked with links.
	for _, f := range []string{"protected_hardlinks", "protected_symlinks"} {
		_ = os.WriteFile("/proc/sys/fs/"+f, []byte("1\n"), 0o644)
	}
	configDir := filepath.Dir(configPath)
	give := func() {
		for _, dir := range []string{configDir, dataDir} {
			if err := handOver(dir, UID, GID); err != nil {
				log.Printf("Root part: %v", err)
			}
		}
	}
	give()

	conn, workerEnd, err := pair()
	if err != nil {
		log.Fatalf("Root part: %v", err)
	}
	program, err := os.Executable()
	if err != nil {
		log.Fatalf("Root part: %v", err)
	}
	cmd := &exec.Cmd{
		Path: program, Args: os.Args, Dir: "/", Env: append(os.Environ(), workerEnv+"=1"),
		Stdout: os.Stdout, Stderr: os.Stderr, ExtraFiles: []*os.File{workerEnd},
		SysProcAttr: &syscall.SysProcAttr{
			Credential:  &syscall.Credential{Uid: UID, Gid: GID},
			AmbientCaps: []uintptr{capNetBindService},
			Pdeathsig:   syscall.SIGKILL,
		},
	}
	if err := cmd.Start(); err != nil {
		log.Fatalf("Root part: could not start the worker: %v", err)
	}
	workerEnd.Close()
	ended := make(chan struct{})
	restart := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	updates.Shutdown = func() {
		close(restart)
		_ = cmd.Process.Kill() // it has stopped the radio before it asked for this
		<-ended
	}
	go newServer(conn, updates, sys).serve()
	go limitLog()
	go func() { time.Sleep(5 * time.Second); debug.FreeOSMemory() }()

	var timeout <-chan time.Time
	stopping := false
	for {
		select {
		case <-restart:
			select {} // update.System starts the other program in this process
		case <-ended:
			select {
			case <-restart:
				continue
			default:
			}
			_ = persist.Exclusive(func() error { return nil }) // let it finish saving
			if stopping {
				os.Exit(0)
			}
			log.Printf("Root part: the worker ended: %v", cmd.ProcessState)
			os.Exit(1) // the supervisor starts both again
		case <-timeout:
			log.Printf("Root part: the worker did not stop in time")
			_ = cmd.Process.Kill()
		case s := <-stop:
			if s == syscall.SIGHUP {
				give() // root may have edited the configuration
			} else if !stopping {
				stopping, timeout = true, time.After(stopLimit)
			}
			_ = cmd.Process.Signal(s)
		}
	}
}

// handOver makes the worker the owner of everything in dir. It can run while the
// worker does, so it must not follow links out of dir.
func handOver(dir string, uid, gid int) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // it vanished, or it is a link
		}
		fi, err := root.Lstat(name)
		if err != nil {
			return nil
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) == uid && int(st.Gid) == gid {
			return nil
		}
		if fi.Mode().IsRegular() && st.Nlink > 1 {
			log.Printf("Root part: %s/%s has several names and keeps its owner", dir, name)
			return nil
		}
		if err := root.Lchown(name, uid, gid); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
}
