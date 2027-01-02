# Telemetry and remote management protocol, version 1

Three programs, one repository each:

| Repository | Program |
|---|---|
| `MonsDVM` | the hotspot; MQTT client |
| `monsdvm-telemetry` | MQTT server for all hotspots, telemetry storage and its web page |
| `monsdvm-remote` | remote console: a web interface that manages paired hotspots through the same MQTT server |

This file is the contract between them. MQTT 3.1.1, `mqtts://host:8883` (TLS), `wss://host` (TLS and WebSocket, see below) or `mqtt://host:1883`
for a private network. All payloads are at most 512 KiB.

`wss://host` is for servers behind a web proxy such as Cloudflare, which passes on only https: the usual port is 443, the
path is always `/mqtt`, the subprotocol `mqtt`, and MQTT goes into binary messages. The proxy decrypts the connection, so
it can read telemetry and logins, but not remote management, which is encrypted from end to end.

## Identity

- **Device ID**: 20 lowercase hexadecimal digits: the first 10 bytes of PBKDF2-HMAC-SHA256
  (password = the Pi's serial number, or the MAC address without one, lowercase; salt =
  `monsdvm device id v1`; 50 000 rounds; 32 bytes). The serial and the MAC never leave the hotspot, but
  a Pi's serial has only about 32 varying bits, so whoever has an ID can find the serial by trying them all. The ID
  is not a secret and proves nothing.
- **Device secret**: 32 random bytes made by the hotspot. Its MQTT password for a server is hexadecimal
  HMAC-SHA256(key = device secret, message = lowercase `host:port` of the server, always with the port, also 8883, 1883 or 443), so one server cannot
  log in to another one as the hotspot.

## MQTT accounts

| Role | Username | Password | Client ID | May publish | May subscribe |
|---|---|---|---|---|---|
| hotspot | device ID | see above | `<id>-t` telemetry, `<id>-r` remote | `t/<id>/state`, `r/<id>/rsp`, `r/<id>/status` | `r/<id>/req`, `update` |
| console | `console:<name>` | set by the server's administrator | anything starting with `c-` | `r/<any id>/req`, `update` | `r/<exact id>/rsp`, `r/<exact id>/status` |

Topics start with `monsdvm/v1/`. A console must name an exact ID; wildcards are refused, so it cannot
list other people's hotspots.

The server remembers the hash of the first password it sees for a device ID and refuses others. A
reinstalled hotspot has a new secret: the server accepts a new password once the ID has not logged in
successfully for 24 hours, or at once if the administrator resets it. A connected hotspot counts as logged in.

The server keeps no sessions, so a request never waits for a hotspot that is away. It accepts MQTT 3.1.1
only, and wills only on the hotspot's own status topic. A forbidden publish ends the connection. Kept
statuses are lost when the server restarts, so a missing status means "unknown".

## Telemetry

Topic `t/<id>/state`, QoS 1, not retained, UTF-8 JSON. The hotspot connects, sends, and disconnects:
first 2 to 4 minutes after its start, then every 4 hours with some random spread. Servers must accept
missing and unknown fields and must not trust any value. A temperature or memory size of 0 means
unknown.

```json
{
  "v": 1,
  "id": "00112233445566778899",
  "callsign": "N0CALL",
  "version": "0.2.0",
  "app_uptime_sec": 3600,
  "host": {"model": "Raspberry Pi Zero W Rev 1.1", "os": "Alpine Linux 3.25.1", "arch": "arm",
           "uptime_sec": 4000, "cpu_temp_c": 45.1, "load1": 0.31,
           "mem_used_mb": 120, "mem_total_mb": 426, "proc_mem_mb": 38.5},
  "modem": {"hardware": "lshsdualhatgpio", "firmware": "MMDVM_HS_Dual_Hat-v1.6.1", "connected": true, "duplex": true},
  "modes": ["dmr", "ysf"],
  "networks": [{"kind": "brandmeister", "connected": true}],
  "profiles": 2,
  "displays": {"oled": true, "monitor": false},
  "counts": {"calls_rf": 3, "calls_net": 120, "engine_starts": 1, "warnings": 0, "errors": 0}
}
```

`kind` is `brandmeister`, `tgif`, `freedmr`, `systemx` or `other`. `counts` are totals since the program
started. `callsign` (3 to 12 characters: A-Z, 0-9, `/`, `-`) is the callsign in the hotspot's
settings. It is missing if that text cannot be a callsign, and servers then delete the one they have. It is what
somebody typed, not proof of who owns the hotspot. **Never sent**: the firmware's build text beyond name, version and date, DMR ID, name, location, frequencies, addresses, Wi-Fi, passwords, who
talked, network or profile names. Servers must not store the sender's IP address.

## Remote management

Off until the owner turns it on. End to end encrypted: the MQTT server passes the messages on and
cannot read or change them. `internal/securelink` is the reference implementation; `monsdvm-remote` has a
copy of it.

### Pairing

The hotspot makes a 16-byte secret when remote management is first turned on. Its settings page shows a
**pairing code**: `MDVM1-` and base32 (no padding, groups of 5) of device ID (10 bytes) + secret (16) +
the first 2 bytes of SHA-256(`monsdvm pairing v1\0` + ID + secret). The owner enters the code in the
console. Making a new code on the hotspot locks out every console that has the old one.

### Status

Topic `r/<id>/status`, retained, QoS 1, plain JSON: `{"v":1,"online":true,"session":"<32 hex digits>"}`.
The will message is `{"v":1,"online":false}`, also retained. It is a hint: only an answered request proves
that a hotspot is there.

The session is random. It changes when the hotspot connects, when 4096 requests were seen, and every
hour.

### Requests

Topic `r/<id>/req` (console → hotspot) and `r/<id>/rsp` (hotspot → console), QoS 1, not retained:

```
version byte 0x01 | 12-byte random nonce | AES-256-GCM(gzip(JSON)), additional data = full topic
```

Keys: HKDF-SHA256(secret, salt = the device ID as text, info = `monsdvm remote v1 request` or
`monsdvm remote v1 response`), 32 bytes each.

```json
{"id": "<32 random hex digits>", "session": "<from the status>", "method": "GET", "path": "/api/status", "body": null}
{"id": "<of the request>", "status": 200, "body": {}}
```

- The hotspot ignores, without answer, whatever it cannot decrypt, and an `id` it has already seen in
  this session.
- A wrong session is answered with status 409 and `"session": "<current>"`; the request is not carried
  out. The console tries again, once, with a new `id`.
- Other answers with status 409 (such as a wrong profile) have no `session`. Consoles must not repeat those.
- Requests are carried out one at a time. Saving takes up to 30 seconds on a Pi Zero (SD card);
  consoles wait 90 seconds.
- `status` and `body` are those of the hotspot's own web API. Errors have the body `{"error": "…"}`.
- Several consoles may share a hotspot; each ignores answers to requests that it did not make.

Allowed requests (all others: 403):

| Method | Path | |
|---|---|---|
| GET | `/api/status` | short form without callers, see below |
| GET | `/api/logs?limit=200` | without the lines about calls (levels `RF` and `NET`) |
| GET, PUT | `/api/config` | passwords are masked with `********`; sending the mask keeps the stored one |
| GET | `/api/network-presets` | list of `{"id", "label", "prefix", "network"}`: a new network with its rewrite rules. `prefix` is the digit dialed in front of a talkgroup (0 = none). `?prefix=7` gives all of them with the rules for that one. Before version 1.1, `prefix` is missing and the parameter is ignored |
| GET, POST | `/api/profiles` | see below |
| POST | `/api/profiles/{id}/activate`, `/api/profiles/{id}/rename` | |
| DELETE | `/api/profiles/{id}` | |
| POST | `/api/networks/{name}/toggle` | `{"enabled": true}` |
| POST | `/api/networks/{name}/unlink` | `{"slot": 1}` |
| GET | `/api/bm/profile` | BrandMeister talkgroups, see below |
| POST | `/api/bm/static`, `/api/bm/favorites` | `{"slot": 2, "tg": 3100}` links it / saves it as a favorite |
| DELETE | `/api/bm/static/{slot}/{tg}`, `/api/bm/favorites/{slot}/{tg}` | |
| POST | `/api/bm/static/drop-all`, `/api/bm/favorites/link-all` | |
| POST | `/api/bm/drop-dynamic`, `/api/bm/drop-qso` | `{"slot": 2}`; `drop-qso` ends the running call |
| GET | `/api/tgif/session` | TGIF talkgroups, see below |
| POST | `/api/tgif/link`, `/api/tgif/unlink` | `{"slot": 2, "tg": 31665}`; `unlink` needs only the slot |
| GET | `/api/tgif/static` | static talkgroups of TGIF, see below |
| POST | `/api/tgif/static` | `{"slot": 2, "tg": 31665}` links a static talkgroup |
| DELETE | `/api/tgif/static/{slot}/{tg}` | unlinks it |
| GET | `/api/update` | software updates, see below |
| POST | `/api/update/check`, `/api/update/install` | |
| PUT | `/api/update/settings` | |
| POST | `/api/system/restart` | restarts the radio part |
| POST | `/api/system/power` | only `{"action": "reboot"}` |

A remote change cannot touch the login, Wi-Fi, the flasher, telemetry, remote management itself, or file and
device paths: the hotspot keeps its own values (`config.KeepDevice`, `config.KeepPaths`).

### Status

Remote consoles do not learn who talks. The answer has `system`, `modem`, `networks` and `modes` as on the hotspot's own
page, no `last_heard`, and always two short `slots`. `system.version` is the running version, `system.update_version`
the newer one that is available (missing if there is none), `system.modes` the modes that are turned on, such as `["DMR", "YSF"]` (since 0.10.1),
`system.tg_count` how many talkgroup names it knows and `system.tg_updated` when it got them (RFC 3339, missing if never):

```json
{"slot": 1, "active": false, "mode": "DMR", "direction": "NET", "network": "BrandMeister", "target": "TG 3100", "target_name": "USA",
 "age_sec": 60, "signal": {"ber": 0.4, "rssi_dbm": -71, "age_sec": 990}}
```

- It is the running call (`active`) or else the last one. Without any call yet, `direction` is missing.
- `direction`: `RF` from a radio, `NET` from a network. `age_sec`: since the call began or, if idle, ended.
- `target` is a talkgroup, `Private call`, or missing in modes whose destination can be a person (D-Star, YSF, M17, POCSAG).
- `signal` is that of the last call from a radio on this timeslot; `rssi_dbm` is missing if the firmware does not send it.
- Older hotspots send the full status with callsigns and all log lines. Consoles must drop those parts on arrival
  and neither show nor store them.

### Talkgroups API

Hotspots before 2026-12-31 answer 403 to these. The slot is 1 or 2, also on a simplex hotspot. The numbers are those of
the network, without the prefix that is dialed on the radio.

- `GET /api/bm/profile` → `{"dmr_id": 123456701, "has_api_key": true, "static": [{"talkgroup": 3100, "slot": 2, "name": "USA"}],
  "dynamic": [{"talkgroup": 91, "slot": 2, "name": "World-wide", "timeout": 1767200000}], "favorites": [{"talkgroup": 3100, "slot": 2,
  "name": "USA", "linked": true}], "raw": {}}`. `timeout` is the time it ends (Unix seconds) or the seconds left. `raw` is
  BrandMeister's own answer; consoles should not use it. Without an API key (`web.brandmeister_api_key`), changes answer 428.
- `GET /api/tgif/session` → `{"dmr_id": 123456701, "found": true, "slot1_tg": 0, "slot2_tg": 31665, "slot2_name": "…"}`.
  0 and 4000 mean nothing is linked.
- `GET /api/tgif/static` → `{"dmr_id": 123456701, "has_token": true, "enabled": true, "limit": 5, "slots": [2],
  "static": [{"slot": 2, "talkgroup": 31665, "name": "…"}]}`. `slots` are those that can have static talkgroups, `limit` is
  for each of them. The hotspot answers from memory. `?fresh=1` makes it ask TGIF, which forbids regular requests: use it only
  when somebody opens the page or clicks. Without a token (`web.tgif_static_token`, made for the exact ID of the hotspot)
  `has_token` is false and changes answer 428. Hotspots before 2027-01-01 answer 403 or 404 to these three.

### Profiles API

- `GET /api/profiles` → `{"active": "basic", "profiles": [{"id": "basic", "name": "Default", "callsign": "N0CALL",
  "dmr_id": 1234567, "rx_frequency": 439450000, "tx_frequency": 434450000, "duplex": true, "networks": ["BrandMeister"], "active": true}]}`.
  `networks` has the enabled ones. The default profile (its ID is always `basic`) comes first, then by name.
- `POST /api/profiles` `{"name": "Field day", "copy": ""}` → 201 `{"id": "field-day", "name": "Field day"}`.
  Without `copy` the new profile takes station, radio, hardware and display settings from the default
  profile, with no networks and no other modes. With `copy` (a profile ID) it is a full copy.
- `POST /api/profiles/{id}/activate` → `{"ok": true, "active": "field-day"}`
- `POST /api/profiles/{id}/rename` `{"name": "…"}` → `{"ok": true}`
- `DELETE /api/profiles/{id}` → `{"ok": true}`; 409 for the default and the active profile.
- `PUT /api/config` carries `profile.id`. If that is not the active profile, the answer is 409 and nothing
  changes, so a page opened before a switch cannot overwrite the other profile.

## Updates

The maintainer signs each release on their own computer (Ed25519, `internal/release`, copied to `monsdvm-remote`) and an
administrator uploads the resulting `.mdvm` file to the console. **The console only passes releases on**: a hotspot
installs only what is signed with the key built into it, has the right checksum and is newer than what it runs. So nobody
who controls the console, the MQTT server or the connection can install a program of their own or an old version.

Versions are `0.9` or `0.9.1`, compared number by number; `0.9` and `0.9.0` are the same.

### Files on the console

Public, without login, GET and HEAD. The console stores nothing about who asks.

- `/updates/latest.json` → `{"manifest": "<base64>", "signature": "<base64>"}`, `Cache-Control: no-cache`, with an `ETag`; 404 if
  nothing was released yet. The manifest is the exact text that was signed:
  `{"product":"monsdvm","version":"0.9.1","arch":"linux-armv6","date":"2026-12-31","notes":"…","size":10682530,"sha256":"<hex>","gz_size":4436329}`;
  size and checksum are those of the unpacked program. The signature is over `monsdvm release v1\0` + manifest.
- `/updates/<version>/monsdvm-linux-armv6.gz` → the program, packed with gzip, as `application/octet-stream` without `Content-Encoding`.
  The console answers with a redirect (302, `no-store`) to `/updates/<version>/<tag>/monsdvm-linux-armv6.gz`, which caches may keep.
  So it can count the downloads, and a cache in front of it still sends the program. Hotspots follow up to 3 redirects, https only.
  A version number is never used again for another program, because caches keep this file.

- `/updates/system.json` → the same for a system release, Alpine Linux for the SD card ([system-updates.md](system-updates.md)); 404 if there is
  none. Its signature is over `monsdvm system v1\0` + manifest:
  `{"product":"monsdvm-system","version":"2027.1.0","arch":"linux-armv6","alpine":"3.25.1","kernel":"6.18.68-0-rpi","date":"…","notes":"…",
  "security":true,"min_app":"1.2","parts":[{"name":"boot","url":"https://…","size":…,"sha256":"<hex>","index":"<hex>"},{"name":"packages",…}]}`.
  The parts are not on the console but at `url`, https only.

Hotspots know the address from their build (`config.DefaultUpdateServer`, e.g. `https://console.kp4rx.com`) or `update.server`
in their settings; https only, plain http only for the computer itself (tests).

### Notice

Hotspots do not ask regularly. The console announces a release once, on the topic `monsdvm/v1/update` (QoS 1, retained, at most
256 bytes): `{"v":1,"version":"0.9.1","system":"2027.1.0"}`, the current versions, or `""` if there is none. `system` is missing from
older consoles, and older hotspots ignore it. It publishes that after each upload or deletion,
and after each connect, because the MQTT server forgets it when it restarts.

A hotspot subscribes to the topic on both of its connections, telemetry and remote management. So one that is connected learns it at once and
others the next time they connect. The notice is only a hint and proves nothing. The hotspot compares it with what it knows:

- the version is newer than the running one and not the one it already offers: it fetches `latest.json` once, after a random
  0 to 20 seconds, and remembers the signed release, also over a restart of the Pi. If that fails, it tries again a few times
  and then at the next notice;
- otherwise it does nothing, except that it forgets an offer that is not the announced version any more.

A hotspot with telemetry and remote management both off gets no notices. Its owner can press "Check now".

### Update API

`GET /api/update` →

```json
{"supported": true, "version": "0.9", "state": "idle", "progress": 0, "error": "", "checked_at": 1767200000,
 "available": {"version": "0.9.1", "date": "2026-12-31", "notes": "…", "size": 10682530},
 "last": {"from": "0.8", "to": "0.9", "at": 1767100000, "ok": true, "error": ""},
 "settings": {"auto": false, "day": "sunday", "time": "04:00", "time_zone": "America/Puerto_Rico", "wait_idle": true},
 "notices": true, "next_install": 1767500000}
```

- `supported` is false, with the reason in `error`, if this program cannot update itself.
- `state`: `idle`, `checking`, `waiting` (for idle timeslots), `downloading`, `installing`, `restarting`. `progress` is 0 to
  100 while downloading. `error` is the last failure, empty after a success. `checked_at` is 0 if never.
  `waiting` can come again after the download. After the restart the new version is on trial for one to five minutes: `state` is
  `installing`, `version` is already the new one, and `last` tells the result when it ends.
- `notices`: whether this hotspot can get notices (telemetry or remote management is on and has a server).
- `next_install` is when `available` will be installed by itself; missing if `auto` is off or nothing is available.
- `available` and `last` are missing if there is none. Times are Unix seconds.

`POST /api/update/check` → 200 and the same answer once the check is done (at most 30 seconds); 502 `{"error": "…"}` if the
server cannot be reached.

`POST /api/update/install` `{"version": "0.9.1"}` → 202 and the same answer; the work goes on in the background. 409 if that
version is not the available one or an update is already running. The hotspot is off the air for about half a minute, and
its session changes. Afterwards `last` tells whether it was successful.

`system` tells about Alpine, if this hotspot can update it: `{"supported": true, "version": "original", "alpine": "3.25.1", "trial": false,
"available": {"version": "2027.1.0", "date": "…", "notes": "…", "size": 63158784, "alpine": "3.25.1", "kernel": "…", "security": true}, "last": {…}}`.
`what` is `"system"` while `state` is about it. `POST /api/update/system` `{"version": "2027.1.0"}` installs it, as above. Consoles may not do that yet.

`PUT /api/update/settings` with the five settings → 200 and the same answer; 400 for bad values.

- `auto`: at `time` (`HH:MM` in `time_zone`, an IANA name) on `day` (`daily` or `monday` to `sunday`) install the release that was
  announced. Without an announcement nothing happens at that time, not even a question to the server. With one, the hotspot
  asks for `latest.json` once more just before, so that it does not install a release that was withdrawn.
- `wait_idle`: wait until both timeslots are idle, for `POST /api/update/install` (at most 5 minutes) and at the chosen time (at most
  2 hours); after that `error` says why nothing was installed. Without it the update starts at once and cuts off running calls.

The settings belong to the hotspot, not to a profile. `PUT /api/config` from a console does not change them. Hotspots before
version 0.9 answer 403 to all of this.

## Lists

The console makes the lists of reflectors and network servers that people choose from, because their operators allow few
downloads. Hotspots get them only from the console, at the same address as updates, and need neither telemetry nor remote
management for it. Without an address a hotspot uses the lists in its program and asks nobody.

`GET /lists/<name>.json`, public, without login, also HEAD. The console stores nothing about who asks. The names and their `kinds`:

| Name | Kinds | From |
|---|---|---|
| `ysf`, `p25`, `nxdn`, `m17` | the same | [DVRef](https://dvref.com/), CC BY 4.0 |
| `fcs` | `fcs` | FCSRooms.txt of YSFClients |
| `xlx` | `xlx`, `xrf`, `dcs` | XLX registry |
| `bm` | `bm` | BrandMeister |
| `dmr` | `tgif`, `freedmr`, `systemx` | built into the console |

```json
{"format": 1, "name": "ysf", "updated": "2027-01-03T09:00:00Z",
 "credits": [{"text": "…", "url": "https://dvref.com/", "license": "CC-BY-4.0"}],
 "kinds": {"ysf": [{"id": "00006", "name": "GR-Example", "description": "…", "country": "GR", "host": "ysf.example.com", "port": 42000}]}}
```

- `updated` and the `ETag` change only with the content. The answer is packed with gzip if the hotspot accepts that. `If-None-Match`
  with either form of the tag gives 304. 404 means that the console does not have this list (yet).
- `description`, `country` and `license` may be missing. `host` is a public IPv4 address or a name, `port` 1 to 65535. Entries are sorted by `id`,
  which is unique in its kind. New kinds and fields can be added; hotspots ignore what they do not know.
- The console refreshes its lists on Sundays at 3:00 in the time zone America/Chicago. An answer that is damaged, too short, or less than half of
  the list before never replaces a good list.
- A hotspot asks for the lists of the modes and networks that it uses: soon after the first time one is needed, then once a week, at least 7 days
  apart, on Sundays at a random time 4 to 16 hours after the console's refresh. After a failure it waits longer and longer, up to a day.
  Its only header about itself is `User-Agent: MonsDVM/<version>`.

## Test vector

Device ID `00112233445566778899`, secret `000102030405060708090a0b0c0d0e0f`:

- pairing code: `MDVM1-AAISE-M2EKV-THPCE-ZAAAQ-EAYEA-UDAOC-AJBIF-QYDIO-B5X74`
- one possible sealed request with the text `{"id":"1"}`: `012cebea64d0eb76334b6ebfd0ad970fbe8f9979fab7a333ebb596e995a1aa1e652544f2112a56ee6d66b83cb09c8bc47e0d186050306d8f622869cbb1f9e5`
