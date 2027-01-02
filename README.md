# MonsDVM

**Upgrade your Pi Zero Hotspot to 2027!**

MonsDVM turns a Raspberry Pi Zero W into a DMR hotspot. Flash a card, set the hotspot up with your phone, and talk. A TV, a small display and every browser at home show who is on the air.

**[Download and instructions: monsdvm.kp4rx.com](https://monsdvm.kp4rx.com)**

![MonsDVM on a TV: both timeslots and the last ten calls](docs/img/tv-live.png)

> **MonsDVM is in development.** Expect a few faults. If you find one, please [open an issue](https://github.com/kp4rx/MonsDVM/issues).
> Do not post passwords, tokens or your pairing code.

## Why another one?

MonsDVM is not meant to replace Pi-Star or WPSD. They have served the ham community well, and if yours does what you need,
keep it. This is simply my own, opinionated way to run a hotspot with modern technologies: one small program, a system that
runs from memory, and a setup that needs only your phone. I share it in case you like it too.

It makes some choices for you. It is made for one computer, the Raspberry Pi Zero W, and DMR comes first.

## What it does

- **Set up with your phone.** The hotspot opens its own Wi-Fi, and its displays show what to do next. No keyboard, no config files. The transmitter stays off until you have entered your callsign, DMR ID and frequency.
- **Several DMR networks at once.** BrandMeister, TGIF, SystemX, FreeDMR and your own servers, side by side.
- **Talkgroups from the dashboard.** Link and unlink them on BrandMeister and TGIF, also the static ones.
- **See who is talking.** On a TV over HDMI, on a small OLED display, or in any browser.
- **Simplex and duplex.** With ready settings for more than 50 radio boards.
- **Calibration without guesswork.** Hold the talk button of your radio while MonsDVM finds the right offset.
- **Profiles.** Complete settings for home, car and field day, and you switch without a reboot.
- **More digital modes.** D-Star, System Fusion, P25, NXDN, M17 and POCSAG are built in and off by default. They have been used less on the air than DMR.
- **Remote console, if you want it.** Manage your hotspots from anywhere, without open ports. Off by default.

| The dashboard | The setup on a phone |
|---|---|
| <img src="docs/img/dashboard.png" alt="Dashboard with both timeslots, networks and the last calls" width="560"> | <img src="docs/img/phone-setup.png" alt="Setup page on a phone" width="180"> |

<p><img src="docs/img/oled-live.png" alt="Small display during a call" width="300"> <img src="docs/img/oled-idle.png" alt="Small display waiting for a call" width="300"></p>

The pictures are real MonsDVM screens with sample calls.

## What you need

- A Raspberry Pi Zero W. Its Wi-Fi uses 2.4 GHz only
- An MMDVM radio board, simplex or duplex
- A microSD card of 1 GB or more. Everything on it is erased
- An amateur radio licence and a DMR ID, free at [radioid.net](https://radioid.net)
- If you like: a small OLED display (SSD1306 or SH1106), or a TV with HDMI

## Get started

1. [Download the image](https://monsdvm.kp4rx.com/#download) and write it to the card with balenaEtcher or Raspberry Pi Imager. If Imager offers its own settings, say no.
2. Put the card into the Pi, connect the antenna and switch it on.
3. After one or two minutes the Wi-Fi `MonsDVM-Setup` appears. Join it with your phone; there is no password. Choose your home Wi-Fi on the page that opens.
4. Back on your home Wi-Fi, open `http://monsdvm.local`, choose a password and enter your station.

Without a phone, and for other ways to write the card, see the [instructions](https://monsdvm.kp4rx.com/#flash).

### SSH, if you want it

You do not need SSH to use MonsDVM, so it is off. To turn it on, you need an SSH key, because there is no root password:

1. If you have no key yet, make one on your computer with `ssh-keygen -t ed25519`. This also works in Windows PowerShell.
2. Switch the hotspot off and put its card into your computer.
3. Copy your **public** key, the file `.ssh/id_ed25519.pub` in your home folder, to the card as `ssh-key.txt`, next to `wifi-example.txt`. Never copy the file without `.pub`: that is your private key.
4. Put the card back, switch the hotspot on, and log in with `ssh root@monsdvm.local` (or the name or address of your hotspot).
5. Save any setting once in the dashboard. The hotspot then keeps its SSH identity, and your computer does not warn about a changed host key after a restart.

For several keys, put each on its own line. To turn SSH off again, delete `ssh-key.txt` from the card and restart the hotspot.
The system runs from memory, so what you change by hand over SSH can be gone after a restart.

## Made to be left alone

- **Pulling the plug is fine.** The card is read-only in normal use.
- **Signed updates.** If a new version does not work, the previous one comes back by itself. [More](docs/updates.md)
- **Alpine Linux stays up to date too.** The system below MonsDVM is updated the same way. [More](docs/system-updates.md)
- **No default password, and few rights.** The parts that talk to the radio and the internet run without administrator rights. [More](docs/security.md)
- **Usage statistics are on by default.** They contain your callsign, version, hardware and simple counters, but never your DMR ID, location, frequencies or who talked. One switch turns them off. [More](docs/telemetry.md)

## For developers

MonsDVM is written in Go and runs on Alpine Linux. How to build it, try it without a radio and make your own image is in
[docs/building.md](docs/building.md).

## Thanks

MonsDVM stands on the work of others. Parts are based on [MMDVMHost](https://github.com/g4klx/MMDVMHost),
[DMRGateway](https://github.com/g4klx/DMRGateway) and other programs by Jonathan Naylor, G4KLX, and their contributors.
Pi-Star and WPSD showed how a hotspot can be easy to use; none of their code is included. [CREDITS.md](CREDITS.md) names
everybody, with licences, tools and data sources.

MonsDVM does not belong to any of the networks, radio makers or projects named here.

## Licence

Copyright (C) 2026 The MonsDVM authors

MonsDVM is free software; you can redistribute it and/or modify it under the terms of the GNU General Public License, version 2 only, as published by the Free Software Foundation (`SPDX-License-Identifier: GPL-2.0-only`). It is distributed WITHOUT ANY WARRANTY; without even the implied warranty of MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See [`LICENSE`](LICENSE).

Ported files also carry the copyright notices of their original authors.

73 from KP4RX, Dallas, TX
