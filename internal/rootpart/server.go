//go:build linux

package rootpart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"monsdvm/internal/devfile"
	"monsdvm/internal/flasher"
	"monsdvm/internal/hostname"
	"monsdvm/internal/persist"
	"monsdvm/internal/update"
	"monsdvm/internal/wifi"
)

const flashLimit = 11 * time.Minute // the worker gives up after 10

// server answers the worker.
type server struct {
	conn    *net.UnixConn
	updates update.Root
	system  update.SystemRoot
	wifi    func(iface string) wifi.Control
	commit  func() error
	data    func(path string, src *os.File) error
	power   func(action string) error
	rename  func(hostname string) error
	flash   func(context.Context, []byte, flasher.Options) (*flasher.Result, error)

	mu       sync.Mutex
	radio    map[string]wifi.Control
	flashing sync.Mutex
}

func newServer(conn *net.UnixConn, updates update.Root, system update.SystemRoot) *server {
	return &server{
		conn: conn, updates: updates, system: system, commit: persist.Commit, data: persist.SaveDataFile, power: power, flash: flasher.Flash,
		rename: hostname.Set, // checks the name
		wifi:   func(iface string) wifi.Control { return wifi.NewManager(wifi.Options{Interface: iface}) },
		radio:  map[string]wifi.Control{},
	}
}

func power(action string) error {
	bin := map[string]string{"reboot": "/sbin/reboot", "shutdown": "/sbin/poweroff"}[action]
	if bin == "" {
		return fmt.Errorf("invalid power action: %q", action)
	}
	// Not while something is being written to the SD card.
	return persist.Exclusive(func() error { return exec.Command(bin).Run() })
}

// serve returns when the worker is gone.
func (s *server) serve() {
	jobs := make(chan struct{}, maxJobs)
	buf := make([]byte, maxMessage+1)
	for {
		b, files, err := receive(s.conn, buf)
		if err != nil {
			return
		}
		var r request
		if json.Unmarshal(b, &r) != nil {
			closeAll(files)
			continue
		}
		jobs <- struct{}{}
		go func() {
			defer func() { closeAll(files); <-jobs }()
			res, fd, err := s.do(r, files)
			if r.Op == opCommit || r.Op == opUpdate && len(files) > 0 {
				debug.FreeOSMemory() // these need much for a moment
			}
			if fd >= 0 {
				defer syscall.Close(fd)
			}
			if err := s.answer(r.ID, res, fd, err); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, syscall.EPIPE) {
				log.Printf("Root part: could not answer %q: %v", r.Op, err)
			}
		}()
	}
}

func (s *server) answer(id uint64, res any, fd int, err error) error {
	a := reply{ID: id}
	if err != nil {
		a.Error = err.Error()
		for i, k := range kinds {
			if errors.Is(err, k) {
				a.Kind = i + 1
			}
		}
		var no syscall.Errno
		if errors.As(err, &no) {
			a.Errno = uint32(no)
		}
	} else if res != nil {
		if a.Result, err = json.Marshal(res); err != nil {
			a.Error = err.Error()
		}
	}
	b, err := json.Marshal(a)
	if err != nil || len(b) > maxMessage {
		b, _ = json.Marshal(reply{ID: id, Error: "the answer is too long"})
	}
	return send(s.conn, b, fd)
}

func (s *server) do(r request, files []*os.File) (res any, fd int, err error) {
	defer func() {
		if p := recover(); p != nil { // a bad request must not end the hotspot
			res, err = nil, fmt.Errorf("root part: %v", p)
		}
	}()
	args := func(v any) error {
		if err := json.Unmarshal(r.Args, v); err != nil {
			return fmt.Errorf("bad request %q", r.Op)
		}
		return nil
	}
	fd = -1
	switch r.Op {
	case opDevice:
		var a deviceArgs
		if err = args(&a); err != nil {
			return
		}
		path, err := checkDevice(a.Path, devicePattern)
		if err != nil {
			return nil, -1, err
		}
		fd, err = devfile.OpenHere(path, a.NonBlock)
		return nil, fd, err
	case opCommit:
		return nil, -1, s.commit()
	case opData:
		var path string
		if err = args(&path); err == nil && len(files) != 1 {
			err = errors.New("bad request")
		}
		if err == nil {
			err = s.data(path, files[0])
		}
		return nil, -1, err
	case opPower:
		var action string
		if err = args(&action); err == nil {
			err = s.power(action)
		}
		return nil, -1, err
	case opHostname:
		var name string
		if err = args(&name); err == nil {
			err = s.rename(name)
		}
		return nil, -1, err
	case opFlash:
		var a flashArgs
		if err = args(&a); err == nil {
			res, err = s.doFlash(a, files)
		}
		return res, -1, err
	case opWiFi:
		var a wifiArgs
		if err = args(&a); err == nil {
			res, err = s.doWiFi(a)
		}
		return res, -1, err
	case opUpdate:
		var a updateArgs
		if err = args(&a); err == nil {
			res, err = s.doUpdate(a, files)
		}
		return res, -1, err
	case opSystem:
		var a systemArgs
		if err = args(&a); err == nil {
			res, err = s.doSystem(a, files)
		}
		return res, -1, err
	case opRestart:
		s.updates.Restart()
		return nil, -1, errors.New("the program could not be restarted")
	}
	return nil, -1, fmt.Errorf("unknown request %q", r.Op)
}

// doFlash reads the firmware from the first file and writes the progress to the second.
func (s *server) doFlash(a flashArgs, files []*os.File) (any, error) {
	if len(files) != 2 {
		return nil, errors.New("bad request")
	}
	if !s.flashing.TryLock() {
		return nil, errors.New("firmware flash already in progress")
	}
	defer s.flashing.Unlock()
	o, err := a.options()
	if err != nil {
		return nil, err
	}
	image, err := io.ReadAll(io.LimitReader(files[0], maxImage+1))
	if err != nil {
		return nil, err
	}
	if len(image) > maxImage {
		return nil, errors.New("the firmware file is too large")
	}
	out := json.NewEncoder(files[1])
	o.OnProgress = func(p flasher.Progress) { _ = out.Encode(p) }
	ctx, cancel := context.WithTimeout(context.Background(), flashLimit)
	defer cancel()
	res, err := s.flash(ctx, image, o)
	if err != nil {
		return nil, err
	}
	res.Output = res.Output[max(0, len(res.Output)-200):]
	return res, nil
}

func (s *server) control(iface string) (wifi.Control, error) {
	if !wlanPattern.MatchString(iface) {
		return nil, fmt.Errorf("wifi.interface: %q is not a Wi-Fi interface", iface)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.radio[iface]
	if c == nil {
		if len(s.radio) >= 4 {
			clear(s.radio)
		}
		c = s.wifi(iface)
		s.radio[iface] = c
	}
	return c, nil
}

func (s *server) doWiFi(a wifiArgs) (any, error) {
	c, err := s.control(a.Interface)
	if err != nil {
		return nil, err
	}
	limit := 2 * time.Minute
	if a.Timeout > 0 && a.Timeout < limit {
		limit = a.Timeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	switch a.Do {
	case "status":
		st, err := c.Status(ctx)
		return statusReply{Status: st, Error: text(err)}, nil // it has useful content even with an error
	case "scan":
		return result(c.Scan(ctx))
	case "saved":
		return result(c.ListSaved())
	case "add":
		if a.Network == nil {
			return nil, errors.New("bad request")
		}
		return nil, c.AddOrUpdateNetwork(ctx, *a.Network)
	case "delete":
		return nil, c.DeleteNetwork(ctx, a.Text)
	case "connect":
		return nil, c.Connect(ctx, a.Text)
	case "country":
		return nil, c.SetCountry(ctx, a.Text)
	case "ap-up":
		if a.AP == nil {
			return nil, errors.New("bad request")
		}
		return nil, c.APUp(ctx, *a.AP)
	case "ap-down":
		return nil, c.APDown(ctx)
	}
	return nil, fmt.Errorf("unknown Wi-Fi request %q", a.Do)
}

func result[T any](v T, err error) (any, error) { return v, err }

func text(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (s *server) doUpdate(a updateArgs, files []*os.File) (any, error) {
	u := s.updates
	switch a.Do {
	case "usable":
		return nil, u.Usable()
	case "trial":
		var r updateReply
		r.Trial, r.Modem = u.OnTrial()
		return r, nil
	case "last":
		return updateReply{Last: u.Last()}, nil
	case "offer":
		return updateReply{Offer: u.Offer()}, nil
	case "save-offer":
		return nil, u.SaveOffer(a.Release)
	case "unpack":
		if a.Release == nil || len(files) != 1 {
			return nil, errors.New("bad request")
		}
		return nil, u.Unpack(*a.Release, files[0])
	case "discard":
		u.Discard()
		return nil, nil
	case "replace":
		return nil, u.Replace(a.Modem)
	case "confirm":
		return nil, u.Confirm()
	case "rollback":
		return nil, u.Rollback(a.Reason[:min(len(a.Reason), 500)])
	case "settle":
		return nil, u.Settle()
	}
	return nil, fmt.Errorf("unknown update request %q", a.Do)
}

func (s *server) doSystem(a systemArgs, files []*os.File) (any, error) {
	c := s.system
	switch a.Do {
	case "info":
		return c.Info(), nil
	case "begin":
		if a.Release == nil {
			return nil, errors.New("bad request")
		}
		return result(c.Begin(*a.Release))
	case "add":
		if len(files) != 1 {
			return nil, errors.New("bad request")
		}
		return nil, c.AddPart(a.Part, files[0])
	case "copy":
		return nil, c.CopyPart(a.Part)
	case "discard":
		c.Discard()
		return nil, nil
	case "start":
		return nil, c.Start(a.Had)
	case "confirm":
		return nil, c.Confirm()
	case "give-up":
		return nil, c.GiveUp()
	}
	return nil, fmt.Errorf("unknown system request %q", a.Do)
}
