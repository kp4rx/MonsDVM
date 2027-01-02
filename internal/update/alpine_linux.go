package update

import (
	"errors"
	"io"
	"log"
	"os/exec"
	"sync"
	"time"

	"monsdvm/internal/persist"
	"monsdvm/internal/release"
	"monsdvm/internal/system"
)

// trialLimit is more than the worker takes to decide.
const trialLimit = 10 * time.Minute

// alpine is the SystemRoot in the root part.
type alpine struct {
	card *system.Card
	err  error // why there is none
	once sync.Once
	stop func() // turns the watchdog off
}

// OpenSystem must run soon after the start: if a system is on trial, the watchdog waits
// for a sign of life.
func OpenSystem(version string) SystemRoot {
	a := &alpine{}
	if a.card, a.err = system.Open(version); a.err != nil {
		return a
	}
	if a.card.OnTrial() {
		stop, err := system.Watch(trialLimit)
		if err != nil {
			log.Printf("Update: no watchdog: %v", err)
		}
		a.stop = stop
	} else if err := a.card.Settle(); err != nil {
		log.Printf("Update: could not note how the system update ended: %v", err)
	}
	return a
}

func (a *alpine) Info() system.Info {
	if a.err != nil {
		return system.Info{Error: a.err.Error(), Version: "original"}
	}
	return a.card.Info()
}

func (a *alpine) Begin(s release.Signed) ([]release.Part, error) {
	if a.err != nil {
		return nil, a.err
	}
	return a.card.Begin(s)
}

func (a *alpine) AddPart(name string, r io.Reader) error {
	if a.err != nil {
		return a.err
	}
	return a.card.AddPart(name, r)
}

func (a *alpine) CopyPart(name string) error {
	if a.err != nil {
		return a.err
	}
	return a.card.CopyPart(name)
}

func (a *alpine) Discard() {
	if a.err == nil {
		a.card.Discard()
	}
}

func (a *alpine) Start(had system.Had) error {
	if a.err != nil {
		return a.err
	}
	return a.card.Start(had)
}

func (a *alpine) Confirm() error {
	if a.err != nil {
		return a.err
	}
	if err := a.card.Confirm(); err != nil {
		return err
	}
	if a.stop != nil {
		a.once.Do(a.stop)
	}
	return nil
}

func (a *alpine) GiveUp() error {
	if a.err != nil || !a.card.OnTrial() {
		return errors.New("no system is on trial")
	}
	return persist.Exclusive(func() error { return exec.Command("/sbin/reboot").Run() })
}
