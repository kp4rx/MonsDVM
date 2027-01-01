# MonsDVM

**MonsDVM** is a single, static Go binary without runtime dependencies, built for **Alpine Linux on Raspberry Pi Zero W (`armv6l`)** that replaces the entire WPSD / Pi-Star DMR stack (`MMDVMHost` + `DMRGateway` + `nginx` + `php-fpm` + `WPSD-Dashboard` + `pistar-watchdog`) in one ~11 MB static executable using ~15–20 MB RAM.

- **Download and instructions:** [monsdvm.kp4rx.com](https://monsdvm.kp4rx.com)
- **Status:** in development, so expect a few faults. Please report them as an [issue](https://github.com/kp4rx/MonsDVM/issues), or write to ramon@kp4rx.com. Do not post passwords, tokens or your pairing code.
- **Hardware:** most MMDVM_HS boards, simplex and duplex (developed with the LoneStar Dual MMDVM Hat), an I2C OLED (SSD1306 or SH1106) and a monitor on HDMI are optional. Transmitting needs an amateur radio licence.
- **Licence:** GPL-2.0-only; see [CREDITS.md](CREDITS.md) for the projects it builds on.

---

## Features

- **Direct MMDVM Hardware Control (`internal/modem`)**
  - Pure-Go Linux `termios` UART driver (`/dev/ttyAMA0`, 115200 8N1)
  - Full MMDVM v1 (`0xE0` sync) protocol: `GET_VERSION`, `SET_FREQ`, `SET_CONFIG`, `SET_MODE`, `GET_STATUS` flow control, `DMR_DATA1/2`, `DMR_LOST1/2`, `DMR_SHORTLC`, `DMR_START`, `DMR_ABORT`
- **Full Duplex DMR RF & FEC Engine (`internal/dmr`)**
  - Simultaneous Slot 1 & Slot 2 state machines, Duplex BS activation & CACH Short LC
  - Complete ETSI TS 102 361 FEC: BPTC(196,96), Golay(20,8), Golay(24,12), QR(16,7,6), RS(12,9), Hamming, CRC-CCITT16, AMBE BER measurement
  - Talker Alias decoding (7-bit, ISO-8859-1, UTF-8, UTF-16), Late Entry, ColorCode & SelfOnly filtering, RSSI interpolation
- **Built-in Multi-Network DMR Gateway (`internal/network`)**
  - Native DMR Homebrew UDP protocol (`RPTL`, `RPTK` SHA-256, 302-byte `RPTC`, `RPTO`, `RPTPING`/`MSTPONG`, 55-byte `DMRD`, `RPTCL`)
  - Simultaneous connections to BrandMeister, TGIF, FreeDMR, SystemX, HBLink, etc.
  - Choose the prefix to dial for each network; the rewrite rules are written for you
  - Full DMRGateway rewrite engine (`TGRewrite`, `PCRewrite`, `TypeRewrite`, `SrcRewrite`, `PassAllTG`, `PassAllPC`) including 33-byte payload LC rewriting and one-click TG 4000 Unlink
- **Direct I2C OLED Driver (`internal/display`)**
  - Pure-Go Linux `i2c-dev` (`/dev/i2c-1`, `0x3C`) for **SSD1306 (Type 3, 0.96")** and **SH1106 (Type 6, 1.3")**
  - 180° rotation (`Rotate`), invert, contrast, marquee scrolling, anti-burn-in logo screensaver, and dirty-frame write suppression
- **Embedded Offline Web Dashboard (`internal/web`)**
  - Served directly from the binary via `embed.FS` (no nginx, no PHP, no external CDNs)
  - Live Server-Sent Events (SSE), TS1/TS2 live cards, Last Heard table, Network controls + Unlink buttons, full Config & Rewrite editor, live log stream, RadioID `DMRIds.dat` updater, and system power actions
- **Profiles**
  - Several complete configurations (e.g. home, mobile, field day) that can be switched from the dashboard without a reboot. A new profile takes callsign, DMR ID, frequencies, hardware and display settings from the default one, or is a full copy of another
  - With more than one profile, the name of the active one is shown on the web pages, the OLED and the HDMI screen. Login, Wi-Fi, firmware flasher, telemetry, remote management and update settings are shared by all profiles
- **BrandMeister API v2 & TGIF Self-Care (`internal/brandmeister`, `internal/tgif`)**
  - Live BrandMeister static/dynamic talkgroups, link/drop static TG, drop dynamic TGs, drop active QSO, persistent favorite talkgroups, and auto-import of `/etc/bmapi.key`
  - Live TGIF active TS1/TS2 talkgroups, link/unlink (TG 4000) directly from the dashboard
  - Static TGIF talkgroups, with a token from "Static TG API Tokens" in your TGIF account. It is made for the exact ID of one hotspot
- **First setup with your phone (`internal/web/setup.go`, `internal/wifi`)**
  - Without a known Wi-Fi, the hotspot opens its own one, `MonsDVM-Setup`, with a setup page that opens by itself. The OLED and a monitor on HDMI show what to do, with a QR code that joins the Wi-Fi
  - A short page asks for callsign, DMR ID, board and frequency. Until then the transmitter and all networks stay off
- **Wi-Fi Manager (`internal/wifi`)**
  - Alpine/Linux `wpa_supplicant` & `wpa_cli`/`iw` status, nearby AP scanner, saved network management, connect, and regulatory country setting
- **STM32 Modem Firmware Flasher (`internal/flasher`)**
  - Wraps `stm32flash` with WPSD's GPIO 20/21 BOOT0/NRST bootloader sequence, automatic swapped-polarity fallback, gpiochip base offset auto-detection, `.bin`/`.hex` validation, safe MMDVM pause/restart, and live SSE progress streaming
- **Calibration with your radio (`internal/calibrate`)**
  - A guided dialog finds the receive offset by itself while you hold the talk button, and with it the transmit offset, which a test tone confirms. With a duplex hotspot, the radio is set to simplex (talkaround) meanwhile
- **Morse beacon**, off by default
  - The callsign in Morse code for FM radios after 10 minutes without a call, and every 10 minutes from then on; a call in any mode ends it; 18 words per minute
- **Read-Only SD Card & RAM-Only Logging (`internal/persist`, `alpine/`)**
  - Boots with `/media/mmcblk0p1` mounted `ro` and `/var/log` + BusyBox `syslogd -C256` strictly in RAM `tmpfs` (zero SD card wear during normal operation)
  - Saving config, Wi-Fi networks, or favorites briefly unlocks `rw`, packs the files with `lbu package`, replaces the old archive only when the new one is complete on the card (a power cut does not lose the settings), syncs, and unconditionally relocks `ro`
- **Remote Management, off by default (`internal/remote`)**
  - Manage the hotspot from a remote console through an MQTT server, end to end encrypted with a pairing code. It cannot change the login, Wi-Fi or modem firmware ([`docs/remote-protocol.md`](docs/remote-protocol.md))
- **Telemetry with opt-out (`internal/telemetry`)**
  - Callsign, version, hardware and counters; never your DMR ID, location or frequencies. The settings show exactly what is sent ([`docs/telemetry.md`](docs/telemetry.md))
- **Software Updates (`internal/update`)**
  - Shows a new version when the console announces it, without asking regularly. Install it from the dashboard, or automatically at a day and time you choose. Releases are signed, and a version that does not work is replaced by the previous one ([`docs/updates.md`](docs/updates.md))
- **Least Privilege (`internal/rootpart`)**
  - The radio, web and network code runs without root rights. A small separate process does the few jobs that need them and checks each request ([`docs/security.md`](docs/security.md))
- **WPSD Drop-in Migration**
  - Directly import your existing `/etc/mmdvmhost`, `/etc/dmrgateway`, and `/etc/bmapi.key` INI files!

---

## Quick Start

### 1. Build for Raspberry Pi Zero W (Alpine Linux `armv6l`)

```bash
make build-rpi0
# Output: dist/monsdvm-linux-armv6 (100% static ELF, zero libc deps)
# With built-in servers for telemetry, remote management and updates:
make build-rpi0 MQTT_SERVER=wss://telemetry.kp4rx.com UPDATE_SERVER=https://console.kp4rx.com
```

### 2. Import Your Existing WPSD Config

```bash
./monsdvm \
  -import-mmdvm /etc/mmdvmhost \
  -import-dmrgw /etc/dmrgateway \
  -write-config /etc/monsdvm/monsdvm.json
```

Or run directly against WPSD INI files:

```bash
./monsdvm -import-mmdvm /etc/mmdvmhost -import-dmrgw /etc/dmrgateway -listen :8080
```

### 3. Test Locally on macOS / Linux (Virtual Modem)

```bash
make build
./dist/monsdvm -config configs/monsdvm.example.json -mock-modem -no-oled -listen :8080
# Open http://localhost:8080
```

### 4. Deploy to Alpine Linux on Raspberry Pi Zero W

See [`alpine/`](alpine/):
- [`alpine/usercfg.txt`](alpine/usercfg.txt) — Enables I2C (`dtparam=i2c_arm=on`) and dedicates PL011 UART (`/dev/ttyAMA0`) to the MMDVM hat (`enable_uart=1`, `dtoverlay=miniuart-bt`).
- [`alpine/cmdline.txt`](alpine/cmdline.txt) — Removes serial console from `ttyAMA0`.
- [`alpine/init.d/monsdvm`](alpine/init.d/monsdvm) — OpenRC service script with elevated scheduling priority (`nice=-5`).
- [`alpine/build-sd-image.sh`](alpine/build-sd-image.sh) — Builds a diskless Alpine SD card folder (`apkovl` overlay running in RAM, immune to SD card corruption on power loss). It has no personal settings, which the build checks (`cmd/checkimage`):

```bash
MQTT_SERVER=wss://telemetry.kp4rx.com UPDATE_SERVER=https://console.kp4rx.com \
  ./alpine/build-sd-image.sh alpine-rpi-3.25.1-armhf.tar.gz dist/sdcard
```

For your own hotspot, `PERSONAL=1` allows `MONSDVM_CONFIG`, `WIFI_SSID` with `WIFI_PSK` and more, see the script. Never share such an image.

To write a finished image (`.img`) to a card, use any of these. The compressed `.img.xz` also works in balenaEtcher and Raspberry Pi Imager.

- **balenaEtcher**: Flash from file, choose the card, Flash.
- **Raspberry Pi Imager**: Choose OS → Use custom. Answer **No** when it offers to apply OS customisation settings: those are only for Raspberry Pi OS.
- **dd** on Linux: `sudo dd if=monsdvm.img of=/dev/sdX bs=4M conv=fsync`, on a Mac `diskutil unmountDisk /dev/diskN` and then `sudo dd if=monsdvm.img of=/dev/rdiskN bs=4m`. Check the name of the card first (`lsblk` or `diskutil list`): dd overwrites whatever you name.

### 5. First start

1. Put the card into the hotspot and switch it on. After one to two minutes, the Wi-Fi `MonsDVM-Setup` appears. It has no password.
2. Join it with your phone, by hand or with the QR code on the OLED or monitor. The setup page opens; if not, open `http://192.168.50.1/portal`. Choose your home Wi-Fi.
3. Connect the phone to your home Wi-Fi again and open `http://monsdvm.local`, or the address on the display. Choose a password, then enter callsign, DMR ID (and, for a second hotspot, a hotspot ID of its own: your DMR ID plus two digits such as 02), a name for the hotspot, board and frequency. With the name `shack`, its address is `http://shack.local`.

Without a phone: fill in `wifi-example.txt` on the card and save it as `wifi.txt`. The hotspot takes over the Wi-Fi and deletes the file.

SSH is off, and there is no default password. To use it, put your public key into `ssh-key.txt` on the card and restart; user `root`. Delete the file to turn SSH off again.

---

## Testing

```bash
make vet
make test-race
```

---

## License

Copyright (C) 2026 The MonsDVM authors

MonsDVM is free software; you can redistribute it and/or modify it under the terms of the GNU General Public License, version 2 only, as published by the Free Software Foundation (`SPDX-License-Identifier: GPL-2.0-only`). It is distributed WITHOUT ANY WARRANTY; without even the implied warranty of MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See [`LICENSE`](LICENSE).

Ported files also carry the copyright notices of their original authors.

## Credits

MonsDVM's DMR, modem and gateway code is ported in part from [MMDVMHost](https://github.com/g4klx/MMDVMHost) and [DMRGateway](https://github.com/g4klx/DMRGateway) by Jonathan Naylor, G4KLX, and contributors (GPL-2.0). WPSD by W0CHP was used as a functional reference; none of its code is included.

See [`CREDITS.md`](CREDITS.md) for all authors, licences, tools and data sources.
