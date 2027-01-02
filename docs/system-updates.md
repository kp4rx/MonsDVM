# System updates

MonsDVM runs on Alpine Linux. A software update ([updates.md](updates.md)) replaces only MonsDVM; a system update replaces
Alpine: the kernel, the drivers and the packages for Wi-Fi, network and time.

## For owners

**System → Updates** shows the running system and a newer one if there is one. Press **Update system**, or turn on **Install
updates automatically**, which covers both kinds. MonsDVM comes first, the system at the next chosen time.

- The hotspot keeps working during the download: about 9 MB, or 63 MB if the kernel changes too.
- Then the Pi restarts once and is off the air for one to three minutes.
- The new system is on trial. If the radio, the web page and the network work for a minute, it stays. If not, the Pi restarts
  with the old one and the page says so.
- Settings are not touched.

It needs a card made from the MonsDVM image, a Raspberry Pi Zero W, and about 70 MB of free space on the card.

## How it works

The card has up to three systems: the one of the image in the main folder, which is never changed, and `systems/a` and
`systems/b`, which take turns. A new one is written next to the running one.

1. The hotspot gets the signed description from the console. It lists two files with their addresses and checksums: `boot`
   (kernel, drivers, device settings) and `packages`. They are on GitHub. What has not changed is copied from the running system.
2. The root part checks the signature, every file and the version, writes to the card in pieces of 4 MB and reads it all back.
3. It writes `tryboot.txt` and restarts the Pi with the `tryboot` flag. The firmware uses that file once instead of
   `config.txt`. So any restart, crash or power cut from now on brings the old system back.
4. During the trial the hardware watchdog runs. If the kernel hangs, or MonsDVM does not start within 3 minutes, it restarts the
   Pi. If MonsDVM is not satisfied after 6 minutes, it restarts the Pi itself.
5. If all is well, the first lines of `config.txt` change to the new folder. The file stays within one sector of the card and
   is overwritten in place, so this is a single write.

| File on the card | |
|---|---|
| `systems/a`, `systems/b` | a system: `boot`, `overlays`, `apks`, `system.json` (the signed description), `INDEX.*` (checksums) |
| `systems/trial.json` | there is a system on trial |
| `systems/last.json` | how the last update ended |
| `tryboot.txt` | only during an update |

Tested on a Raspberry Pi Zero W on 2027-01-02: normal restart, kernel crash, freeze, a system in which nobody
confirms, and unplugging during the trial. All came back with the old system.

### What is not covered

- The firmware of the Pi (`start.elf`, `bootcode.bin`) is not updated.
- If the new kernel hangs before its watchdog driver starts, in the first seconds, somebody has to unplug the Pi.
- A fault that shows only after the trial.

## What is protected

- The description is signed with the key for releases. The signature covers another text than that of a program, so one
  cannot be passed off as the other.
- Somebody who controls the console, GitHub or the network can keep updates away, but not install a system of their own or an
  older one. File names in the download cannot leave the folder of the new system.
- The worker can only hand over a signed description and the data. It chooses no packages, addresses or commands.
- GitHub sees the IP address of a hotspot that downloads, as every server does.
- **The signing key now covers the whole system.** Keep it offline and backed up, see updates.md.

## For the maintainer

About once a month, and at once after a serious fault:

```sh
# 1. Is there something new? 0 no, 3 yes, 4 yes and it fixes security faults
go run ./cmd/alpinecheck dist/apks dist/cache/alpine-rpi-3.25.1-armhf.tar.gz

# 2. Get the packages, and the newest alpine-rpi-*-armhf.tar.gz from alpinelinux.org (check its .sha256 and signature)
./alpine/fetch-packages.sh dist/apks-new

# 3. Pack and sign
go run ./cmd/system pack -version 2027.2.0 -alpine dist/cache/alpine-rpi-3.25.2-armhf.tar.gz -packages dist/apks-new \
    -url https://github.com/kp4rx/MonsDVM-system/releases/download -notes notes.txt -o dist/system [-security] [-min-app 1.2]
```

4. Make a release `2027.2.0` in the repository `MonsDVM-system` with the two `.tar` files. The tag must be the version.
5. Test it on a hotspot of your own.
6. Upload the `.json` file at the console. Only now do hotspots learn of it.

Versions are year.month.number. Never use one again: hotspots install only higher ones. The kernel comes with the Alpine
release, so a newer kernel package alone waits for the next Alpine release.
