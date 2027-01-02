# Credits and Third-Party Notices

MonsDVM exists because of work the amateur radio community published first. This file records whose
code, data, tools and services it uses, and under which licences.

Last checked against upstream: 2026-12-31.

## 1. Code ported into MonsDVM

Parts of MonsDVM are Go translations of GPL-licensed C++. The Go modules it imports are in section 2.

### MMDVMHost (G4KLX)

<https://github.com/g4klx/MMDVMHost>, GPL-2.0. Compared at commit `c0fde1d`.

| MonsDVM file | Derived from |
|---|---|
| `internal/dmr/fec.go` | `Hamming`, `Golay2087`, `Golay24128`, `QR1676`, `BPTC19696`, `RS129`, `AMBEFEC` |
| `internal/dmr/framing.go` | `DMRSlotType`, `DMRLC`, `DMRFullLC`, `DMRShortLC`, `DMREMB`, `DMREmbeddedData`, `DMRTA`, `DMRCSBK`, `DMRDataHeader`, `Sync` |
| `internal/dmr/crc.go` | `CRC` |
| `internal/dmr/slot.go`, `controller.go` | `DMRSlot`, `DMRControl` |
| `internal/dmr/defines.go` | `DMRDefines.h`, `Defines.h` |
| `internal/modem/modem.go`, `protocol.go` | `Modem`, `Defines.h`, `DMRDefines.h` |
| `internal/modem/serial_linux.go` | `UARTController` |
| `internal/modem/modes.go` | `Modem` |
| `internal/engine/arbiter.go` | `MMDVMHost` (which mode has the modem) |
| `internal/dstar/handler.go` | `DStarControl`, `DStarNetwork` |
| `internal/dstar/frame.go` | `DStarDefines.h`, `DStarHeader`, `DStarSlowData`, `CRC`, `AMBEFEC` |
| `internal/ysf/fec.go` | `YSFConvolution`, `Golay24128`, `CRC`, `Hamming`, `AMBEFEC` |
| `internal/ysf/frame.go`, `control.go` | `YSFPayload`, `YSFFICH`, `YSFDefines.h`, `Sync`, `YSFControl`, `YSFNetwork` |
| `internal/p25/control.go`, `data.go` | `P25Control`, `P25Data`, `P25LowSpeedData`, `P25NID` |
| `internal/p25/audio.go`, `trellis.go` | `P25Audio`, `AMBEFEC`, `P25Trellis` |
| `internal/p25/defines.go`, `client.go` | `P25Defines.h`, `P25Utils`, `Sync`, `P25Network` |
| `internal/p25/fec.go` | `Hamming` (10,6,3) only; the BCH and Reed-Solomon codes are MonsDVM's own |
| `internal/nxdn/codec.go` | `NXDNDefines.h`, `NXDNCRC`, `NXDNConvolution`, `NXDNLICH`, `NXDNSACCH`, `NXDNFACCH1`, `NXDNUDCH`, `NXDNLayer3`, `NXDNControl`, `Sync` |
| `internal/nxdn/audio.go`, `control.go` | `NXDNAudio`, `AMBEFEC`, `NXDNControl` |
| `internal/pocsag/encode.go`, `pocsag.go` | `POCSAGControl`, `POCSAGDefines.h` |
| `internal/m17/fec.go`, `control.go` (commit `994bff7`, the last with M17) | `M17Convolution`, `M17CRC`, `M17Utils`, `M17LSF`, `M17Defines.h`, `M17Control`, `M17Network` |

### DMRGateway (G4KLX)

<https://github.com/g4klx/DMRGateway>, GPL-2.0. Compared at commit `4513514`.

| MonsDVM file | Derived from |
|---|---|
| `internal/network/dmrfec.go` | The DMR codecs listed above, plus `Rewrite` and `DMRGateway::writeXLXLink` |
| `internal/network/rewrite.go` | `RewriteTG`, `RewritePC`, `RewriteType`, `RewriteSrc`, `PassAllTG`, `PassAllPC`, `DMRGateway` |
| `internal/network/gateway.go` | `DMRGateway` |
| `internal/network/protocol.go`, `client.go` | `DMRNetwork`, `DMRGateway` |

### Gateways of the other digital modes

All GPL-2.0 or later.

| MonsDVM file | Derived from |
|---|---|
| `internal/ysf/network.go`, `wiresx.go`, `control.go`, `frame.go` | [YSFClients](https://github.com/g4klx/YSFClients) `846176d`: `YSFGateway`, `YSFNetwork`, `FCSNetwork`, `YSFReflectors`, `WiresX`, `YSFPayload`, `YSFFICH` |
| `internal/p25/client.go` | [P25Clients](https://github.com/g4klx/P25Clients) `b7f7ff6`: `P25Gateway`, `P25Network` |
| `internal/nxdn/gateway.go` | [NXDNClients](https://github.com/g4klx/NXDNClients) `3add53b`: `NXDNGateway`, `NXDNNetwork`, `IcomNetwork`, `Reflectors` |
| `internal/m17/m17.go` | [M17Gateway](https://github.com/g4klx/M17Gateway) `c72b989`: `M17Gateway`, `M17Network`, `Reflectors`, `Echo` |
| `internal/pocsag/dapnet.go`, `pocsag.go` | [DAPNETGateway](https://github.com/g4klx/DAPNETGateway) `d4ecd40`: `DAPNETNetwork`, `DAPNETGateway`, `POCSAGMessage` |
| `internal/dstar/handler.go`, `frame.go` | [DStarGateway](https://github.com/F4FXL/DStarGateway) `ba7af1c`: `RepeaterHandler`, `EchoUnit`, `AudioUnit`, `TextCollector` |
| `internal/dstar/protocol.go` | DStarGateway: `HeaderData`, `AMBEData`, `ConnectData`, `PollData`, `DPlus`/`DExtra`/`DCSProtocolHandler` |
| `internal/dstar/link.go`, `auth.go` | DStarGateway: `RepeaterHandler`, `DPlusHandler`, `DExtraHandler`, `DCSHandler`, `DPlusAuthenticator` |

The `testdata` directories of these packages hold output recorded from the upstream programs.

### MMDVM_HS (CA6JAU)

<https://github.com/juribeparada/MMDVM_HS>, GPL-2.0 or later. Compared at commit `3a3a60d`.

| MonsDVM file | Derived from |
|---|---|
| `internal/calibrate/tone.go` | `CalDMR` (voice data of the 1031 Hz test tone) |

### Authors

As named in the upstream files listed above:

- Jonathan Naylor, G4KLX (principal author of these projects)
- Ian Wraith (BPTC 196/96, Full LC, data header)
- Robert H. Morelos-Zaragoza (Golay 24,12,8)
- Mathias Weyland, HB9FRV (AMBE FEC)
- Shawn Chain, BG5HHP (Talker Alias)
- Patrick Maier, DK5MP (CSBK)
- Adrian Musceac, YO8RZZ (DMR slot, CSBK, data header, modem, network)
- Thomas Sailor, HB9JNX (serial port)
- Bryan Biedenkapp, N2PLL (P25)
- Thomas A. Early, N7TAE, and Geoffrey Merck, F4FXL / KC3FRA (D-Star gateway)

Each ported file carries the upstream copyright lines in its header.

### What the licence means

- MonsDVM as a whole is licensed under GPL-2.0-only. See [`LICENSE`](LICENSE).
- Most upstream files are GPL "version 2 or later". `DMRSlot.cpp`, `DMRControl.cpp`, `DMRTA.cpp`,
  `DStarControl.cpp`, `YSFControl.cpp`, `YSFPayload.cpp`, `P25Trellis.cpp`, `NXDNControl.cpp`, `POCSAGControl.cpp` and `M17Control.cpp`
  are **version 2 only**.
- Anyone given a MonsDVM binary must therefore be able to get its full source under GPL-2.0.
- GPL-3.0-only code cannot be combined with it.
- `Golay24128.cpp` has copyright lines but no licence statement of its own. MonsDVM relies on the
  licence of the MMDVMHost repository for it.
- `BCH.cpp` of MMDVMHost is for non-commercial use only, which the GPL does not allow. It was not
  ported: `internal/p25/fec.go` is written from the definition of the code.

Full text: [`LICENSES/GPL-2.0.txt`](LICENSES/GPL-2.0.txt).

## 2. Compiled into the binary

| Component | Licence |
|---|---|
| Go standard library and runtime, © The Go Authors, <https://go.dev> | BSD-3-Clause, [`LICENSES/Go-BSD-3-Clause.txt`](LICENSES/Go-BSD-3-Clause.txt) |
| [Go fonts](https://go.dev/blog/go-fonts) (`internal/screen/fonts`), © 2016 Bigelow & Holmes Inc. | BSD-3-Clause, [`LICENSES/Go-Fonts-BSD-3-Clause.txt`](LICENSES/Go-Fonts-BSD-3-Clause.txt) |
| [flag-icons](https://github.com/lipis/flag-icons) 7.10.0 (`internal/screen/flags`), © 2013 Panayiotis Lipiridis. The two-letter 4x3 SVG flags converted to 64×48 PNG; `ac.png` is its `sh-ac` | MIT, [`LICENSES/flag-icons-MIT.txt`](LICENSES/flag-icons-MIT.txt) |

Go modules, needed for MQTT (telemetry and remote management):

| Module | Licence |
|---|---|
| [Eclipse Paho MQTT Go client](https://github.com/eclipse/paho.mqtt.golang) 1.5.2, © the Eclipse Paho contributors | EPL-2.0 or EDL-1.0 (BSD-3-Clause). MonsDVM uses it under EDL-1.0, which is compatible with GPL-2.0: [`LICENSES/Paho-MQTT-EDL-1.0.txt`](LICENSES/Paho-MQTT-EDL-1.0.txt) |
| [Gorilla WebSocket](https://github.com/gorilla/websocket) 1.5.3, © 2013 The Gorilla WebSocket Authors (part of Paho, for `wss://` servers) | BSD-2-Clause, [`LICENSES/gorilla-websocket-BSD-2-Clause.txt`](LICENSES/gorilla-websocket-BSD-2-Clause.txt) |
| [golang.org/x/net](https://pkg.go.dev/golang.org/x/net) 0.55.0 and [golang.org/x/sync](https://pkg.go.dev/golang.org/x/sync) 0.19.0, © The Go Authors | BSD-3-Clause, [`LICENSES/Go-BSD-3-Clause.txt`](LICENSES/Go-BSD-3-Clause.txt) |

The web interface uses no third-party JavaScript, CSS, fonts or images.

The OLED font (`internal/display/font.go`) is a 5x7 ASCII bitmap in the common hobbyist style. Its
source was not recorded. It is not a copy of Adafruit GFX's `glcdfont.c`: 54 of 95 glyphs match.

## 3. References, with no code copied

- **WPSD** by Chip Cuccio, W0CHP: <https://w0chp.radio/wpsd-project/>. Used as a functional
  reference. MonsDVM reads WPSD's configuration and talkgroup file formats, uses the same hardware
  IDs so configurations can be imported, and follows its approach of retrying a flash with the GPIO
  polarity swapped.
- **Pi-Star**, which WPSD began as a fork of, and whose configuration layout it shares.
- **MMDVM** by Jonathan Naylor, G4KLX: <https://github.com/g4klx/MMDVM>. Modem serial protocol.
- **MMDVMCal** by Jonathan Naylor, G4KLX, Andy Uribe, CA6JAU, and Bryan Biedenkapp, N2PLL:
  <https://github.com/g4klx/MMDVMCal>. The idea of measuring the error rate while the offset changes.
- **MMDVM_HS** by Andy Uribe, CA6JAU, and contributors: <https://github.com/juribeparada/MMDVM_HS>.
  Hotspot firmware behaviour and the `stm32flash` GPIO sequence. MonsDVM does not include firmware.
- **Linux DRM/KMS** user interface (`include/uapi/drm/drm_mode.h`): structure layouts and ioctl numbers
  for the HDMI monitor output. The Go code was written for MonsDVM.
- **ETSI TS 102 361**: DMR air interface standard.

WPSD was compared on 2026-12-29: WebCode (`9e54b3e`), Scripts (`feb2598`) and Helpers (`5c118ed`). The
overlap was hardware IDs, two product names, file paths, API addresses and generic HTML/CSS.

## 4. External programs

MonsDVM runs these as separate programs. They are not linked into it.

| Program | Used for | Licence |
|---|---|---|
| [stm32flash](https://sourceforge.net/p/stm32flash/wiki/Home/) | Modem firmware flashing; Alpine's package is on the SD card image | GPL-2.0-or-later |
| [wpa_supplicant / wpa_cli](https://w1.fi/wpa_supplicant/) | Wi-Fi and setup access point | BSD-3-Clause |
| [iw](https://wireless.docs.kernel.org/en/latest/en/users/documentation/iw.html) | Wi-Fi status and scanning | ISC |

It also calls standard Alpine system tools (such as `mount`, `lbu` and `reboot`) from BusyBox and
`alpine-conf`, which are covered in the next section.

## 5. SD card image

`alpine/build-sd-image.sh` unpacks the official Alpine Linux Raspberry Pi release and adds MonsDVM.
Main components, with licences as declared by Alpine 3.25:

| Component | Licence |
|---|---|
| [Alpine Linux](https://alpinelinux.org/) base and configuration | MIT, GPL-2.0-only |
| [Linux kernel for Raspberry Pi](https://github.com/raspberrypi/linux) | GPL-2.0-only |
| [Raspberry Pi boot firmware](https://github.com/raspberrypi/rpi-firmware) | Custom (Broadcom / Raspberry Pi) |
| [BusyBox](https://busybox.net/) | GPL-2.0-only |
| [apk-tools](https://gitlab.alpinelinux.org/alpine/apk-tools) | GPL-2.0-only |
| [musl](https://musl.libc.org/) | MIT |
| [OpenRC](https://github.com/OpenRC/openrc) | BSD-2-Clause |
| [OpenSSH](https://www.openssh.com/portable.html) | SSH-OpenSSH |
| [chrony](https://chrony-project.org/) | GPL-2.0-or-later |
| [dhcpcd](https://roy.marples.name/projects/dhcpcd) | BSD-2-Clause |
| [i2c-tools](https://i2c.wiki.kernel.org/index.php/I2C_Tools) (installed on the device) | GPL-2.0-or-later AND LGPL-2.1-or-later |

The complete package list and licences are in `apks/armhf/APKINDEX.tar.gz` on the card. Anyone who
publishes an image must also meet the source-offer terms of the GPL packages in it.

## 6. Data and network services

| Service | Used for |
|---|---|
| [RadioID.net](https://radioid.net/) | DMR ID, callsign, name and country lookup |
| [BrandMeister](https://brandmeister.network/) | DMR network, API v2, talkgroup names, server list (a copy of 2026-12-31 is built in) |
| [FreeSTAR SystemX](https://freestar.network/systemx-dmr/) | DMR network, server names built in |
| [TGIF Network](https://tgif.network/) | DMR network, sessions, talkgroup names, [Static Talkgroups API](https://tgif.network/api_helper.php) |
| [FreeDMR](https://www.freedmr.uk/) | DMR network, talkgroup names, hotspot server name |
| MonsDVM update server (address set at build time) | Signed new versions. Receives nothing about the hotspot |
| [GitHub](https://github.com/kp4rx/MonsDVM-system) | System updates, unmodified files of Alpine Linux. Sees the IP address of a hotspot that downloads |
| [IANA time zone database](https://www.iana.org/time-zones) | Time zones for automatic updates, built in through Go's `time/tzdata` (public domain) |
| [QRZ.com](https://www.qrz.com/) | Callsign links only |
| MonsDVM console (the same address) | The lists below, all from their operators. Receives nothing about the hotspot but the version |
| [DVRef](https://dvref.com/) | YSF, P25, NXDN and M17 reflector lists. Reflector data provided by DVRef — https://dvref.com/, [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/). Shortened by MonsDVM: only number, name, description, country and address. A copy of 2026-12-31 is built in (`internal/hosts/data`) |
| [XLX registry](http://xlxapi.rlx.lu/) | XLX, DCS and XRF reflector lists; the XLX list of 2026-12-31 is built in |
| [YSFClients](https://github.com/g4klx/YSFClients) `FCSRooms.txt` (GPL-2.0) | FCS room list; a copy of 2026-12-31 is built in |
| [DStarGateway](https://github.com/F4FXL/DStarGateway) host list | REF, XRF and DCS host names, built in |
| D-Star trust server `auth.dstargateway.org` | Login for REF reflectors. Receives the station's callsign |
| [DAPNET](https://hampager.de/) | Pager messages |

These names belong to their owners, and MonsDVM is not affiliated with them. The RadioID database is
downloaded by the user and is not in this repository. Its redistribution terms were not confirmed, so
check them before publishing an image that contains `DMRIds.dat`.
