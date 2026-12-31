# Memory use

Measured on two Raspberry Pi Zero W (512 MB, 426 MB usable) on 2026-12-30. "Memory" is what the
dashboard shows as app memory (`VmRSS`).

## What uses it

| Part | Size |
|---|---|
| DMR ID list, 321,000 entries (test with made-up entries) | about 19 MB |
| The program itself, because Alpine runs from RAM | about 9 MB |
| Picture for the HDMI monitor, only while one is connected (1280×720) | 3.6 MB |
| Freed memory that Go has not returned yet | varies, often the largest difference between two hotspots |

Go collects unused memory in steps, so the number jumps by 10 MB or more and two hotspots rarely
show the same. That is not a leak. A leak would be a number that keeps growing for days.

## What MonsDVM does

Since 2026-12-30 (`internal/engine/memory.go`):

1. Go cleans up when garbage reaches 50 % of the memory in use, instead of its standard 100 %.
2. After the DMR ID list is loaded or updated, freed memory is returned to the system at once.

| | Duplex with monitor | Simplex |
|---|---|---|
| Peak after a restart | 64 → 54 MB | 64 → 49 MB |
| During 8 minutes | 45 → 39–41 MB | 33–38 → 29–31 MB |
| Processor, same 8 minutes | 19.5 → 12.7 % | 18.9 → 15.7 % |

The processor figures depend on the radio traffic, which was not the same before and after. They
only show that the change costs no noticeable processor time, not that it saves any.

## If it causes trouble

Cleaning up more often takes processor time, and the Pi Zero has a single core. Signs would be
choppy audio, `rx_overflow` or `tx_overflow` set to `true` in the modem status (`/api/status`, not
in the log), or a higher load with many modes on. The new digital modes were off when this was
measured.

To go back to the old behaviour without a new build, open **Settings → General → Open the advanced editor**, add this to
`general` and save:

```json
"gc_percent": 100
```

If the problem stays with 100, this change is not the cause.

| `general.gc_percent` | Effect |
|---|---|
| missing or 0 | automatic, now 50 |
| 20 to 99 | lower: less memory, more processor |
| 100 | Go's standard, and memory is not returned early |
| 101 to 400 | more memory, less processor |

Compare on the hotspot (run it twice, the difference in the last number is processor time in
hundredths of a second):

```sh
P=$(pidof monsdvm | tr ' ' '\n' | tail -1)
grep -E 'VmRSS|VmHWM' /proc/$P/status; awk '{print $14+$15}' /proc/$P/stat
```
