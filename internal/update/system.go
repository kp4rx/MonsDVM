package update

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"monsdvm/internal/model"
	"monsdvm/internal/persist"
	"monsdvm/internal/release"
	"monsdvm/internal/sysinfo"
)

// Root is everything about updates that needs root rights. It does not trust its
// caller: the signature, the checksum and the version are checked in here.
type Root interface {
	// Usable tells why this program cannot be replaced, nil if it can.
	Usable() error
	// Unpack checks a release, whose packed program is read from gz, and puts the
	// program next to the running one.
	Unpack(s release.Signed, gz io.Reader) error
	// Discard deletes what Unpack made.
	Discard()
	// Replace puts the unpacked program in the place of the running one, on trial.
	// modem says whether the modem was connected.
	Replace(modem bool) error
	// Restart ends this program and starts the one that is in its place now. It
	// returns only if that is not possible at all.
	Restart()
	// OnTrial reports whether this program still has to prove that it works, and
	// whether the modem was connected before.
	OnTrial() (trial, modem bool)
	// Confirm ends the trial and saves this program on the SD card.
	Confirm() error
	// Rollback puts the previous program back; Restart must follow.
	Rollback(reason string) error
	// Settle saves the result of an update that failed. It can take 20 seconds.
	Settle() error
	// Offer returns the release that was saved with SaveOffer, nil if there is none.
	Offer() *release.Signed
	// SaveOffer keeps a newer release on the SD card, over a restart of the Pi. The
	// same one is not written again. nil forgets it, without writing to the card.
	SaveOffer(s *release.Signed) error
	// Last returns the result of the last update, nil if there was none.
	Last() *model.UpdateResult
}

const (
	stateFile = "/run/monsdvm-update.json" // in RAM: a reboot ends the trial, see System
	maxStarts = 3                          // of a program on trial
)

// System is the Root of a real hotspot. Next to the program P it uses:
//
//	P.new       unpacked, not in use yet
//	P.previous  the old program, until the new one has proved itself
//	P.trial     the new program while the SD card is being written
//
// A new program is only on trial at first. Alpine runs from RAM, so until
// Confirm the SD card still has the old program, and a power cut brings that one
// back. Settings may be saved in the meantime, which copies the program to the
// card as well: commitOld puts the old one into place for that moment.
//
// If the new program crashes, no matter in which goroutine, the supervisor
// starts it again and Boot counts that; after maxStarts it puts the old one back.
// A crash after Confirm is not covered. On a computer that does not run from RAM
// the new program is on the disk at once, and a power cut ends the trial.
type System struct {
	// Shutdown stops everything before Restart.
	Shutdown func()

	version  string
	program  string
	state    string
	result   string
	offer    string
	unusable error
	args     []string
	exec     func(program string, args, env []string) error
	exit     func(code int)

	opMu     sync.Mutex // one operation at a time
	unpacked string     // version of P.new

	mu   sync.Mutex // the fields below
	run  *trial     // nil unless this program is on trial
	last *model.UpdateResult
}

// trial is the content of the state file.
type trial struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Attempts int    `json:"attempts"`
	Modem    bool   `json:"modem"`
	Error    string `json:"error,omitempty"` // why the old program was put back
}

var _ Root = (*System)(nil)

// NewSystem prepares updates of the running program. The result of the last one
// is kept next to the configuration file.
func NewSystem(version, configPath string) *System {
	dir := filepath.Dir(configPath)
	s := &System{
		version: version, state: stateFile, result: filepath.Join(dir, "update.json"), offer: filepath.Join(dir, "update-offer.json"),
		args: os.Args, exec: syscall.Exec, exit: os.Exit,
	}
	var err error
	if s.program, err = os.Executable(); err == nil {
		s.program, err = filepath.EvalSymlinks(s.program)
	}
	switch {
	case runtime.GOOS != "linux" || runtime.GOARCH != "arm":
		s.unusable = errors.New("updates are only made for the Raspberry Pi version")
	case !release.ValidVersion(version):
		s.unusable = fmt.Errorf("this is a development version (%s)", version)
	case err != nil:
		s.unusable = fmt.Errorf("the program file was not found: %w", err)
	default:
		s.unusable = s.writable()
	}
	return s
}

func (s *System) writable() error {
	f, err := os.CreateTemp(filepath.Dir(s.program), ".monsdvm-*")
	if err != nil {
		return fmt.Errorf("the program cannot be replaced: %w", err)
	}
	f.Close()
	return os.Remove(f.Name())
}

func (s *System) Usable() error { return s.unusable }

func (s *System) OnTrial() (bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.run != nil, s.run != nil && s.run.Modem
}

func (s *System) Last() *model.UpdateResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

func (s *System) setLast(t trial, ok bool) *model.UpdateResult {
	r := &model.UpdateResult{From: t.From, To: t.To, At: time.Now().Unix(), OK: ok, Error: t.Error}
	s.mu.Lock()
	s.last = r
	s.mu.Unlock()
	return r
}

func (s *System) readState() (t trial, err error) {
	b, err := os.ReadFile(s.state)
	if err == nil {
		err = json.Unmarshal(b, &t)
	}
	return t, err
}

func (s *System) writeState(t trial) error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.state+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(s.state+".tmp", s.state)
}

// clean ends an update: only the program itself stays.
func (s *System) clean() {
	for _, f := range []string{s.state, s.program + ".new", s.program + ".trial", s.program + ".previous"} {
		_ = os.Remove(f)
	}
}

// Boot must run before anything that could fail in a new program. It does not
// return if the previous program has to be put back.
func (s *System) Boot() {
	if s.unusable != nil {
		return
	}
	if b, err := os.ReadFile(s.result); err == nil {
		var r model.UpdateResult
		if json.Unmarshal(b, &r) == nil {
			s.last = &r
		}
	}
	t, err := s.readState()
	switch {
	case err != nil:
		s.clean()
	case t.To == s.version && t.Error == "":
		if t.Attempts >= maxStarts {
			if err := s.Rollback(fmt.Sprintf("the new version ended %d times before it was ready", t.Attempts)); err != nil {
				log.Printf("Update: could not put the previous version back: %v", err)
			} else {
				s.start()
			}
		}
		t.Attempts++
		if err := s.writeState(t); err != nil {
			log.Printf("Update: %v", err)
		}
		s.run = &t
		_ = persist.Exclusive(func() error { persist.GuardCommit = s.commitOld; return nil })
		log.Printf("Update: version %s is on trial, start %d", t.To, t.Attempts)
	case t.From == s.version:
		if t.Error == "" {
			t.Error = "the new version did not start"
			_ = s.writeState(t)
		}
		s.setLast(t, false)
		log.Printf("Update: back to version %s, because %s failed: %s", t.From, t.To, t.Error)
	default: // somebody installed another version by hand
		s.clean()
	}
}

// Settle saves a failure, so that the version is not installed again by itself.
func (s *System) Settle() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	t, err := s.readState()
	if s.unusable != nil || err != nil || t.From != s.version || t.Error == "" {
		return nil
	}
	err = s.saveResult(s.Last())
	s.clean()
	return err
}

func (s *System) saveResult(r *model.UpdateResult) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return persist.WriteFileAtomic(s.result, append(b, '\n'), 0o644)
}

func (s *System) Offer() *release.Signed {
	b, err := os.ReadFile(s.offer)
	var r release.Signed
	if err != nil || json.Unmarshal(b, &r) != nil || s.checkOffer(r) != nil {
		return nil
	}
	return &r
}

func (s *System) checkOffer(r release.Signed) error {
	m, err := r.Open()
	if err == nil && !release.Newer(m.Version, s.version) {
		err = fmt.Errorf("version %s is not newer than %s", m.Version, s.version)
	}
	return err
}

func (s *System) SaveOffer(r *release.Signed) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if r == nil {
		if err := os.Remove(s.offer); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := s.checkOffer(*r); err != nil {
		return err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(s.offer); err == nil && bytes.Equal(old, b) {
		return nil
	}
	return persist.WriteFileAtomic(s.offer, b, 0o644)
}

func (s *System) Discard() {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.discard()
}

func (s *System) discard() {
	s.unpacked = ""
	_ = os.Remove(s.program + ".new")
}

func (s *System) Unpack(signed release.Signed, gz io.Reader) (err error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.unusable != nil {
		return s.unusable
	}
	m, err := signed.Open()
	if err != nil {
		return err
	}
	if !release.Newer(m.Version, s.version) {
		return fmt.Errorf("version %s is not newer than %s", m.Version, s.version)
	}
	s.discard()
	defer func() {
		if err != nil {
			s.discard()
		}
	}()

	// The folder can be in RAM, which the radio needs too.
	if free, err := freeSpace(filepath.Dir(s.program)); err != nil {
		return err
	} else if free < m.Size+4<<20 {
		return errors.New("there is not enough space for the new version")
	}
	if si := sysinfo.Collect(); si.MemTotalMB > 0 && si.MemTotalMB-si.MemUsedMB < float64(m.Size>>20)+32 {
		return errors.New("there is not enough free memory for the new version")
	}

	path := s.program + ".new"
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	err = unpack(f, gz, m)
	if err == nil {
		err = f.Chmod(0o755)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := s.tryRun(path, m.Version); err != nil {
		return err
	}
	s.unpacked = m.Version
	return nil
}

// unpack never writes more than the signed description allows.
func unpack(w io.Writer, gz io.Reader, m release.Manifest) error {
	packed := &counter{r: io.LimitReader(gz, m.GzSize+1)}
	in := bufio.NewReader(packed)
	z, err := gzip.NewReader(in)
	if err != nil {
		return fmt.Errorf("the download is damaged: %w", err)
	}
	z.Multistream(false)
	sum := sha256.New()
	out := io.MultiWriter(w, sum)
	buf := make([]byte, 32<<10)
	var size int64
	for err == nil {
		var n int
		n, err = z.Read(buf)
		if size += int64(n); size > m.Size {
			return errors.New("the program is larger than announced")
		}
		if _, werr := out.Write(buf[:n]); werr != nil {
			return werr
		}
		time.Sleep(10 * time.Millisecond) // the radio needs the only processor
	}
	if err != io.EOF {
		return fmt.Errorf("the download is damaged: %w", err)
	}
	if _, err := io.Copy(io.Discard, in); err != nil {
		return fmt.Errorf("the download is damaged: %w", err)
	}
	if size != m.Size || packed.n != m.GzSize || hex.EncodeToString(sum.Sum(nil)) != m.SHA256 {
		return errors.New("the download is not the announced program: wrong size or checksum")
	}
	return nil
}

type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// tryRun asks the new program for its version, with the arguments it will get.
func (s *System) tryRun(path, version string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out []byte
	var err error
	for range 5 {
		cmd := exec.CommandContext(ctx, path, append(append([]string{}, s.args[1:]...), "-version")...)
		cmd.Env, cmd.Dir, cmd.WaitDelay = []string{"PATH=/usr/bin:/bin"}, "/", time.Second
		out, err = cmd.Output()
		if !errors.Is(err, syscall.ETXTBSY) {
			break
		}
		// Another command that is just being started still holds the new file open.
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("the new version does not run here: %w", err)
	}
	if f := strings.Fields(string(out)); len(f) < 2 || f[0] != "MonsDVM" || f[1] != version {
		return fmt.Errorf("the new program does not say that it is version %s", version)
	}
	return nil
}

func (s *System) Replace(modem bool) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.unpacked == "" {
		return errors.New("there is no new version to install")
	}
	defer s.discard()
	return persist.Exclusive(func() error {
		p := s.program
		_ = os.Remove(p + ".previous")
		if err := os.Link(p, p+".previous"); err != nil {
			return err
		}
		err := s.writeState(trial{From: s.version, To: s.unpacked, Modem: modem})
		if err == nil {
			err = os.Rename(p+".new", p)
		}
		if err != nil {
			s.clean()
			return err
		}
		persist.GuardCommit = s.commitOld
		return nil
	})
}

// commitOld commits with the old program in place, see System. If this program
// ends in between, the old one starts and reports a failed update.
func (s *System) commitOld(pack func() error) error {
	p := s.program
	_ = os.Remove(p + ".trial")
	_ = os.Remove(p + ".new")
	if err := os.Link(p, p+".trial"); err != nil {
		return err
	}
	defer os.Rename(p+".trial", p)
	if err := os.Link(p+".previous", p+".new"); err != nil {
		return err
	}
	if err := os.Rename(p+".new", p); err != nil {
		return err
	}
	return pack()
}

func (s *System) Confirm() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	t := s.run
	s.mu.Unlock()
	if t == nil {
		return errors.New("no version is on trial")
	}
	guard := func(g func(func() error) error) {
		_ = persist.Exclusive(func() error { persist.GuardCommit = g; return nil })
	}
	guard(nil)
	if s.Offer() == nil { // it was for this version
		_ = os.Remove(s.offer)
	}
	old := s.Last()
	if err := s.saveResult(s.setLast(*t, true)); err != nil { // commits the program too
		guard(s.commitOld)
		s.mu.Lock()
		s.last = old
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	s.run = nil
	s.mu.Unlock()
	s.clean()
	return nil
}

func (s *System) Rollback(reason string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return persist.Exclusive(func() error {
		t, err := s.readState()
		if err != nil {
			return err
		}
		if err := os.Rename(s.program+".previous", s.program); err != nil {
			return err
		}
		persist.GuardCommit = nil
		t.Error = reason
		return s.writeState(t)
	})
}

func (s *System) Restart() {
	if s.Shutdown != nil {
		done := make(chan struct{})
		go func() { s.Shutdown(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second): // the new program takes over anyway
		}
	}
	s.start()
}

// start replaces this process, once nothing is being written to the SD card.
func (s *System) start() {
	err := persist.Exclusive(func() error { return s.exec(s.program, s.args, os.Environ()) })
	log.Printf("Update: could not start %s: %v", s.program, err)
	if t, terr := s.readState(); terr == nil && t.Error == "" {
		if err := s.Rollback(fmt.Sprintf("the new version could not be started: %v", err)); err != nil {
			log.Printf("Update: could not put the previous version back: %v", err)
		}
	}
	s.exit(1) // the supervisor starts what is in place now
}
