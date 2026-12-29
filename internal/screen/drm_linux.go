package screen

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// Kernel mode setting through /dev/dri, using the ioctls and structures of the
// kernel's include/uapi/drm/drm_mode.h. The structures are laid out so that
// 64-bit fields are naturally aligned on 32-bit ARM as well.

type drmResources struct {
	fbs, crtcs, connectors, encoders                     uint64
	countFBs, countCRTCs, countConnectors, countEncoders uint32
	minW, maxW, minH, maxH                               uint32
}

type drmConnector struct {
	encoders, modes, props, propValues   uint64
	countModes, countProps, countEncoder uint32
	encoderID, connectorID               uint32
	connectorType, connectorTypeID       uint32
	connection, mmWidth, mmHeight        uint32
	subpixel, pad                        uint32
}

type drmEncoder struct{ id, typ, crtcID, possibleCRTCs, possibleClones uint32 }

type drmCRTC struct {
	connectors                                                uint64
	countConnectors, crtcID, fbID, x, y, gammaSize, modeValid uint32
	mode                                                      drmMode
}

type drmCreateDumb struct {
	height, width, bpp, flags, handle, pitch uint32
	size                                     uint64
}

type drmMapDumb struct {
	handle, pad uint32
	offset      uint64
}

type drmFB struct{ id, width, height, pitch, bpp, depth, handle uint32 }

type drmDirty struct {
	fbID, flags, color, numClips uint32
	clips                        uint64
}

const (
	nrGetResources = 0xA0
	nrSetCRTC      = 0xA2
	nrGetEncoder   = 0xA6
	nrGetConnector = 0xA7
	nrAddFB        = 0xAE
	nrDirtyFB      = 0xB1
	nrCreateDumb   = 0xB2
	nrMapDumb      = 0xB3

	drmConnected = 1
)

func drmIoctl[T any](fd int, nr uintptr, arg *T) error {
	req := uintptr(3)<<30 | unsafe.Sizeof(*arg)<<16 | 'd'<<8 | nr // _IOWR('d', nr, T)
	for {
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(unsafe.Pointer(arg)))
		if e == 0 {
			return nil
		}
		if e != syscall.EINTR && e != syscall.EAGAIN {
			return e
		}
	}
}

// addr returns the address of a slice for a kernel structure. The slice stays
// where it is until pin is released.
func addr[T any](pin *runtime.Pinner, s []T) uint64 {
	if len(s) == 0 {
		return 0
	}
	pin.Pin(&s[0])
	return uint64(uintptr(unsafe.Pointer(&s[0])))
}

const sysDRM = "/sys/class/drm"

// probe looks for a display without opening the graphics device, so it is
// cheap enough to repeat. It reads the state the kernel keeps for each port.
func probe() (card string, err error) {
	ports, _ := filepath.Glob(sysDRM + "/card*-*/status")
	if len(ports) == 0 {
		return "", errNoHardware
	}
	for _, p := range ports {
		name := filepath.Base(filepath.Dir(p))
		card, port, _ := strings.Cut(name, "-")
		if !usablePort(port) {
			continue
		}
		if b, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(b)) == "connected" {
			return "/dev/dri/" + card, nil
		}
	}
	return "", errNoMonitor
}

// kmsDisplay shows one frame buffer on one connected monitor. Closing the
// device releases everything, and the kernel puts its text console back.
type kmsDisplay struct {
	fd           int
	mem          []byte
	fbID         uint32
	w, h, stride int
}

func openDisplay(card string) (_ display, err error) {
	fd, err := syscall.Open(card, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", card, err)
	}
	d := &kmsDisplay{fd: fd}
	defer func() {
		if err != nil {
			d.Close()
		}
	}()

	var pin runtime.Pinner
	defer pin.Unpin()

	var res drmResources
	if err := drmIoctl(fd, nrGetResources, &res); err != nil {
		return nil, fmt.Errorf("get resources: %w", err)
	}
	crtcs, conns := make([]uint32, res.countCRTCs), make([]uint32, res.countConnectors)
	res = drmResources{
		crtcs: addr(&pin, crtcs), countCRTCs: uint32(len(crtcs)),
		connectors: addr(&pin, conns), countConnectors: uint32(len(conns)),
	}
	if err := drmIoctl(fd, nrGetResources, &res); err != nil {
		return nil, fmt.Errorf("get resources: %w", err)
	}

	err = errNoMonitor
	for _, id := range conns {
		conn := drmConnector{connectorID: id}
		if e := drmIoctl(fd, nrGetConnector, &conn); e != nil || conn.connection != drmConnected ||
			conn.countModes == 0 || !usableConnector(conn.connectorType) {
			continue
		}
		modes, encoders := make([]drmMode, conn.countModes), make([]uint32, conn.countEncoder)
		full := drmConnector{
			connectorID: id,
			modes:       addr(&pin, modes), countModes: uint32(len(modes)),
			encoders: addr(&pin, encoders), countEncoder: uint32(len(encoders)),
		}
		if e := drmIoctl(fd, nrGetConnector, &full); e != nil {
			err = fmt.Errorf("get connector: %w", e)
			continue
		}
		modes = modes[:min(len(modes), int(full.countModes))]
		mode, ok := pickMode(modes)
		if !ok {
			continue
		}
		if err = d.allocate(&pin, int(mode.width), int(mode.height)); err != nil {
			return nil, err
		}
		err = errors.New("no display controller available")
		for _, encID := range encoders {
			enc := drmEncoder{id: encID}
			if e := drmIoctl(fd, nrGetEncoder, &enc); e != nil {
				continue
			}
			for i, crtc := range crtcs {
				if enc.possibleCRTCs&(1<<i) == 0 {
					continue
				}
				set := drmCRTC{
					connectors: addr(&pin, []uint32{id}), countConnectors: 1,
					crtcID: crtc, fbID: d.fbID, modeValid: 1, mode: mode,
				}
				if e := drmIoctl(fd, nrSetCRTC, &set); e != nil {
					err = fmt.Errorf("set mode %dx%d: %w", mode.width, mode.height, e)
					continue
				}
				return d, nil
			}
		}
		return nil, err
	}
	return nil, err
}

func (d *kmsDisplay) allocate(pin *runtime.Pinner, w, h int) error {
	buf := drmCreateDumb{width: uint32(w), height: uint32(h), bpp: 32}
	if err := drmIoctl(d.fd, nrCreateDumb, &buf); err != nil {
		return fmt.Errorf("allocate %dx%d: %w", w, h, err)
	}
	fb := drmFB{width: buf.width, height: buf.height, pitch: buf.pitch, bpp: 32, depth: 24, handle: buf.handle}
	if err := drmIoctl(d.fd, nrAddFB, &fb); err != nil {
		return fmt.Errorf("add frame buffer: %w", err)
	}
	m := drmMapDumb{handle: buf.handle}
	if err := drmIoctl(d.fd, nrMapDumb, &m); err != nil {
		return fmt.Errorf("map frame buffer: %w", err)
	}
	mem, err := syscall.Mmap(d.fd, int64(m.offset), int(buf.size), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return fmt.Errorf("mmap frame buffer: %w", err)
	}
	d.mem, d.fbID, d.w, d.h, d.stride = mem, fb.id, w, h, int(buf.pitch)
	return nil
}

func (d *kmsDisplay) Size() (int, int) { return d.w, d.h }

func (d *kmsDisplay) Show(c *canvas, areas []rect) {
	for _, r := range areas {
		for y := r.y; y < r.y+r.h; y++ {
			src := c.pix[y*c.w+r.x : y*c.w+r.x+r.w]
			if len(src) > 0 {
				copy(d.mem[y*d.stride+4*r.x:], unsafe.Slice((*byte)(unsafe.Pointer(&src[0])), 4*len(src)))
			}
		}
	}
	// Displays without direct scan-out need a nudge; the others refuse this.
	_ = drmIoctl(d.fd, nrDirtyFB, &drmDirty{fbID: d.fbID})
}

func (d *kmsDisplay) Close() {
	if d.mem != nil {
		_ = syscall.Munmap(d.mem)
		d.mem = nil
	}
	_ = syscall.Close(d.fd)
}

// lowPriority makes the calling thread yield to the radio side.
func lowPriority() {
	runtime.LockOSThread()
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, syscall.Gettid(), 10)
}
