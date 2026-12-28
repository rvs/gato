<p align="center"><img src="docs/logo.png" alt="gato logo" width="256"></p>

# gato

`gato` (GAggia TOol) is command-line control for a [GaggiMate](https://gaggimate.eu)-equipped Gaggia
Classic: status, heating, shots, flushes, steam, profiles, settings, shot
history decoding, water-level sensor and PID autotune — over the machine's
local HTTP + WebSocket API. Single static Go binary, one dependency
(`github.com/coder/websocket`).

```sh
go build -o gato ./cmd/gato && install gato ~/.local/bin/
export GAGGIMATE_HOST=192.168.86.158

gato status
gato mode brew --yes && gato wait-temp --ge 92
gato shot --yes --profile "9 Bar Espresso"
gato history show 7 --samples
gato stop --standby
```

Everything supports `--json`; pump and heater commands require `--yes` (or an
interactive confirmation) and always stop the pump on exit, timeout or Ctrl-C.
Run `gato help <command>` for details.

See [AGENTS.md](AGENTS.md) for the full command reference, safety rules,
exit codes and device quirks. Tests (`go test ./...`) run against a fake device
and real captured shot logs; they never touch the machine.
