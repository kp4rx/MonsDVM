# MonsDVM — Project Memory & Engineering Guide

## 1. Project Goal & Architecture
**MonsDVM** is a single, statically linked Go binary without runtime dependencies (`CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6`) targeting **Alpine Linux 3.25+ (`armhf`) on Raspberry Pi Zero W (`armv6l`, 512 MB RAM)**. It is an opinionated way to run a hotspot, not a replacement for WPSD or Pi-Star (user decision: public texts must not present it as one). It does the work of several programs (`MMDVMHost`, `DMRGateway`, `nginx`, `php-fpm`, `WPSD-Dashboard`, `hostapd`, `dnsmasq`, `pistar-watchdog`) in one ~10.7 MB static executable using about 30–40 MB RAM (`docs/memory.md`).

### Core Design Constraints
- **One external Go dependency**: `github.com/eclipse/paho.mqtt.golang` (MQTT, used under its EDL-1.0 licence) and what it needs. Everything else is Go stdlib + Linux syscalls. Do not add others without asking.
- **Offline, zero-CDN Web UI**: HTML/CSS/JS embedded via `embed.FS` in `internal/web/static/`.
- **Read-only SD Card protection**: Boots Alpine in diskless RAM mode with `/media/mmcblk0p1` mounted `ro`, `/var/log` and `/tmp` in `tmpfs`, and BusyBox `syslogd -t -C256`. Writes briefly `mount -o remount,rw`, commit through `internal/persist`, `sync`, and unconditionally `mount -o remount,ro`.
- **License**: MonsDVM is GPL-2.0-only (`LICENSE`). Only add code under compatible terms; GPL-3.0-only and Apache-2.0 code are not compatible. `BCH.cpp` of MMDVMHost is non-commercial only: do not port it.
- **Provenance**: `internal/dmr`, `internal/modem` and `internal/network` contain Go ports of G4KLX MMDVMHost/DMRGateway (GPL-2.0, some files version 2 only). Keep the copyright headers. Never copy WPSD code; use it as a functional reference only (its WebCode is GPL-3.0). Record any new third-party code, data, tool or service in `CREDITS.md`.
- **Login**: `internal/web/auth.go` blocks every route except its `publicPaths` list (home page and its trimmed live data). Without a password set, everything else leads to "choose a password". `web.password` is stored as a PBKDF2 hash; a plain-text value typed into `monsdvm.json` also works (forgotten password).
- **Security**: No credentials, API keys, Wi-Fi passwords, or personal configs committed to source (`dist/`, `*.img`, `monsdvm.json`, `wpa_supplicant.conf`, `bmapi.key` are gitignored).

---

## 2. Package Map

| Package | Responsibility |
|---|---|
| `cmd/monsdvm` | Single CLI entrypoint (`-config`, `-import-mmdvm`, `-import-dmrgw`, `-import-bmapi`, `-write-config`, `-listen`, `-mock-modem`, `-no-oled`, `-version`, `SIGHUP` reload). |
| `internal/hostname` | The hotspot name: rules and change of `/etc/hostname`, `/etc/hosts` and the kernel. Set in the first setup and Settings → General; a job of the root part. Not in the configuration, not for consoles. |
| `internal/qr`, `internal/mdns` | QR code encoder (versions 1–9, byte mode) for the displays; answers for `monsdvm.local` in the local network. |
| `cmd/checkimage` | Writes the clean configuration of a distributable image (`config.ForImage`) and refuses images with anything personal or any file that is not on its list. |
| `internal/config` | Unified JSON config + WPSD `/etc/mmdvmhost` & `/etc/dmrgateway` INI importer. `SlotList` custom JSON type marshals `[1,2]` and accepts legacy base64 `"AQI="`. `profiles.go`: the active profile is the main file, the others are complete files `profiles/<id>.json` next to it (no index); `device.go`: `KeepDevice` is what profiles share (login, Wi-Fi, flasher, telemetry, remote management, updates); `update.go`: update settings and embedded time zones; `setup.go`: what the first setup asks for, `SetupNeeded`. |
| `internal/model` | Shared domain structs (`DMRFrame`, `SlotActivity` with `SrcCountry`/`DstName`, `LastHeardEntry`, `ModemStatus` with `Slot1`/`Slot2`, `NetworkStatus`, `SystemStatus`, `EventBus`). |
| `internal/modem` | Pure-Go Linux `termios` UART driver, MMDVM v1/v2 serial protocol, auto-`ModeDMR` before `WriteDMRStart(true)` (Duplex) and TX/RX (Simplex), `ProbePort`/`DetectModems`, satellite-band NAK diagnostics. |
| `internal/dmr` | Full Duplex TS1/TS2 + Simplex DMR RF/Net controller, ETSI TS 102 361 FEC, Talker Alias (7-bit/ISO-8/UTF-8/UTF-16), Duplex BS wakeup on TS1 & TS2, Simplex TS1 hardware bridging (`DATA2` → `slots[0]`), `RefreshNames()` async startup backfill. |
| `internal/mode` | Contract between the engine and the digital modes other than DMR (`Handler`, `Deps`, `Call`, `Reflector`). |
| `internal/dstar`, `ysf`, `p25`, `nxdn`, `m17`, `pocsag` | One package per mode: radio side, FEC and the link to the reflector (DPlus/DExtra/DCS/XLX, YSF/FCS + Wires-X, DAPNET). Registered in `internal/engine/handlers.go`. All off by default (`modes` in the config). Tests compare with recorded output of the compiled G4KLX programs. |
| `internal/hosts` | Lists of reflectors and DMR servers for the drop-downs. They come only from the console (`GET /lists/<name>.json` at `update.server`, `docs/remote-protocol.md`), never from their operators: DVRef keeps hotspots out with a browser check. Asked once a week for the modes and networks in use, with an ETag; a bad answer never replaces a good list. Copies of all lists are in `data/` in the console's format, so a new or offline hotspot has choices; a list is read into memory only when it is needed. `modes.hosts` holds the user's own entries. `credits.go`: DVRef's license wants its credit shown. `dmr.go`: which DMR network a server belongs to, and the built-in servers of TGIF, SystemX and FreeDMR. |
| `internal/network` | DMR Homebrew UDP (`RPTL`, `RPTK`, 302-byte `RPTC` with `YYYYMMDD` `SoftwareID`, `RPTO`, `RPTPING`/`MSTPONG`, 55-byte `DMRD`), full DMRGateway rewrite engine (`TGRewrite`, `PCRewrite`, `TypeRewrite`, `SrcRewrite`, `PassAllTG`, `PassAllPC`), 60ms-paced 7-frame DMRD control kerchunk (`SendDynamicTG`/`SendUnlink`), 9-digit ESSID `subscriberID()` stripping. |
| `internal/dmrid` | Arena-packed 20-byte/entry lookup for 320k+ full RadioID `user.csv` rows, including the registered place (`Place`), each place stored once, configurable `dmr.dmr_id_url`, full 190-country RadioID name → ISO-3166-1 alpha-2 map + ITU E.212 DMR MCC fallback (`country.go`). |
| `internal/tglist` | Per-network talkgroup directory manager in RAM (`BrandMeister`, `TGIF`, `FreeDMR`, plus custom `tg_list_url`), rewrite-prefix-aware resolution (e.g., TGIF `5047505` → `47505`), `WithoutPrefix` gives the number to display for networks with `hide_prefix` (display only: `dst_id` keeps the dialed number, `dst_shown` is added), 30s TLS handshake timeout + retry backoff; `cache.go` keeps the lists on the SD card (`talkgroups.json.gz`) so that a start downloads nothing. |
| `internal/calibrate` | Finds `rx_offset` and `tx_offset` with a DMR radio (Settings → Radio): receive by moving the receiver until the error rate rises; transmit is the same (one chip and clock; do not measure it by ear, radios follow by more than 2 kHz), confirmed with a 1031 Hz tone. Holds the modem (`holdPort`) meanwhile; ends itself 30 s after the page is gone. `sim.go` is a simulated board and radio for tests and `-mock-modem`. `internal/engine/morse.go` sends the callsign in Morse code (`beacon.enable`, off by default): after 10 minutes without activity in any mode, then every 10 minutes (user decision, no other setting). |
| `internal/rssi` | Piecewise-linear `RSSI.dat` interpolator + `MMDVM_HS` default table. |
| `internal/display` | Pure-Go `/dev/i2c-1` SSD1306 (Type 3) & SH1106 (Type 6) OLED driver. Anti-burn-in screensaver with profile, `RX`/`TX`, `CC`, `DUP`/`SIM`, and IP taking turns with the enabled modes; spacious single-active-TS TX/RX screen (2× hero callsign, name, TG + metrics, TG name) alternating every 3s when both slots are active simultaneously; `Snapshot()` for tests. The web copy of it was removed in 1.0 and is kept in `docs/attic/virtual-oled`. |
| `internal/screen` | Home page on an HDMI monitor through DRM/KMS (`/dev/dri`), without a desktop: own TrueType renderer + embedded Go fonts and country flags (`flags/*.png`), talker details (place, ID, alias), last talker dimmed for 15 s after a call (`model.LastTalkerShown`, the only place for all displays; web pages get the rest as `show_sec`, since clocks differ), dimmed drifting screensaver after `screen.screensaver_minutes` without calls (`saver.go`), saving only `screen.*` does not restart the radio, system stats at the bottom (Wi-Fi setup instructions in AP mode), dark or light theme (`screen.theme`, same colors as `app.css`), redraws only changed parts, low-priority thread, hotplug by polling `/sys/class/drm`. Needs `dtoverlay=vc4-kms-v3d` in `usercfg.txt`; without driver or monitor it stays idle. `SCREEN_PNG=<dir> go test ./internal/screen` writes sample pictures. |
| `internal/brandmeister` | BrandMeister API v2 Self-Care (`profile`, link/drop static, drop dynamic, drop QSO, favorites, `/etc/bmapi.key`). Transparently maps user's TS1/TS2 choice to BM's wire `slot=0` on Simplex and calls `dropCallRoute` when dropping static/dynamic TGs so in-progress QSOs stop immediately. |
| `internal/tgif` | TGIF Self-Care client + live UDP gateway fallback + HTTP+DMRD link/unlink. `static.go`: Static Talkgroups API with its own token (`web.tgif_static_token`, for one exact hotspot ID). TGIF forbids polling, so answers stay in memory until the user asks or changes something (`TestStaticIsNotPolled`). |
| `internal/wifi` | Station Wi-Fi manager (`wpa_supplicant.conf`, `wpa_cli`/`iw`) + zero-dependency **Auto-AP Captive Portal** using Alpine's built-in `wpa_supplicant` `mode=2` SoftAP + pure-Go RFC 2131 DHCPv4 (`dhcp.go`, RFC 8910 Option 114) + pure-Go RFC 1035 wildcard DNS (`dns.go`) + background watchdog (`ap.go`). |
| `internal/device` | The hotspot's identity for MQTT servers: ID from the serial number or MAC address, secret in `device.json` (written only when telemetry or remote management is really used), MQTT login and connection options. |
| `internal/telemetry` | Usage statistics, on by default, idle without a server (`docs/telemetry.md`). `Report` lists every field; `TestNothingPersonalIsSent` guards it. |
| `internal/remote` | Remote management through MQTT, off by default: sessions, replay protection, one request at a time. Keeps running while the engine restarts. `internal/securelink` has the encryption and pairing code. `internal/engine/link.go` connects both to the engine. |
| `internal/release`, `cmd/release` | Signed update format with the public key, and the tool that makes the key and the `.mdvm` files. Copied to `monsdvm-remote`. |
| `internal/update` | Software updates (`docs/updates.md`). `Manager` takes announcements (`notice.go`), fetches, schedules, waits for idle timeslots and watches a new version on trial; `System` (interface `Root`) does what needs root rights and verifies the release itself. `internal/engine/update.go` connects it to the engine. |
| `internal/system`, `cmd/system`, `cmd/alpinecheck` | Updates of Alpine (`docs/system-updates.md`): `card.go` writes a signed system to `systems/a` or `b` on the card, starts it on trial with `tryboot` and the watchdog, and changes `config.txt` only after `Confirm`. `internal/update/alpine.go` decides when. The tools pack a release and compare with Alpine. |
| `internal/rootpart` | The split into a small root part and an unprivileged worker (`docs/security.md`): list of jobs and their checks (`rootpart.go`), `server.go`, `client.go`, start (`start_linux.go`). `internal/devfile` opens devices, in the worker through the root part. |
| `internal/mqtttest` | Small MQTT server for tests; not in the program. |
| `internal/flasher` | Wraps `stm32flash` with WPSD GPIO 20/21 BOOT0/NRST sequence, swapped-polarity fallback, Linux `gpiochip*` base offset detection, `.bin`/`.hex` validation, live SSE progress. |
| `internal/hardware` | 53 Pi-Star/WPSD board presets (Simplex & Duplex) + 8 LCD/OLED presets, firmware auto-matching, per-board default LCD with override. |
| `internal/persist` | Detects `alpine-ram-ro` / `root-ro` / `rw`; `WithWrite(fn)` unlocks `remount,rw` before running `fn()`, commits, syncs, and unconditionally relocks `remount,ro`. `commit.go`: `lbu package` into RAM, check, copy to the card, fsync, rename; the archive is always `monsdvm.apkovl.tar.gz`, whatever the host is called (an older name is changed first, so that there is never a second archive); `lbu commit -d` deletes the old archive first, so a power cut loses everything, and is only used for encrypted archives, other media or an `lbu` without `package`. `Exclusive` and `GuardCommit` are for the updater. |
| `internal/sysinfo` | Host telemetry (IP, CPU temp, system RAM, process memory (RSS) MB, loadavg, uptime). |
| `internal/engine` | Coordinates all subsystems; dedicated 5ms real-time RF goroutine isolated from 150ms I2C OLED ticks and disk/network I/O. `arbiter.go` decides which mode has the modem (hang times `rf_hang`/`net_hang`); with only DMR enabled it is not used and the modem stays in DMR mode. `profiles.go`: create, switch, rename and delete profiles. |
| `internal/web` | Embedded SPA + REST + SSE server. `/` = simple home view (minimal header with ham radio tower link, stacked TS cards, Last 10 Heard, `Open Dashboard →` link); `/dashboard` = tabs Dashboard, Self-Care, Settings (Profiles, Station, Radio with the LCD, Modes with DMR and its networks, Wi-Fi, General with HDMI and the Advanced JSON editor in a dialog) and System (Logs, Maintenance with all buttons that update lists, Firmware, Updates, Telemetry & remote), linked as `#tab/section` (`OLD_LOCATIONS` in `app.js` keeps earlier links working); the settings of the DMR ID database are in the Lists card, too; `selfcare.go` keeps the answers of BrandMeister and TGIF for a minute, so that opening Self-Care does not ask them each time (`?fresh=1` does); BrandMeister, TGIF, FreeDMR and SystemX are always listed and can only be turned off, other networks can be removed; rewrite rules are written for the prefix chosen in the network's card (`NetworkPresetsWith`, 0 to 9), single rules are edited only in Advanced, and `config.NetworkPresets()` holds the usual, WPSD-compatible prefixes (BM none, SystemX 4, TGIF 5, FreeDMR 8, other 9); profiles in Settings → Profiles and the drop-down in the page header; pages and displays name the active profile only if there are others (`Engine.countProfiles`; `profiles.go`, `static/profiles.js`; the API is in `docs/remote-protocol.md`); `/portal` = standalone mobile-first Captive Portal Wi-Fi setup page + Apple/Android/Windows/Firefox probe redirects. `withTitle` gives every page the title `MonsDVM v<version> and <CALLSIGN>` (user decision, so the version is public on the home page) and the version it belongs to; `updates.js` reloads a page once when the hotspot runs another version, but never with unsaved input or an open dialog. |
| `alpine/` | Diskless Alpine 3.25.1 `armhf` Raspberry Pi Zero W image builder (`build-sd-image.sh`, `usercfg.txt`, `cmdline.txt`, `init.d/monsdvm`). `fetch-packages.sh` gets the current Alpine packages for it (`ALPINE_APKS`). A copy of an image can be booted for a test without Wi-Fi: `qemu-system-arm -M raspi0` with kernel and initramfs of the card, `bcm2708-rpi-zero.dtb` (not `zero-w`: there Bluetooth has the serial port and the boot has no console) and `initcall_blacklist=bcm2835_power_driver_init console=ttyAMA0,115200`. |

---

## 3. Hard-Won Technical Lessons (Do Not Regress!)

1. **Go `[]uint8` JSON Base64 Trap**: Never use raw `[]uint8` in JSON config structs — Go encodes it as base64 (`"AQI="`) instead of `[1,2]`. Always use `config.SlotList` (`MarshalJSON` → JSON int array; `UnmarshalJSON` → array or legacy base64).
2. **DOM `e.currentTarget` After `await`**: Always capture `const btn = e.currentTarget` *before* `await confirmModal(...)` or any `await`, because browsers clear `e.currentTarget` to `null` once synchronous event dispatch ends.
3. **Mutex Re-Entry in `Engine`**: Never fire `Engine` state-change callbacks from inside `initFeatureManagersLocked` (which holds `e.mu.Lock()`). `APController.UpdateConfig` must NOT invoke `onStateChange`. Whatever changes the configuration holds `Engine.cfgMu` from reading the old one until the new one is saved, otherwise a slow save can put one profile's settings into another. Take it before every other lock, and replace `e.cfg` instead of changing it in place.
4. **Pi Zero W 5ms RT Loop Isolation**: Never perform I2C OLED flushes or disk I/O on the 5ms modem/DMR goroutine; gate RF ticks on `m.IsOpen()` (not `Connected`), clamp per-tick elapsed to 100ms, and keep modem `inactivityMs = 5000`.
5. **Pi Zero W Boot Contention**: Parsing 320k `DMRIds.dat` takes ~20s on single-core ARMv6. Give `tglist` HTTP client `TLSHandshakeTimeout: 30s` + boot retries, and call `dmrCtrl.RefreshNames()` after both `dmrid.Load()` and `tglist` complete to backfill any in-flight QSO.
6. **MMDVM_HS Hardware & Firmware Quirks**:
   - `MMDVM_HS_Dual_Hat` in `MODE_IDLE` NAKs `CMD_DMR_START(true)` unless `CMD_SET_MODE(ModeDMR)` is sent first.
   - `MMDVM_HS` firmware hard-blocks amateur satellite sub-bands **`145.800–146.000 MHz`** and **`435.000–438.000 MHz`** (`NAK cmd=0x04 reason=4`).
   - `#define SEND_RSSI_DATA` is a compile-time flag in `MMDVM_HS` `Config.h`; stock builds without it send 35-byte `DMR_DATA` frames with no RSSI trailer (WPSD builds enable it).
   - Simplex `MMDVM_HS` firmware always uses `CMD_DMR_DATA2` on serial; `dmr/controller.go` bridges `DATA2` to `slots[0]` when `!duplex && slot1 && !slot2`.
   - `MMDVM_HS` protocol v1: M17 is enabled with bit `0x40` of the mode byte but reported in the status with `0x80`. The status frame has 14 bytes (`MockTransport` copies it).
   - A mode the firmware lacks never reports buffer space; the arbiter skips it (`Unsupported()`), or it would keep the modem forever.
   - `MMDVM_HS` takes over a new frequency (`CMD_SET_FREQ`) only with `CMD_SET_CONFIG` or a real change of mode, and that resets the radio chip: what is on the air is cut off. Use `Modem.Retune`.
   - The duplex transmitter stays "started" in the firmware until `CMD_DMR_START(false)` arrives in DMR mode while it transmits; neither `CMD_SET_CONFIG` nor a restart of MonsDVM clears it. The same goes for the 28 bursts per timeslot in its buffers, which it empties only while transmitting. So never wait for buffer space before starting the transmitter (deadlock: no RF until the board is reset), and let the buffers run empty (`DMRSent`) before stopping or retuning. `watchTransmitterLocked` keeps the transmitter as it was asked for (`bsOn`). `calibrate.Sim` models all this.
   - `CMD_SEND_CWID` works only in `MODE_IDLE`, every mode change ends it, and its speed is fixed in the firmware (50 ms dots, 24 words per minute; the user chose 18). So `morse.go` makes the tone itself, as symbols in P25 mode (raw data without gaps, shortest preamble), turns that mode on with `Modem.Retune` only for the beacon, and uses the command only with firmware that lacks P25.
   - A radio on a duplex channel needs the hotspot's signal and stops about 2 s after it ends, and every retuning ends it. So the calibration runs in simplex on the hotspot's transmit frequency, with the radio on talkaround. In duplex the board receives with its second ADF7021, so the last step checks the result on the normal channel.
   - Near the edge of the usable range the error rate hardly rises; the signal vanishes within about 75 Hz, and single measurements fail for no visible reason. So `calibrate` measures each edge again in 50 Hz steps until two in a row are bad (`TestRepeatable`), and logs every measurement.
7. **BrandMeister Quirks**:
   - `RPTC` `SoftwareID` MUST begin with `YYYYMMDD` (e.g., `20261228_MonsDVM`) or BM responds with `MSTNAK`.
   - BM API v2 requires `slot=0` for Simplex hotspots; MonsDVM hides `slot=0` in `engine/features.go` so users only ever see/select `TS1` or `TS2`.
   - BM does not interrupt an already-active transmission when a static TG is deleted unless `dropCallRoute` (`DropQSO`) is also called.
   - Running multiple hotspots on the same DMR ID requires 9-digit ESSIDs (e.g. `3110001` and `311000102`); `validateSrcID` handles `SelfOnly` by dividing 9-digit IDs by 100, and `client.subscriberID()` strips ESSID for 24-bit `DMRD` `SrcID`.
8. **Alpine 3.25 Diskless RPi Quirks**:
   - Never overwrite `config.txt`; put hardware overrides in `usercfg.txt`.
   - Normalize `wpa_supplicant.conf` to `ctrl_interface=/var/run/wpa_supplicant` (remove `GROUP=netdev`).
   - Always `chmod 0755 "${STAGE}"` before packing `.apkovl.tar.gz` so `/` isn't `0700`.
   - Persist `/usr/local/bin/monsdvm`, `/etc/init.d/monsdvm` (apk saves only symlinks from `etc/init.d`, so it must be listed explicitly), `/etc/monsdvm`, and `/etc/wpa_supplicant` via `/etc/apk/protected_paths.d/lbu.list` (`+` prefix format for `apk-tools 3`).
   - Stopping `dhcpcd` also stops every service that `need`s `net`. The MonsDVM service must only `use net`, and `ap.go` must call `rc-service --nodeps`, or Setup AP mode shuts MonsDVM down.
   - The service runs under `supervise-daemon` (restarts after a crash). OpenRC ignores `nice=`; priority is set with `supervise_daemon_args`.
   - In Setup AP mode there is no default route, so Linux refuses broadcasts (`network is unreachable`) from ordinary sockets. The DHCP server's socket is tied to `wlan0` (`bind_linux.go`); without that no phone gets an address. `TestOfferWithoutDefaultRoute` guards it, but runs only as root on Linux.
   - Keep `wlan0` as `inet manual` in `/etc/network/interfaces`. The `dhcpcd` service handles DHCP (Setup AP mode stops and starts it); `inet dhcp` starts a second client that keeps running in AP mode.
   - `/etc/dhcpcd.conf` must use `clientid` (MAC address), not `duid`. The Pi has no clock and `/var/lib/dhcpcd` is in RAM, so a DUID is regenerated at each boot, often one second different, and the router then assigns a new IP.
   - Alpine's `openssh-server` has no `scp`; deploy binaries by streaming `gzip` over `ssh` (`gunzip -c > /tmp/monsdvm.new && ...`).
   - Alpine's `wpa_supplicant v2.12.2` includes `CONFIG_AP` (`mode=2`), enabling SoftAP on Pi Zero W `brcmfmac` with zero extra packages.
9. **Memory on the Pi Zero W** (`docs/memory.md`): `internal/engine/memory.go` sets Go's GC to 50 % and returns freed memory after the ID list is loaded. If audio gets choppy or the CPU load rises, first try `general.gc_percent: 100` (the old behaviour). Compare hotspots over minutes: single readings differ by 10 MB or more.
10. **Telemetry and remote management** (`docs/remote-protocol.md` is the contract with two other repositories; change that file first):
   - `web/remote.go` `remoteRoutes` is the complete list of what a console may do. It is compared by registered route pattern, not by text. Remote handlers check `isRemote(r)`; config writes go through `keepLocal` (`config.KeepDevice`, `config.KeepPaths`).
   - Consoles never learn who talks: `web/remote_status.go` makes their status, and log lines that name a person (callsign, ID, pager) or quote a message must have the level `RF` or `NET`, which are not sent.
   - The pairing code and `remote.key` must never reach a log, the config API or a console.
   - The callsign is always in the telemetry report (user decision). Never put other text that a user typed, or a firmware or board name as is, into telemetry.
   - `Engine.saveConfig` applies telemetry and remote settings before writing to the SD card, so that turning them off works at once, and does not restart the radio for them.
11. **Software updates** (`docs/updates.md`; the contract is in `docs/remote-protocol.md`):
   - No regular checks (user decision). Only a notice on `securelink.UpdateTopic`, "Check now", or the chosen time with a known offer may cause a request. `TestNoNoticeNoTraffic` guards it.
   - `VERSION` holds the version. `-version` must print `MonsDVM <version>` first: the running version asks the new one before it installs it, with the same arguments that the service uses, so do not remove command line options.
   - A new version is on trial until `Confirm`; until then nothing may commit it to the SD card. Commit only through `persist`, never by calling `lbu` elsewhere: `persist.GuardCommit` puts the previous program in place meanwhile.
   - `System.Boot` stays the first thing in `main` after the flags, so that a new version that fails later is still counted and rolled back.
   - The radio must be held (`holdPort`) before the program is replaced, so that no firmware flash is interrupted.
   - `update` settings are saved with `PUT /api/update/settings`; `PUT /api/config` ignores them except from the Advanced editor (`strict=1`). Consoles never see or change `update.server`, also not in error texts.
   - `telemetry`, `remote` and `update` servers (and the logins there) can only be changed in the file: `restoreRedactedSecrets` keeps the saved ones for every request, without an error. `PUT /api/telemetry` and `PUT /api/remote` with `{"enable": true}` are the switches of the page.

12. **Two processes** (`docs/security.md`):
   - Nearly all code runs in the worker, as user 8610. It cannot start programs with rights, write outside `/etc/monsdvm` and `/var/lib/monsdvm`, or open devices itself: use `devfile.Open`, `persist.WithWrite` (files in RAM), `persist.SaveFile` (lists on the SD card) and `engine.System`.
   - A new job for the root part must check everything it gets. Never let the worker choose a command, program, path or a line of a system file: `wpa_supplicant.conf` can load programs.
   - The root part must not write to or trust files in `/etc/monsdvm`; it keeps its own in `/etc/monsdvm-update`. `handOver` runs while the worker does and must stay inside the folder (`os.Root`).
   - An update replaces only the program. The start script and `/etc/passwd` of existing hotspots stay as they are, so the split must work without changes there.
   - The tests of `internal/rootpart` and one of `internal/wifi` need Linux and root: `docker run --rm --privileged -v "$PWD":/src:ro -w /src golang:1.25 go test -race ./internal/rootpart ./internal/wifi`.
13. **First setup** (`internal/engine/setup.go`, `internal/web/setup.go`):
   - While `Engine.needsSetup` is true, the modem stays closed and no network, list, telemetry or remote connection starts. `TestSilentUntilSetUp` guards it. The example callsign and ID (`N0CALL`, `1234567`) count as missing, except with `-mock-modem`.
   - The access point and its watchdog outlive engine restarts (`startNetwork` runs once), or saving the password would disconnect the phone. `Manager.reconfigure` does nothing meanwhile for the same reason.
   - Pages: `/` leads to `/portal` or `/setup`; `/dashboard?settings` skips the setup page.
   - `wifi.txt` on the SD card is imported by the root part (`rootpart.ImportWiFi`), `ssh-key.txt` by `alpine/ssh-key.start`.
14. **Automatic list downloads** (DMR/NXDN IDs, talkgroups, reflectors and servers) are at least 7 days apart (user decision, `config.MinListHours`), also across restarts and when saving fails. Otherwise only a click downloads. After a failure the wait grows up to a day.

---

## 4. Build, Test & Deploy Commands

```bash
# Vet (native + ARMv6) and run race tests
go vet ./...
GOOS=linux GOARCH=arm GOARM=6 go vet ./...
go test -race -count=1 ./...

# Validate embedded JS syntax
node -e 'const vm=require("vm"), fs=require("fs"); new vm.Script(fs.readFileSync("internal/web/static/app.js","utf8"));'

# Build static ARMv6 binary for Raspberry Pi Zero W
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 go build -trimpath -ldflags="-s -w" -o dist/monsdvm-linux-armv6 ./cmd/monsdvm
# As above, but with version, commit and servers built in (use this for the units):
make build-rpi0 MQTT_SERVER=wss://telemetry.kp4rx.com UPDATE_SERVER=https://console.kp4rx.com
# Signed update for the console, from a clean working tree: make release with both servers and NOTES=notes.txt
```

- **Note**: Loopback HTTP/UDP tests (`internal/brandmeister`, `internal/tgif`, `internal/network`), live SSH deploy, and macOS `hdiutil` `.img` packing require network / DiskArbitration access outside the sandbox.
- **Note**: Do **not** rebuild `.img` files during iterative development unless the user explicitly asks; deploy the ARMv6 binary directly to live test units and commit via `lbu commit -d`.

---

## 5. Planned / Future Roadmap Items
- **Sibling repositories** (Go, next to this one): `monsdvm-telemetry` (MQTT server, statistics, admin page) and `monsdvm-remote` (remote console). `docs/remote-protocol.md` is the contract and its master copy is here; `internal/securelink` and `internal/release` are copied to `monsdvm-remote`. Change all three together.
- **Default server**: `config.DefaultMQTTServer` is empty, so a plain `go build` sends no telemetry. The public server is `wss://telemetry.kp4rx.com`; the units and the distributable image are built with it (`make build-rpi0 MQTT_SERVER=wss://telemetry.kp4rx.com UPDATE_SERVER=https://console.kp4rx.com`). `config.DefaultUpdateServer` works the same way for updates.
- **Distributable SD image** (goal: no personal settings at all; build it only after everything else is finished). Do not build images before then, and never feed `dist/wpsd-backup` into one.
  1. Done: clean defaults (`config.ForImage`, `cmd/checkimage`). Some tests still use a real callsign.
  2. Done: setup Wi-Fi, setup page, instructions on the displays.
  3. Done: `wifi.txt` on the card.
  4. Done: the first visit asks for a password; SSH is off and has no password.
  5. Open: build the image and test it on a spare SD card.
