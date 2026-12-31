package calibrate

import (
	"errors"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"monsdvm/internal/config"
	"monsdvm/internal/dmr"
	"monsdvm/internal/model"
	"monsdvm/internal/modem"
)

// Sim is a hotspot board with a DMR radio next to it, for tests and for the mock
// modem. Its radio needs the offsets RX and TX.
type Sim struct {
	RX, TX   int
	Firmware string
	Color    uint8  // of the radio
	ID       uint32 // of the radio
	// Keyed says whether the talk button is held.
	Keyed func() bool
	// Direct says whether the radio transmits on the frequency on which it
	// listens. If not, a duplex hotspot has to answer it and go on transmitting.
	Direct func() bool

	// Width makes the signal vanish suddenly this far from RX, as on real boards,
	// each time up to Jitter Hz earlier or later. 0: it fades slowly.
	Width, Jitter int
	// Drop is how often (0 to 1) nothing is received at an offset, for no reason.
	Drop float64

	freqRX, freqTX int64 // of the hotspot, as set in the radio
	rng            *rand.Rand

	mu       sync.Mutex
	now      func() time.Time
	out, in  []byte
	rx, tx   int64 // tuned to
	nextRX   int64
	nextTX   int64
	mode     byte
	simplex  bool
	shake    int64 // of the edge, at this tuning
	dropped  bool
	started  bool // the duplex transmitter; like fifo it outlives a configuration
	sending  bool // on the air
	sendAt   time.Time
	fifo     [2][][]byte
	granted  bool // the radio got through and transmits
	pressed  bool // the talk button was held at the last look
	frame    int
	at       time.Time // of the next burst
	toneAt   time.Time // when the radio last played the tone
	toneSent int
	closed   bool
}

// NewSim needs the frequencies of the configuration that the session gets.
func NewSim(rxFreq, txFreq uint32, rx, tx int) *Sim {
	return &Sim{RX: rx, TX: tx, Firmware: modem.DefaultMockFirmware, Color: 1, ID: 3180001, now: time.Now,
		freqRX: int64(rxFreq), freqTX: int64(txFreq), rng: rand.New(rand.NewPCG(1, 2)),
		Keyed: func() bool { return false }, Direct: func() bool { return false }}
}

// Playing reports whether the radio plays the tone now.
func (m *Sim) Playing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.toneAt.IsZero() && m.now().Sub(m.toneAt) < 300*time.Millisecond
}

// simBER is the share of wrong bits, and whether the signal is found at all.
func simBER(off int64) (float64, bool) {
	d := math.Abs(float64(off))
	return min(math.Pow(d/1700, 4), 0.2), d < 1500
}

func (m *Sim) reply(cmd byte, data ...byte) {
	m.out = append(m.out, modem.FrameStart, byte(len(data)+3), cmd)
	m.out = append(m.out, data...)
}

func (m *Sim) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}

func (m *Sim) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0, errors.New("closed")
	}
	m.in = append(m.in, p...)
	for len(m.in) > 2 && len(m.in) >= int(m.in[1]) {
		f := m.in[:m.in[1]]
		m.in = m.in[m.in[1]:]
		m.command(f[2], f[3:])
	}
	return len(p), nil
}

func (m *Sim) command(cmd byte, d []byte) {
	ack := true
	switch cmd {
	case modem.CmdGetVersion:
		m.reply(cmd, append([]byte{1}, m.Firmware...)...)
		return
	case modem.CmdGetStatus:
		var flags byte
		if m.sending {
			flags = modem.StatusFlagTX
		}
		m.reply(cmd, modem.Cap1DMR, m.mode, flags, 0, m.space(0), m.space(1), 0, 0, 0, 0, 0)
		return
	case modem.CmdSetFreq: // takes effect with the configuration, as in MMDVM_HS
		le := func(b []byte) int64 {
			return int64(b[0]) | int64(b[1])<<8 | int64(b[2])<<16 | int64(b[3])<<24
		}
		m.nextRX, m.nextTX = le(d[1:]), le(d[5:])
	case modem.CmdSetConfig:
		m.rx, m.tx = m.nextRX, m.nextTX
		m.shake = int64(m.rng.IntN(2*m.Jitter+1) - m.Jitter)
		m.dropped = m.rng.Float64() < m.Drop
		m.simplex = d[0]&0x80 != 0
		m.mode = modem.ModeIdle
	case modem.CmdSetMode:
		m.mode = d[0]
	case modem.CmdDMRStart:
		ack = false
		if on := d[0] == 1; m.mode == modem.ModeDMR && on != m.sending {
			m.started = on
			m.sendAt = m.now().Add(simStartup)
		}
	case modem.CmdDMRData1, modem.CmdDMRData2:
		ack = false
		if slot := int(cmd-modem.CmdDMRData1) / int(modem.CmdDMRData2-modem.CmdDMRData1); m.space(slot) > 0 {
			m.fifo[slot] = append(m.fifo[slot], append([]byte(nil), d...))
		}
	}
	m.transmit()
	if ack {
		m.reply(modem.CmdAck, cmd)
	}
}

const (
	simFIFO    = 28 // bursts for each timeslot, as in MMDVM_HS
	simStartup = 600 * time.Millisecond
)

func (m *Sim) space(slot int) byte { return byte(simFIFO - len(m.fifo[slot])) }

// transmit takes the bursts that are due from the buffers. As in the firmware, a
// duplex board empties them only while its transmitter is started.
func (m *Sim) transmit() {
	now := m.now()
	was := m.sending
	m.sending = m.mode == modem.ModeDMR && (m.started && !m.simplex || m.simplex && len(m.fifo[1]) > 0)
	if m.simplex && m.sending && !was {
		m.sendAt = now
	}
	for ; m.sending && !now.Before(m.sendAt); m.sendAt = m.sendAt.Add(frameTime) {
		if now.Sub(m.sendAt) > time.Second {
			m.sendAt = now
		}
		for slot := range m.fifo {
			if len(m.fifo[slot]) > 0 {
				m.heard(m.fifo[slot][0])
				m.fifo[slot] = m.fifo[slot][1:]
			}
		}
	}
}

// heard is what the radio does with a burst from the hotspot.
func (m *Sim) heard(d []byte) {
	if off := m.tx - m.freqTX - int64(m.TX); off > -2500 && off < 2500 && d[0] == 0 && [9]byte(d[1:10]) == [9]byte(tone[:9]) {
		m.toneAt = m.now()
		m.toneSent++
	}
}

func (m *Sim) Read(p []byte) (int, error) {
	keyed, direct := m.Keyed(), m.Direct()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0, errors.New("closed")
	}
	m.transmit()
	m.radio(keyed, direct || m.freqRX == m.freqTX)
	n := copy(p, m.out)
	m.out = m.out[n:]
	return n, nil
}

// radio sends the bursts that are due.
func (m *Sim) radio(keyed, direct bool) {
	now := m.now()
	if !keyed {
		if m.granted {
			m.burst(model.DTTerminatorWithLC)
		}
		m.granted, m.pressed = false, false
		return
	}
	if !m.pressed {
		m.pressed, m.frame, m.at = true, 0, now
		m.granted = direct
	}
	freq := m.freqRX
	if direct {
		freq = m.freqTX
	}
	off := m.rx - freq - int64(m.RX)
	ber, found := simBER(off)
	if m.Width > 0 {
		ber, found = 0.002, max(off, -off) < int64(m.Width)+m.shake && !m.dropped
	}
	if !m.granted {
		if m.sending {
			m.granted, m.frame, m.at = true, 0, now
		} else if found && ber < 0.05 && now.After(m.at) && !m.simplex {
			m.at = now.Add(500 * time.Millisecond)
			m.wakeup()
		}
		return
	}
	if !direct && !m.sending {
		m.granted = false // and it stays off until the button is pressed again
		m.at = now.Add(time.Hour)
		return
	}
	for ; !now.Before(m.at); m.at = m.at.Add(frameTime) {
		if now.Sub(m.at) > time.Second {
			m.at = now
		}
		if found {
			if m.frame == 0 {
				m.burst(model.DTVoiceLCHeader)
			} else {
				m.voice(ber)
			}
		}
		m.frame++
	}
}

func (m *Sim) lc() *dmr.LC { return dmr.NewLC(model.FLCOGroup, m.ID, 9) }

// demoID is a radio that the hotspot accepts.
func demoID(cfg *config.Config) uint32 {
	id := cfg.DMR.ID
	for id > 9999999 {
		id /= 10
	}
	if id < 10000 {
		id = 3180001
	}
	return id
}

func (m *Sim) burst(t model.DataType) {
	var b [33]byte
	dmr.EncodeFullLC(m.lc(), b[:], t)
	st := dmr.SlotType{ColorCode: m.Color, DataType: uint8(t)}
	st.Encode(b[:])
	dmr.AddDMRDataSync(b[:], false)
	m.reply(modem.CmdDMRData2, append([]byte{modem.DMRSyncData | uint8(t)}, b[:]...)...)
}

func (m *Sim) wakeup() {
	c := dmr.NewCSBK()
	raw := make([]byte, 12)
	raw[0] = 0x80 | byte(dmr.CSBKOBSDwnAct)
	raw[4], raw[5], raw[6] = 0xFF, 0xFF, 0xFF
	id := m.ID
	raw[7], raw[8], raw[9] = byte(id>>16), byte(id>>8), byte(id)
	c.SetCSBKData(raw)
	var b [33]byte
	c.Encode(b[:])
	st := dmr.SlotType{ColorCode: m.Color, DataType: uint8(model.DTCSBK)}
	st.Encode(b[:])
	dmr.AddDMRDataSync(b[:], false)
	m.reply(modem.CmdDMRData1, append([]byte{modem.DMRIdleRX | modem.DMRSyncData | uint8(model.DTCSBK)}, b[:]...)...)
}

func (m *Sim) voice(ber float64) {
	b := tone
	n := byte((m.frame - 1) % 6)
	ctrl := n
	if n == 0 {
		ctrl = modem.DMRSyncAudio
		dmr.AddDMRAudioSync(b[:], false)
	} else {
		var ed dmr.EmbeddedData
		ed.SetLC(m.lc())
		emb := dmr.EMB{ColorCode: m.Color, LCSS: ed.GetData(b[:], n)}
		emb.Encode(b[:])
	}
	for i := range 264 {
		if (i < 108 || i >= 156) && m.rng.Float64() < ber {
			b[i/8] ^= 0x80 >> (i % 8)
		}
	}
	m.reply(modem.CmdDMRData2, append([]byte{ctrl}, b[:]...)...)
}
