# Software updates

This page is about MonsDVM itself. For Alpine Linux below it, see [system-updates.md](system-updates.md).

The console announces new versions of MonsDVM, and the hotspot shows on its pages and displays when there is one. You install it from the
dashboard, or let the hotspot do that at a time you choose.

## For owners

**System → Updates** shows the running version, a newer one if there is one, and what is new in it.

- **How it learns of one**: through its connection for telemetry or remote management. The hotspot does not ask by itself.
  With remote management it knows at once, with telemetry at the next report, so within about 4 hours. With both turned off it is not told; press
  **Check now**, which always works. A new version is remembered over a restart of the Pi.
- **Install**: downloads about 5 MB and restarts MonsDVM. The radio is off for some seconds, at most about half a minute.
  The Pi itself does not restart.
- **Install automatically**: off by default. At the day and time you choose, the hotspot installs the version that was
  announced before. It asks the server once more, in case the version was withdrawn. If none was announced, nothing
  happens. If the hotspot is off at that time, it waits for the next one.
- **Wait for idle channels**: on by default. The update waits until nobody has talked on either timeslot for some
  seconds, including calls from the networks: at most 5 minutes after you press Install, at most 2 hours at the chosen
  time. If the timeslots were never idle, nothing is installed and the page says so. On a busy talkgroup, turn this off:
  then the update starts at once and cuts off a running call. A firmware flash is never interrupted.

Open pages load themselves again when the hotspot runs another version, so that they show what is new. A page with
unsaved settings or an open dialog, such as a calibration, only shows a notice and reloads when that is finished.

The settings belong to the hotspot, not to a profile. Changing them does not interrupt the radio.

### If a new version does not work

A new version is on trial at first. For that time the page says that it is being installed.

1. It has to run for a minute without a fault: radio part running, web page reachable, and the modem answering if it did
   before. Only then is it saved on the SD card and the update finished, normally one to two minutes after the restart.
2. If it stops by itself three times, or still has a fault after 5 minutes, the hotspot goes back to the previous version.
   The page then shows why. That version is not installed automatically again, but you can try it by hand.
3. If the power fails during the trial, the hotspot starts with the previous version, because that is what is on the card.

Settings that you save during the trial are kept in every case. A fault that shows only after the trial is not detected.

This applies to the MonsDVM image, which runs from RAM. On a system that runs from its disk, the new version is there at
once, so after a power cut during the trial it stays.

### What the hotspot sends

Without an announcement: nothing. The announcement is a message with a version number that the MQTT server sends to all
hotspots; it needs no answer.

The hotspot asks the update server for the signed description once after an announcement, once more before an automatic
installation, and when you press **Check now**. If the server does not answer, it tries again a few times. It
fetches the program when it is installed. These are requests like those of a browser, with no information about the hotspot,
its owner or its version. The server sees the IP address, as every server does. Another server can be set as
`update.server` in the file `monsdvm.json` (the web pages cannot change it); it must use `https`. The lists of
reflectors and network servers come from the same address ([remote-protocol.md](remote-protocol.md), Lists).

### When there are no updates

The page says why:

- No update server is set up. A plain `go build` has none.
- The program is not the Raspberry Pi version, or its version is not a number like `0.9.1`.
- The program file cannot be replaced, for example because the disk is read-only.

## What is protected

- Every release is signed (Ed25519) on the maintainer's computer. The hotspot has the matching public key built in and
  refuses everything else. It also checks size and checksum, and that the version is newer than the running one.
- So somebody who controls the console, the network or the server cannot install a program of their own, and cannot bring
  back an old version with a known fault. They can only keep updates from you.
- An announcement proves nothing. It only makes the hotspot look at the signed release, at most 4 times an hour.
- A paired console can start an update or change its schedule, but cannot choose another server or program.

Not protected: whoever has the maintainer's key can sign anything. Whoever is logged in on the hotspot as `root` can
replace the program anyway.

## For the maintainer: making a release

1. Set `GOTOOLCHAIN` in the `Makefile` to the newest patch of Go. Raise the number in `VERSION` and `cmd/monsdvm/main.go` (`0.9` → `0.9.1` or `0.10`). Hotspots install only higher numbers.
2. Write what is new into a text file, at most 4000 bytes. Owners see it before they install.
3. Commit everything. The commit is shown by `monsdvm -version`: `MonsDVM 0.9.1 (abc1234)`.
4. Build and sign:

   ```sh
   make release MQTT_SERVER=wss://telemetry.kp4rx.com UPDATE_SERVER=https://console.kp4rx.com NOTES=notes.txt
   ```

   This writes `dist/monsdvm-0.9.1.mdvm`. Both servers are needed: a version without `UPDATE_SERVER` would be the last one
   that hotspots install by themselves.
5. Install that version on a test hotspot of your own, then upload the `.mdvm` file at the console. The console announces it
   to all hotspots.

A faulty release cannot be taken back from hotspots that already have it. Release a higher number with the fix.

### The key

The private key is `~/.config/monsdvm/release.key` (or the file named in `MONSDVM_RELEASE_KEY`). It was made once with
`go run ./cmd/release keygen`; its public half is in `internal/release/release.go`.

- **Back it up** in a safe place offline. If it is lost, existing hotspots can no longer be updated this way: each one
  needs a new program by hand.
- Never put it into the repository, on the console or on a hotspot.
- If somebody else gets it, they can sign programs that every hotspot accepts. Release a version with a new public key
  at once, signed with the old key.

## How it works inside

`internal/release` is the signed format, `cmd/release` the tool, [remote-protocol.md](remote-protocol.md) the protocol.
`internal/update` has two parts: `Manager` (announcements in `notice.go`, waiting, schedule, trial) and `System`, which does everything that needs
root rights and checks the release itself instead of trusting the manager. On the hotspot they are in different processes,
see [security.md](security.md). Up to version 0.9.2 the two files in `/etc/monsdvm-update` were in `/etc/monsdvm`.

| File | |
|---|---|
| `/usr/local/bin/monsdvm.new`, `.previous`, `.trial` | during an update, in RAM |
| `/run/monsdvm-update.json` | state of the trial, in RAM |
| `/etc/monsdvm-update/update.json` | result of the last update |
| `/etc/monsdvm-update/update-offer.json` | the signed release on offer, written once per release |

While a version is on trial, saving settings puts the previous program in place while the files for the SD card are packed, so
that the card never has a program that has not proved itself. Somebody who runs `lbu commit` by hand during the trial gets
around that.
