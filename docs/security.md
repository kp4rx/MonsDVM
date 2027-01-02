# What runs with which rights

On the hotspot MonsDVM runs as two processes of the same program. `ps` shows both:

| | User | Does |
|---|---|---|
| **Root part** | `root` | only the jobs listed below |
| **Worker** | `8610` | everything else: radio, networks, web interface, displays, telemetry, remote management |

The worker handles everything that comes from outside. If somebody finds a fault in it, they do not get control of the Pi:
they cannot change the program or the system, read the Wi-Fi passwords or the root password, or stay after an update.
They can do what MonsDVM itself can do: use the radio, change MonsDVM's settings, and read the passwords and keys in them.
They could also connect the Pi to another Wi-Fi network or turn it off.

The number 8610 has no entry in `/etc/passwd`. That way a software update was enough to introduce it.

## The jobs of the root part

| Job | What is checked |
|---|---|
| Open a device | only serial ports (`ttyAMA`, `ttyS`, `ttySC`, `ttyACM`, `ttyUSB`), I2C buses and graphics cards. The worker gets the open device, no other rights |
| Save to the SD card | no choices: `lbu` packs what it always packs |
| Replace a list on the SD card | only `DMRIds.dat`, `nxdn.csv`, `reflectors.json.gz` and `talkgroups.json.gz` in the folder `monsdvm` of the card, at most 64 MB each |
| Wi-Fi | network name, password and country, as on the Wi-Fi page. The root part writes the file, because `wpa_supplicant` would load programs that are named in it |
| `wifi.txt` on the SD card | only once at the start, before the worker runs: one network, with the same checks as on the Wi-Fi page. Nothing else from the file reaches `wpa_supplicant.conf`. The file is deleted once the network is saved |
| Setup mode | the same for the access point. DHCP and DNS run in the worker |
| Flash the modem | only `stm32flash` of the system, only on a serial port |
| Updates | signature, checksum and version, see [updates.md](updates.md) |
| System updates | the same for every file of the system, see [system-updates.md](system-updates.md). Written only to `systems/a` or `systems/b` on the card |
| Power | restart or shut down |
| Hotspot name | at most 32 letters, digits and hyphens, not only digits. It goes only into `/etc/hostname` and `/etc/hosts`, never into a command or file name |

They talk through a socket that both get when they start and nobody else can open. The worker may use ports below 1024
(web page, DHCP, DNS) and cannot get more rights, not even through programs like `doas`. If one of the two ends, the other
ends too, and the service starts both again.

## Files

- `/etc/monsdvm` and `/var/lib/monsdvm` belong to the worker. When MonsDVM starts or reloads, it takes over files that you
  put there as `root`, so editing `monsdvm.json` over SSH works as before.
- Files that are set in **Advanced**, such as `dmr.dmr_id_file`, must be in one of these two folders to be written. On the SD
  card itself, only `monsdvm/DMRIds.dat` can be.
- `/etc/monsdvm-update` belongs to `root`: the result of the last update and the release on offer.
- `wifi.conf_path` and other programs in `flasher.stm32flash_path` are not used on the hotspot.

## Before the setup, and SSH

- Without callsign, DMR ID and frequency, the serial port of the modem stays closed, and nothing connects to a network or
  sends telemetry.
- The setup Wi-Fi has no password. Whoever is in range during the setup could use it, or choose the password of the web
  interface first; then start again with a fresh card. The Wi-Fi goes off as soon as the hotspot joins a network.
- Images built with `alpine/build-sd-image.sh` have no root password, and SSH is off. It starts if `ssh-key.txt` with a public
  key is on the SD card, and only that key works. Each hotspot makes its own host keys; they are kept once settings are saved.
- Cards made with older versions of the script may still have a known root password: change it with `passwd`, then save any
  setting.

## When there is only one process

If MonsDVM is not started as `root`, if the folder of its configuration file is not called `monsdvm`, or if the root file
system is a read-only disk. It then does everything with the rights that it was started with.
