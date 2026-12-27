# gaggictl — agent guide

`gaggictl` is a single-binary Go CLI (plus library package `gaggimate`) that
controls a **GaggiMate-equipped Gaggia Classic E24** espresso machine over its
local HTTP API and WebSocket (`http://192.168.86.158`, `ws://192.168.86.158/ws`).
It can read status, heat, pull shots, flush, steam, edit profiles/settings,
decode shot history, read/calibrate the water sensor and run PID autotune.

**This drives a real boiler and pump. Read "Safety rules" before running
anything that is not read-only.**

## Layout

| Path | What |
|---|---|
| `gaggimate/` | Library: `Client` (HTTP), `WS` (WebSocket req/res with `rid` correlation, event subscriptions, merged status), `Status`, `Profile`, SIDX index + `.slog` shot-log decoders, `Summarize` |
| `internal/cli/` | All commands. `Run()` is the entry point; exit codes in `app.go` |
| `internal/fakedev/` | Fake GaggiMate (HTTP + WS, simulated shots incl. 16 bar spike, knobs for failure modes) used by tests |
| `cmd/gaggictl/` | `main` (signal handling, TTY detection) |
| `gaggimate/testdata/` | Real files captured from the device (`index.bin`, `000007.slog`, `000008.slog`, SPA fallback HTML, profile list) |
| `docs/MACHINE_NOTES.md`, `docs/reference/*.py` | Protocol notes / reference implementations the code was built from |

Only dependency: `github.com/coder/websocket`.

## Build, test, install

```sh
export PATH=$PATH:/var/lib/shelley/.local/go/bin   # Go lives here on this Pi
go build -o gaggictl ./cmd/gaggictl
go vet ./... && go test ./...                       # ~15 s; first build on the Pi is slow
install -m 0755 gaggictl ~/.local/bin/gaggictl
```

`go test -race` does **not** work on this Pi (ThreadSanitizer: unsupported
39-bit VMA); run it on another machine if needed.

Development is test-first: add a failing test (library tests in `gaggimate/`,
command tests against `fakedev` in `internal/cli/*_test.go` via `cli(t, d, args...)`),
then change the code. Tests must never touch the real machine. Every new
command must be added to `TestAllCommandsRejectUnknownFlagsAndTerminate`.

## Global flags & conventions

Accepted before or after the command:

- `--host HOST` (env `GAGGIMATE_HOST`, default `192.168.86.158`)
- `--timeout DUR` per network operation (env `GAGGIMATE_TIMEOUT`, default 10s)
- `--json` — exactly one JSON object on stdout (JSONL for `watch --json`); progress goes to stderr. Errors are JSON too: `{"ok":false,"error":"...","exitCode":N}`
- `--yes` / `-y` — confirm pump/heater actions (otherwise refused unless an interactive TTY answers `y`)
- `--quiet` / `-q` — less progress chatter

Exit codes: `0` ok · `1` failure (network/device error) · `2` usage · `3` timeout ·
`4` verification failed (device did not reach requested state) · `5` refused
(safety: missing `--yes` or precondition) · `130` interrupted (pump stop was sent).

Every command terminates: waits/watches have defaults and hard caps
(watch ≤ 2h, wait-temp ≤ 2h, shot ≤ 3m, flush ≤ 60 s, autotune ≤ 1h + cooldown ≤ 3h).
Unknown flags are always a usage error (a typo is never silently ignored).

## Command reference

### Read-only (safe any time)

```sh
gaggictl status                 # mode, temps, pressure, profile, warnings (HTTP + WS)
gaggictl status --quick --json  # just GET /api/status: {"mode","targetTemp","currentTemp",...}
gaggictl status --json --raw    # include the raw merged evt:status map
gaggictl watch --duration 30s --interval 1s          # one line per second
gaggictl watch --duration 5m --changes --events --json   # JSONL, only on change, plus events
gaggictl wait-temp --ge 92 --max-wait 15m            # exit 0 reached / 3 timeout
gaggictl wait-temp --le 50 --mode standby            # exit 4 if the mode changes meanwhile
gaggictl profiles list | show <ID|LABEL> [--json] | export --out all.json
gaggictl settings get [KEY...] [--json]              # secrets always ***
gaggictl history list [--limit 20] [--all]
gaggictl history show <ID> [--samples --every 1s] [--json]   # decoded .slog + summary
gaggictl history export <ID> --out shot.slog
gaggictl water [--samples 20] [--json]               # ToF median, level %
gaggictl led [--json]
gaggictl scale info|list
gaggictl raw req:profiles:list                       # a few read-only raw types need no --yes
gaggictl version
```

### State-changing, no pump/heat (no `--yes` needed unless noted)

```sh
gaggictl mode standby                         # always allowed; heater off
gaggictl stop [--standby]                     # always safe: deactivate + flush:stop + clear, verifies pump off
gaggictl profiles select <ID|LABEL>           # verified
gaggictl profiles save FILE|- [--new] [--select] [--dry-run]   # validated, re-loaded and compared
gaggictl profiles set-temp <ID|LABEL> 94      # phase temps equal to the old temp follow
gaggictl profiles favorite <ID|LABEL> [--off]
gaggictl profiles delete <ID|LABEL> --yes
gaggictl settings set KEY=VALUE... [--dry-run]   # only known keys; re-read and verified (exit 4 if ignored)
gaggictl settings set wifiPassword=... --force   # secrets need --force, never echoed
gaggictl led set idle=#FF2DA0 active=#0000FF brightness=50%
gaggictl water calibrate empty|full [--samples 30] [--dry-run]
gaggictl history delete <ID> --yes
gaggictl scale scan [--wait 10s] | connect <UUID> | forget | tare
gaggictl raw req:TYPE '{"k":"v"}' --yes [--no-wait]
```

### Heater / pump (need `--yes`; print a plan first)

```sh
gaggictl mode brew --yes            # heat to the selected profile's temperature
gaggictl mode steam --yes           # heat to settings targetSteamTemp (145 °C here)
gaggictl mode water --yes           # hot water mode
gaggictl flush [SECONDS] --yes [--min-temp 90] [--native] [--ignore-warnings]
gaggictl shot --yes [--profile ID|LABEL] [--max-duration D] [--force-cold] [--ignore-warnings] [--every 1s]
gaggictl brew ...                   # alias of shot
gaggictl autotune --yes [--below 50] [--time 120] [--samples 6] [--wattage 1350] [--apply]
```

`shot`/`flush` preflight: machine must be in brew mode with no process running;
`shot` refuses if the boiler is >5 °C below the profile temperature (`--force-cold`).
Device warnings (e.g. water level) abort unless `--ignore-warnings`. On every
exit path (finish, max-duration, Ctrl-C, connection loss, error) a pump stop is
sent, then `req:process:clear`, and the pump being off is verified
(`pumpOffVerified` in JSON; exit 4 if it could not be verified).

## Recipes for common agent tasks

**Check temperature / readiness**
```sh
gaggictl status --quick --json      # currentTemp, targetTemp, mode
```

**Pull a shot** (user has loaded the portafilter and placed a cup)
```sh
gaggictl status                                  # confirm brew mode, profile, warnings
gaggictl mode brew --yes                         # if in standby
gaggictl wait-temp --ge 92 --max-wait 15m --mode brew
gaggictl shot --yes --profile "9 Bar Espresso" --json   # streams to stderr, summary on stdout
gaggictl history show <historyId from the result>
```

**Flush the group head** (cup / drip tray in place)
```sh
gaggictl mode brew --yes
gaggictl flush 5 --yes --min-temp 90
```

**Steam**
```sh
gaggictl mode steam --yes
gaggictl wait-temp --ge 140 --max-wait 10m --mode steam
# user steams manually (steam knob); then:
gaggictl mode brew --yes      # or: gaggictl mode standby
```

**Calibrate the water sensor**
```sh
# user empties the tank completely
gaggictl water calibrate empty --samples 30 --dry-run   # inspect the median first
gaggictl water calibrate empty --samples 30
# user fills the tank to max
gaggictl water calibrate full --samples 30
gaggictl water --samples 20                              # sanity check level %
```

**Edit a profile**
```sh
gaggictl profiles show "Merry & Bright Bloom" --json > p.json
# edit p.json (keep unknown fields; omit "id" or use --new for a copy)
gaggictl profiles save p.json --dry-run      # validates, shows what would happen
gaggictl profiles save p.json                # overwrite in place (verified)
gaggictl profiles save p.json --new --select # or save as a copy and select it
gaggictl profiles set-temp merry 93          # quick temperature change
```

**Emergency**: `gaggictl stop --standby` (always safe, no confirmation).

## Safety rules

1. Never run pump/heater commands (`shot`, `brew`, `flush`, `mode brew|steam|water`,
   `autotune`, non-read-only `raw`) on the real machine unless the user explicitly asked
   for that action now. Read-only commands are fine.
2. A shot or flush needs a person at the machine: portafilter/cup/drip tray in place.
   Never loop or retry pump commands automatically.
3. Do not pass `--ignore-warnings` or `--force-cold` unless the user asked for it.
4. Steam mode heats to targetSteamTemp (145 °C); return to brew or standby when done.
5. When in doubt, or after any error during a pump command: `gaggictl stop`.
6. Never print secrets. `settings get` redacts them; don't work around it
   (e.g. via `raw` or curl) and don't put passwords on command lines in logs.
7. Don't change PID, temperature offset or pressure calibration settings without being asked.

## Device quirks (learned the hard way)

- **Unknown routes return `index.html` with HTTP 200** (SPA fallback). The client treats
  any HTML response from an API path as `ErrNotAPI`; e.g. a missing `.slog` id shows up
  this way, not as 404.
- **Volumetric (weight) targets need a Bluetooth scale.** Without one (`bc` false)
  they are ignored and phases run to their full durations; `shot` warns in its plan.
  Stock "9 Bar Espresso" uses a volumetric 36 g target.
- **16 bar pressure spike at shot start** (first ~0.5 s, sensor/pump transient). It can
  trip pressure-based phase targets immediately: shot 7's "Fill" phase (pressure ≥ 2.8)
  was skipped at sample 0. `history show` reports `skippedLeadingPhases`; summaries
  report `maxPressureAfter3s` alongside raw `maxPressure`.
- **ToF water sensor is unreliable**: noisy and offset; use medians (`water --samples`),
  calibrate empty/full, and never trust it alone before running the pump.
- **Volume in shot logs**: `wp` (water pumped, ml, estimated) is the real volume; `ev`
  is always 0 and `v` (weight) is 0 without a scale.
- First `evt:status` frames after connecting are static (mode, profile, warnings, no
  `ct`); live readings come later. Status is a merge of all frames (`WS.StatusState`).
- Warnings: entries in `warn[]` with missing `a` count as active.
- Starting a process can produce `evt:brew:confirm` (warnings); the UI then resends
  `req:process:activate` with `ignoreWarnings:true` or sends `req:brew:confirm:cancel`.
- WebSocket requests carry a `rid` UUID; replies are `res:<same suffix>` with the same
  `rid`; errors arrive as `{"error":"Profile not found"}`. The web UI uses a 30 s timeout.
- Settings are POSTed as a form to `/api/settings`; booleans must be `"1"`/`"0"`.
  Some keys are silently ignored — always verify (`settings set` does).
- Autotune only reports `evt:autotune-result` `pid` ("Kp,Ki,Kd,Kff"); whether it is
  stored depends on firmware, so `autotune` compares and offers `--apply`.
- Shot history: `/api/history/index.bin` (SIDX, 128-byte entries) and
  `/api/history/%06d.slog`; flushes started via `shot`-style profile runs are saved as
  short shots.
- The device sometimes reboots/drops Wi-Fi; commands fail fast with exit 1/3 instead of hanging.
