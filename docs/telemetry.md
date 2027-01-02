# Telemetry

MonsDVM can send usage statistics about the hotspot, with your callsign. They show which hardware, modes and
versions are in use, where problems are and whose hotspot has them.

## Turning it off

System → Telemetry & remote → turn **Telemetry** off. It stops at once; there is nothing to save.
Or set `telemetry.enable` to `false` in `monsdvm.json`.

It is on by default, but nothing is sent while no server is set up. The page says so. A version of
MonsDVM can have a server built in; **Show what is sent** then names it. The page cannot change it. To use another
one, set `telemetry.server` in `monsdvm.json`.

## What is sent

**Show what is sent** on the same page shows the exact message with the current values.

| Part | Content |
|---|---|
| `v`, `id`, `version`, `app_uptime_sec` | format version, device ID (see below), MonsDVM version, how long it has been running |
| `host` | Pi model, operating system with its version and that of the last [system update](system-updates.md), processor type, uptime, temperature, load, memory |
| `callsign` | the station's callsign from the settings (see below) |
| `modem` | board from the list in the settings (`other` for anything else), firmware name and version, connected or not, duplex or simplex |
| `modes` | digital modes that are on |
| `networks` | for each enabled DMR network its kind (`brandmeister`, `tgif`, `freedmr`, `systemx` or `other`) and whether it is connected |
| `profiles` | how many profiles there are |
| `displays` | OLED on or off, monitor in use or not |
| `counts` | calls from the radio and from networks, starts of the radio part, warnings and errors since the program started; numbers only |

**Never sent**: DMR ID, name, location, frequencies, IP addresses, hostname, Wi-Fi, passwords,
who talked or on which talkgroup, log messages, names of networks and profiles.

### Your callsign

Every report has it, so that the people who run the server know whose hotspot it is. There is no separate switch: if you
do not want to send it, turn telemetry off. Your name and address are not in the report, but in many countries
anybody can look them up in the public list of licences with the callsign.

Turning telemetry off stops new reports. It does not delete what the server already has; ask its operator for that.

A callsign proves nothing, because anybody can type one in. Who may control a hotspot remotely depends only on its
pairing code.

The server sees the IP address that the connection comes from, as every server on the internet does.
MonsDVM's own server program does not store it.

## The device ID

The ID tells hotspots apart, so that one is not counted twice. It is calculated from the Pi's serial
number, or from the network card's MAC address if there is none. The serial number itself is not sent.
Someone who already knows the serial number, or tries all possible ones, could match it to the ID. The ID
stays the same when you turn telemetry off and on, or change your settings.

## When and where

The first message is sent 2 to 4 minutes after the start or after turning telemetry on, then one about
every 4 hours. For each one, the hotspot connects, sends about 1 KB and disconnects. If that fails, it
tries again after 5 minutes, then less and less often, at most every 2 hours.

The server address looks like `wss://host` (MQTT through a WebSocket on the usual https port) or `mqtts://host:8883`. With `mqtt://` the connection is not encrypted; use that
only in your own network. You can run the server yourself (`monsdvm-telemetry`).

The first time it sends something, the hotspot writes a small file `device.json` next to `monsdvm.json`,
with the ID and a random secret that serves as its password. It is made again if it is deleted, but a
server may then refuse the hotspot for a day. A card moved to another Pi gets a new ID and secret.

On the same connection the hotspot receives the number of the newest version of MonsDVM, if the server has announced one
([updates.md](updates.md)). It sends nothing for that, and the report is the same.

## Checking

- The page shows when a message was last sent, or why it was not.
- The code is in `internal/telemetry`; `report.go` lists every field. A test fills a whole configuration
  with marker texts and fails if one of them appears in the message.

The format is defined in [remote-protocol.md](remote-protocol.md).
