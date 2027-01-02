//go:build linux

package rootpart

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"monsdvm/internal/devfile"
	"monsdvm/internal/flasher"
	"monsdvm/internal/model"
	"monsdvm/internal/persist"
	"monsdvm/internal/release"
	"monsdvm/internal/sysinfo"
	"monsdvm/internal/system"
	"monsdvm/internal/update"
	"monsdvm/internal/wifi"
)

// Client is the worker's connection to the root part.
type Client struct {
	// Shutdown stops everything before Restart.
	Shutdown func()

	conn *net.UnixConn
	mu   sync.Mutex
	next uint64
	wait map[uint64]chan answer
	gone chan struct{}
}

type answer struct {
	reply
	files []*os.File
}

var _ update.Root = (*Client)(nil)

// IsWorker reports whether the root part started this process.
func IsWorker() bool { return os.Getenv(workerEnv) != "" && os.Getuid() == UID }

// Connect makes this process a worker: devices are opened and files saved through
// the root part from now on. lost is called when the root part has ended.
func Connect(lost func()) (*Client, error) {
	os.Unsetenv(workerEnv)
	// Programs that run as somebody else (setuid) get no rights from here on.
	const prSetNoNewPrivs = 38
	if _, _, e := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
		return nil, fmt.Errorf("could not give up rights: %w", e)
	}
	conn, err := unixConn(workerFD)
	if err != nil {
		return nil, err
	}
	c := newClient(conn)
	go func() { <-c.gone; lost() }()
	devfile.Open = c.open
	persist.CommitElsewhere = func() error { return c.call(context.Background(), opCommit, nil, nil) }
	persist.SaveElsewhere = func(path string, src *os.File) error {
		return c.call(context.Background(), opData, path, nil, int(src.Fd()))
	}
	sysinfo.Companion = os.Getppid()
	return c, nil
}

func newClient(conn *net.UnixConn) *Client {
	c := &Client{conn: conn, wait: map[uint64]chan answer{}, gone: make(chan struct{})}
	go c.read()
	return c
}

func (c *Client) read() {
	defer close(c.gone)
	buf := make([]byte, maxMessage+1)
	for {
		b, files, err := receive(c.conn, buf)
		if err != nil {
			return
		}
		a := answer{files: files}
		_ = json.Unmarshal(b, &a.reply)
		c.mu.Lock()
		ch := c.wait[a.ID]
		delete(c.wait, a.ID)
		c.mu.Unlock()
		if ch == nil { // nobody waits any more
			closeAll(files)
			continue
		}
		ch <- a
	}
}

var errGone = errors.New("the root part of MonsDVM has ended")

// remoteError keeps what callers ask for with errors.Is and errors.As.
type remoteError struct {
	text string
	is   []error
}

func (e *remoteError) Error() string   { return e.text }
func (e *remoteError) Unwrap() []error { return e.is }

// call sends a request and waits for its answer. fds stay open.
func (c *Client) call(ctx context.Context, op string, args, res any, fds ...int) error {
	files, err := c.callFiles(ctx, op, args, res, fds...)
	closeAll(files)
	return err
}

func (c *Client) callFiles(ctx context.Context, op string, args, res any, fds ...int) ([]*os.File, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	ch := make(chan answer, 1)
	c.mu.Lock()
	c.next++
	id := c.next
	c.wait[id] = ch
	c.mu.Unlock()
	drop := func() {
		c.mu.Lock()
		delete(c.wait, id)
		c.mu.Unlock()
		select {
		case a := <-ch:
			closeAll(a.files)
		default:
		}
	}
	b, err := json.Marshal(request{ID: id, Op: op, Args: raw})
	if err == nil && len(b) > maxMessage {
		err = errors.New("the request is too long")
	}
	if err == nil {
		err = send(c.conn, b, fds...)
	}
	if err != nil {
		drop()
		return nil, err
	}
	select {
	case a := <-ch:
		if a.Error != "" {
			e := &remoteError{text: a.Error}
			if a.Kind > 0 && a.Kind <= len(kinds) {
				e.is = append(e.is, kinds[a.Kind-1])
			}
			if a.Errno != 0 {
				e.is = append(e.is, syscall.Errno(a.Errno))
			}
			return a.files, e
		}
		if res != nil && len(a.Result) > 0 {
			err = json.Unmarshal(a.Result, res)
		}
		return a.files, err
	case <-c.gone:
		return nil, errGone
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
}

func (c *Client) open(path string, nonblock bool) (int, error) {
	files, err := c.callFiles(context.Background(), opDevice, deviceArgs{Path: path, NonBlock: nonblock}, nil)
	defer closeAll(files)
	if err != nil {
		return -1, err
	}
	if len(files) != 1 {
		return -1, errors.New("no device received")
	}
	// A copy, because the os.File would close it when it is collected.
	fd, _, e := syscall.Syscall(syscall.SYS_FCNTL, files[0].Fd(), syscall.F_DUPFD_CLOEXEC, 3)
	if e != 0 {
		return -1, e
	}
	if nonblock { // Fd made it a blocking one
		err = syscall.SetNonblock(int(fd), true)
	}
	return int(fd), err
}

// Power turns the Pi off or restarts it.
func (c *Client) Power(action string) error {
	return c.call(context.Background(), opPower, action, nil)
}

// SetHostname changes the name of the hotspot. It is saved with the next commit.
func (c *Client) SetHostname(name string) error {
	return c.call(context.Background(), opHostname, name, nil)
}

// Flash writes firmware to the modem, whose port must not be in use.
func (c *Client) Flash(ctx context.Context, image []byte, o flasher.Options) (*flasher.Result, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, err
	}
	go func() { _, _ = inW.Write(image); inW.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer outR.Close()
		for d := json.NewDecoder(bufio.NewReader(outR)); ; {
			var p flasher.Progress
			if d.Decode(&p) != nil {
				return
			}
			if o.OnProgress != nil {
				o.OnProgress(p)
			}
		}
	}()
	var res flasher.Result
	err = c.call(ctx, opFlash, flashArgs{
		Tool: o.STM32FlashPath, Port: o.Port, Baud: o.Baud, Boot0Pin: o.Boot0Pin, ResetPin: o.ResetPin, DisableGPIO: o.DisableGPIO,
		AutoSwapPolarity: o.AutoSwapPolarity, Verify: o.Verify, Unlock: o.Unlock, SkipVectorCheck: o.SkipVectorCheck,
	}, &res, int(inR.Fd()), int(outW.Fd()))
	inR.Close()
	outW.Close()
	if ctx.Err() == nil {
		<-done // the last progress before the result
	}
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// WiFi returns the Wi-Fi of the system.
func (c *Client) WiFi(iface string) wifi.Control {
	if iface == "" {
		iface = "wlan0"
	}
	return &wifiClient{c, iface}
}

type wifiClient struct {
	c     *Client
	iface string
}

func (w *wifiClient) call(ctx context.Context, a wifiArgs, res any) error {
	a.Interface = w.iface
	if t, ok := ctx.Deadline(); ok {
		a.Timeout = max(time.Until(t), time.Millisecond)
	}
	return w.c.call(ctx, opWiFi, a, res)
}

func (w *wifiClient) Interface() string { return w.iface }
func (w *wifiClient) IsMock() bool      { return false }

func (w *wifiClient) Status(ctx context.Context) (wifi.Status, error) {
	var r statusReply
	if err := w.call(ctx, wifiArgs{Do: "status"}, &r); err != nil {
		return wifi.Status{Interface: w.iface, State: "UNAVAILABLE"}, err
	}
	if r.Error != "" {
		return r.Status, errors.New(r.Error)
	}
	return r.Status, nil
}

func (w *wifiClient) Scan(ctx context.Context) (r []wifi.ScanResult, err error) {
	err = w.call(ctx, wifiArgs{Do: "scan"}, &r)
	return r, err
}

func (w *wifiClient) ListSaved() (r []wifi.SavedNetwork, err error) {
	err = w.call(context.Background(), wifiArgs{Do: "saved"}, &r)
	return r, err
}

func (w *wifiClient) AddOrUpdateNetwork(ctx context.Context, req wifi.AddNetworkRequest) error {
	return w.call(ctx, wifiArgs{Do: "add", Network: &req}, nil)
}

func (w *wifiClient) DeleteNetwork(ctx context.Context, ssid string) error {
	return w.call(ctx, wifiArgs{Do: "delete", Text: ssid}, nil)
}

func (w *wifiClient) Connect(ctx context.Context, ssid string) error {
	return w.call(ctx, wifiArgs{Do: "connect", Text: ssid}, nil)
}

func (w *wifiClient) SetCountry(ctx context.Context, country string) error {
	return w.call(ctx, wifiArgs{Do: "country", Text: country}, nil)
}

func (w *wifiClient) APUp(ctx context.Context, cfg wifi.APConfig) error {
	return w.call(ctx, wifiArgs{Do: "ap-up", AP: &cfg}, nil)
}

func (w *wifiClient) APDown(ctx context.Context) error {
	return w.call(ctx, wifiArgs{Do: "ap-down"}, nil)
}

func (c *Client) update(a updateArgs) (r updateReply, err error) {
	err = c.call(context.Background(), opUpdate, a, &r)
	return r, err
}

func (c *Client) Usable() error { _, err := c.update(updateArgs{Do: "usable"}); return err }

func (c *Client) OnTrial() (trial, modem bool) {
	r, _ := c.update(updateArgs{Do: "trial"})
	return r.Trial, r.Modem
}

func (c *Client) Last() *model.UpdateResult {
	r, _ := c.update(updateArgs{Do: "last"})
	return r.Last
}

func (c *Client) Offer() *release.Signed {
	r, _ := c.update(updateArgs{Do: "offer"})
	return r.Offer
}

func (c *Client) Discard() { _, _ = c.update(updateArgs{Do: "discard"}) }

func (c *Client) Replace(modem bool) error {
	_, err := c.update(updateArgs{Do: "replace", Modem: modem})
	return err
}

func (c *Client) Rollback(reason string) error {
	_, err := c.update(updateArgs{Do: "rollback", Reason: reason})
	return err
}

// The next three save to the SD card, so no file may change here meanwhile.

func (c *Client) save(a updateArgs) error {
	return persist.Exclusive(func() error { _, err := c.update(a); return err })
}

func (c *Client) Confirm() error { return c.save(updateArgs{Do: "confirm"}) }
func (c *Client) Settle() error  { return c.save(updateArgs{Do: "settle"}) }
func (c *Client) SaveOffer(s *release.Signed) error {
	return c.save(updateArgs{Do: "save-offer", Release: s})
}

// Unpack passes the download on to the root part, which checks it.
func (c *Client) Unpack(s release.Signed, gz io.Reader) error {
	return passOn(gz, func(fd int) error {
		return c.call(context.Background(), opUpdate, updateArgs{Do: "unpack", Release: &s}, nil, fd)
	})
}

// passOn gives the root part a pipe to read a download from.
func passOn(from io.Reader, call func(fd int) error) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	read := make(chan error, 1)
	go func() {
		src := &source{r: from}
		_, _ = io.Copy(w, src)
		w.Close()
		read <- src.err
	}()
	err = call(int(r.Fd()))
	r.Close()
	if err == nil {
		return nil
	}
	// If the download broke off, that is the reason and not what the root part saw.
	select {
	case e := <-read:
		if e != nil {
			return fmt.Errorf("the download is damaged: %w", e)
		}
	case <-time.After(time.Second):
	}
	return err
}

type source struct {
	r   io.Reader
	err error
}

func (s *source) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}

// Restart ends the worker and starts the program that is in place now.
func (c *Client) Restart() {
	if c.Shutdown != nil {
		done := make(chan struct{})
		go func() { c.Shutdown(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second): // the new program takes over anyway
		}
	}
	_ = c.call(context.Background(), opRestart, nil, nil)
}

// SystemClient is the update.SystemRoot of the worker.
type SystemClient struct{ c *Client }

var _ update.SystemRoot = SystemClient{}

func (c *Client) System() SystemClient { return SystemClient{c} }

func (s SystemClient) call(a systemArgs, res any, fds ...int) error {
	return s.c.call(context.Background(), opSystem, a, res, fds...)
}

func (s SystemClient) Info() (i system.Info) {
	if err := s.call(systemArgs{Do: "info"}, &i); err != nil {
		i.Error = err.Error()
	}
	return i
}

func (s SystemClient) Begin(r release.Signed) (download []release.Part, err error) {
	err = s.call(systemArgs{Do: "begin", Release: &r}, &download)
	return download, err
}

func (s SystemClient) AddPart(name string, r io.Reader) error {
	return passOn(r, func(fd int) error { return s.call(systemArgs{Do: "add", Part: name}, nil, fd) })
}

func (s SystemClient) CopyPart(name string) error {
	return s.call(systemArgs{Do: "copy", Part: name}, nil)
}

func (s SystemClient) Discard() { _ = s.call(systemArgs{Do: "discard"}, nil) }
func (s SystemClient) Start(had system.Had) error {
	return s.call(systemArgs{Do: "start", Had: had}, nil)
}
func (s SystemClient) Confirm() error { return s.call(systemArgs{Do: "confirm"}, nil) }
func (s SystemClient) GiveUp() error  { return s.call(systemArgs{Do: "give-up"}, nil) }
