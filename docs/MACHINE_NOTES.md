# GaggiMate machine notes (handoff from the setup conversation)

Everything here was learned empirically while installing and operating the machine.
Verify against the live device and the web UI JS bundle before relying on it.

## The machine
- Gaggia Classic E24 (RI9380, US 120 V, 1350 W, brass boiler, single boiler).
- GaggiMate Pro Rev 1.1 controller + LilyGo T-RGB display. Firmware v1.10.0.
- Machine profile: `gaggia-classic-pro`. Add-ons: "sunrise" LED strip, ToF water-level sensor (`albaAddon`).
- Display on Wi-Fi `ainekko`: **http://192.168.86.158** (`gaggimate.local`). This Pi (192.168.86.122) is on the same LAN.
- Display <-> controller link is BLE; the display serves HTTP + WebSocket.

## HTTP API
- `GET /api/status` -> `{"mode":0,"tt":0,"ct":93.5}` (mode, target temp, current temp). Cheap, good for polling.
- `GET /api/settings` -> big flat JSON of all settings. Contains secrets (`wifiPassword`, `apPassword`, `haPassword`) - never print them.
- `POST /api/settings` -> form-encoded (`application/x-www-form-urlencoded` or multipart FormData) with only the keys to change; returns full settings JSON. Partial updates work (verified: `timezone`, `sunriseIdle`, `emptyTankDistance`, `fullTankDistance`). Always re-read and verify the key changed.
- Shot history:
  - `GET /api/history/recent.bin?limit=N` and `GET /api/history/index.bin` -> binary "SIDX" index.
    Header (32 bytes): magic "SIDX" (u32 at 0), version u16@4, entrySize u16@6 (=128), entryCount u32@8, nextId u32@12 ...
    Entry i at offset 32+i*128 (little-endian): id u32@0, timestamp u32@4 (unix s), duration u32@8 (ms), volume u16@12 (/10 g; 0 without scale), rating u8@14, flags u8@15 (bit0 completed, bit1 deleted, bit2 hasNotes), profileId [32]@16 (NUL-terminated), profileName [48]@48, avgTemp u16@96 (/10), maxPressure u16@98 (/10), avgFlow u16@100 (/100).
  - `GET /api/history/{id}.slog` -> per-shot sample log (binary; format NOT yet decoded - look in the JS bundle for the parser). Note: unknown ids return the SPA index.html with 200, so check content type/magic.
- Unknown routes fall back to index.html (200). Don't trust status code alone.

## WebSocket API: ws://192.168.86.158/ws (JSON text frames)
- Server pushes `evt:status` frequently (several per second). Some frames lack `ct`; filter on `'ct' in msg`.
  Fields seen: `ct` current temp, `tt` target temp, `m` mode (sometimes absent), `pr` pressure bar, `fl` flow ml/s (estimate), `pw` pump power %, `hp`, `wl` water level %, `tof` raw ToF mm, `lnk` ("ble"), `rssi`, `rtx`, `bw`/`cw` weights (0 w/o scale), `cst`/`tst` (steam current/target?), `db`, `lat`, `pt`, `pkr`, `pf`, `tf`, `process`, `sys` {s: ready|autotuning, m: message, c}, `warn` [{k, a(active)...}], `led`, `tofc`.
  `process` during a shot: `{a:1|0 active, s:"brew", l:<phase label>|"Finished", e:<elapsed ms>, u, tt:"time", pt:<phase total ms>, pp}`; `null` when idle.
- Fire-and-forget requests: `{"tp":"req:change-mode","mode":N}` (0 standby, 1 brew, 2 steam, 3 water?, 4 grind?), `req:process:activate` (starts the selected profile - this is how shots/flushes were started), `req:process:deactivate` (stop), `req:process:clear` (clear finished state). Also `req:grind:activate|deactivate`, `req:autotune-start {time:120,samples:6,wattage:1350}`.
- Request/response: send `{tp:"req:X", rid:<uuid>, ...}`; reply is `{tp:"res:X", rid:<same>, ...}`. Used for `req:profiles:list` (`{profiles:[...]}`, `minimal:true` option), `req:profiles:load {id}`, `req:profiles:save {profile}` (returns saved profile incl. new `id`; include `id` to overwrite), `req:profiles:select {id}`, `req:profiles:delete {id}`, `req:profiles:favorite|unfavorite {id}`, `req:profiles:reorder`, `req:history:delete {id}`, `req:history:notes:get|save`, `req:history:rebuild`. The web UI times out requests after 30 s.
- Events: `evt:autotune-result {pid:"Kp,Ki,Kd,Kff"}`, `evt:autotune-failed`, `evt:shot-finished-stats {maxPressure, avgFlow}`, `evt:history-shot-saved {id}`.

## Profiles
See `reference/profiles-sample.json` (real dump). Shape: `{id,label,type:"standard"|"pro",description,temperature,dose,favorite,selected,utility,phases:[{name,phase:"preinfusion"|"brew",valve:1,duration:s,temperature(0=profile temp),transition:{type:"instant"|"linear",target:"time",duration,adaptive},pump:{target:"pressure"|"flow",pressure,flow},targets:[{type,operator:"gte"|"lte",value}]}]}`.
Target types: `volumetric` (grams - **only works with a scale**; ignored otherwise, this caused a 175 g shot), `pumped` (ml, estimated), `ratio`, `pressure`, `flow`. Pressure targets can be falsely tripped by a 16 bar sensor spike at shot start (seen every shot).
User-created profiles: "Colombia Dark Bloom" (XzU2XNRCxL), "Merry & Bright Bloom" (VniIfxmQUT, currently selected, 92 C). Stock: 9bar (edited to 90 C, dose 18), adapt, auto, lever, lmleva, descale, flush, Default.

## Settings worth knowing
`pid` "20.590,0.229,91.817,0.741" (autotuned), `targetSteamTemp` 145, `targetWaterTemp` 80, `temperatureOffset` 8, `pressureScaling` 16, `standbyTimeout` 900, `timezone` America/Los_Angeles, `sunrise{Idle,Active,Finished,Error}` colors (#FF2DA0 idle pink), `sunriseExtBrightness`, `emptyTankDistance` 139 / `fullTankDistance` 3 (ToF sensor unreliable), `steamPid` (unused, single boiler), `preferredScaleSource`, `savedScale`.

## Operational patterns used (should become first-class commands)
- Read status (HTTP) / richer status (first WS `evt:status` with `ct`).
- Change mode and verify via `/api/status`.
- Flush N seconds: activate, wait N s, deactivate, clear; verify pump 0. (Runs the selected profile, so it gets recorded as a short shot in history.)
- Pull a shot: activate, stream status (time, pump %, pressure, flow, temp, phase), stop on `process.a==0`, print `evt:shot-finished-stats`.
- Wait until temp >= / <= X, then do something (e.g. flush at 90 C, autotune below 50 C).
- Monitor temperature curve for N seconds (steam warmup, overshoot analysis).
- Read ToF sensor N samples + median; write empty/full calibration.
- Profile list/show/save (from JSON file)/select/edit temp.
- Settings get (redacted)/set key=value with verification.
- Shot history list (decode SIDX).
- PID autotune with wait-for-cool and result event.

## Safety constraints (important)
- Heater is controlled only by GaggiMate (original thermostats bypassed). Never leave the machine heating unattended from a tool; long-running commands need timeouts; prefer to end in a known mode.
- Pump/flush/shot commands make hot water come out: tools must require explicit intent (e.g. `--yes`) or at least print what will happen. A human must have a cup/portafilter in place.
- Don't run the pump with an empty tank. Water level reading is unreliable.
- Never print Wi-Fi/HA passwords from settings.
