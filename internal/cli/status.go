package cli

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"gaggictl/gaggimate"
)

func init() {
	register(&command{name: "status", summary: "show machine status (HTTP quick + WebSocket rich)", run: cmdStatus, usage: `gaggictl status [--quick] [--raw] [--json]
  --quick   only GET /api/status (mode, target temp, current temp)
  --raw     include the merged raw evt:status map in --json output`})
	register(&command{name: "watch", summary: "stream status for a bounded duration (one line or JSONL per sample)", run: cmdWatch, usage: `gaggictl watch [--duration 60s] [--interval 1s] [--changes] [--events] [--json]
  --duration D   how long to watch (default 60s, max 2h)
  --interval D   print at most one line per interval (0 = every status frame)
  --changes      only print when mode/target/pressure/pump/process/warnings change
  --events       also print non-status events (evt:shot-finished-stats, ...)
  --json         JSON Lines output (one object per line)`})
	register(&command{name: "wait-temp", summary: "wait until temperature is >= or <= a value", run: cmdWaitTemp, usage: `gaggictl wait-temp (--ge C | --le C) [--max-wait 15m] [--interval 2s] [--mode brew]
  exits 0 when reached, 3 on timeout, 4 if --mode is given and the machine leaves that mode`})
	register(&command{name: "mode", summary: "set mode standby|brew|steam|water (heating modes need --yes) and verify", run: cmdMode, usage: `gaggictl mode <standby|brew|steam|water|0-4> [--yes]
  standby never needs confirmation; brew/steam/water turn the heater on and need --yes.
  Verifies the new mode via /api/status.`})
	register(&command{name: "stop", summary: "stop any running shot/flush (deactivate + clear); optionally go to standby", run: cmdStop, usage: `gaggictl stop [--standby]
  Always safe: sends req:process:deactivate, req:flush:stop and req:process:clear, then verifies the pump is off.`})
}

func fmtMode(m *int) string {
	if m == nil {
		return "?"
	}
	return gaggimate.ModeName(*m)
}

func procString(p *gaggimate.Process) string {
	if p == nil {
		return "idle"
	}
	st := "finished"
	if p.Active == 1 {
		st = "active"
	}
	return fmt.Sprintf("%s %s %q %.1fs", p.State, st, p.Label, p.ElapsedMs/1000)
}

func cmdStatus(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("status")
	quick := fs.Bool("quick", false, "")
	raw := fs.Bool("raw", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	qs, err := a.Client().Status(octx)
	if err != nil {
		return err
	}
	out := map[string]any{"ok": true, "host": a.Host, "mode": qs.Mode, "modeName": gaggimate.ModeName(qs.Mode),
		"targetTemp": qs.TargetTemp, "currentTemp": round(qs.CurrentTemp, 2)}
	if *quick {
		if a.JSON {
			return a.printJSON(out)
		}
		a.outf("mode %s (%d)  temp %.1f / %.0f °C\n", gaggimate.ModeName(qs.Mode), qs.Mode, qs.CurrentTemp, qs.TargetTemp)
		return nil
	}
	s, m, werr := a.richStatus(ctx)
	if werr != nil {
		a.warn("websocket status unavailable: %v\n", werr)
		if a.JSON {
			out["wsError"] = werr.Error()
			return a.printJSON(out)
		}
		a.outf("mode %s (%d)  temp %.1f / %.0f °C\n", gaggimate.ModeName(qs.Mode), qs.Mode, qs.CurrentTemp, qs.TargetTemp)
		return nil
	}
	if a.JSON {
		out["pressure"] = round(s.Pressure, 2)
		out["flow"] = round(s.Flow, 2)
		out["pumpPower"] = s.PumpPower
		out["heaterPower"] = s.HeaterPower
		out["waterLevel"] = s.WaterLevel
		out["tof"] = s.ToF
		out["weight"] = s.CurrentWeight
		out["scaleConnected"] = s.BluetoothScale
		out["selectedProfile"] = s.SelectedProfile
		out["selectedProfileId"] = s.SelectedID
		out["process"] = s.Process
		out["system"] = s.System
		out["activeWarnings"] = nonNil(s.ActiveWarnings())
		out["link"] = s.Link
		out["rssi"] = s.RSSI
		if *raw {
			out["raw"] = m
		}
		return a.printJSON(out)
	}
	a.outf("Mode:     %s (%d)\n", gaggimate.ModeName(qs.Mode), qs.Mode)
	a.outf("Temp:     %.1f °C (target %.0f)\n", qs.CurrentTemp, qs.TargetTemp)
	a.outf("Pressure: %.2f bar   Flow: %.2f ml/s   Pump: %.0f%%   Heater: %.0f%%\n", s.Pressure, s.Flow, s.PumpPower, s.HeaterPower)
	a.outf("Profile:  %s (%s)\n", s.SelectedProfile, s.SelectedID)
	scale := "no scale"
	if s.BluetoothScale {
		scale = fmt.Sprintf("scale %.1f g", s.CurrentWeight)
	}
	a.outf("Water:    %.0f%% (ToF %.0f mm, unreliable)   %s\n", s.WaterLevel, s.ToF, scale)
	sys := "?"
	if s.System != nil {
		sys = s.System.State
		if s.System.Message != "" {
			sys += " (" + s.System.Message + ")"
		}
	}
	a.outf("System:   %s   Link: %s rssi %.0f\n", sys, s.Link, s.RSSI)
	a.outf("Process:  %s\n", procString(s.Process))
	w := s.ActiveWarnings()
	if len(w) == 0 {
		a.outf("Warnings: none\n")
	} else {
		a.outf("Warnings: %s\n", strings.Join(w, ", "))
	}
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func round(f float64, d int) float64 {
	p := math.Pow(10, float64(d))
	return math.Round(f*p) / p
}

// richStatus connects to the WS and returns the merged status after the first
// full frame (plus a short settle period so static fields arrive too).
func (a *App) richStatus(ctx context.Context) (gaggimate.Status, map[string]any, error) {
	ctx, cancel := a.opCtx(ctx)
	defer cancel()
	w, err := a.WS(ctx)
	if err != nil {
		return gaggimate.Status{}, nil, err
	}
	defer w.Close()
	if _, _, err := w.WaitStatus(ctx); err != nil {
		return gaggimate.Status{}, nil, err
	}
	// The device sends static fields (profile, warnings) in separate frames.
	settle, c2 := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer c2()
	for {
		_, m, _ := w.StatusState()
		if _, ok := m["puid"]; ok {
			if _, ok := m["warn"]; ok {
				break
			}
		}
		if _, _, err := w.NextStatus(settle); err != nil {
			break
		}
	}
	s, m, _ := w.StatusState()
	return s, m, nil
}

func compactRecord(s gaggimate.Status) map[string]any {
	rec := map[string]any{
		"t": time.Now().Format(time.RFC3339Nano), "mode": s.Mode, "ct": round(s.CurrentTemp, 2), "tt": s.TargetTemp,
		"pr": round(s.Pressure, 2), "fl": round(s.Flow, 2), "pw": s.PumpPower, "hp": s.HeaterPower,
		"wl": s.WaterLevel, "tof": s.ToF, "cw": s.CurrentWeight, "process": s.Process, "warn": nonNil(s.ActiveWarnings()),
	}
	if s.System != nil {
		rec["sys"] = s.System.State
	}
	return rec
}

func compactLine(s gaggimate.Status) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %-7s %5.1f/%-3.0f°C %5.2fbar %5.2fml/s pump%3.0f%% heat%3.0f%%", ts(time.Now()), fmtMode(s.Mode),
		s.CurrentTemp, s.TargetTemp, s.Pressure, s.Flow, s.PumpPower, s.HeaterPower)
	if s.CurrentWeight != 0 {
		fmt.Fprintf(&b, " %.1fg", s.CurrentWeight)
	}
	if s.Process != nil {
		fmt.Fprintf(&b, " [%s]", procString(s.Process))
	}
	if s.System != nil && s.System.State != "" && s.System.State != "ready" {
		fmt.Fprintf(&b, " sys:%s", s.System.State)
	}
	if w := s.ActiveWarnings(); len(w) > 0 {
		fmt.Fprintf(&b, " warn:%s", strings.Join(w, ","))
	}
	return b.String()
}

func changeKey(s gaggimate.Status) string {
	p := ""
	if s.Process != nil {
		p = fmt.Sprintf("%d%s%s", s.Process.Active, s.Process.State, s.Process.Label)
	}
	return fmt.Sprintf("%s|%v|%.1f|%.0f|%s|%v", fmtMode(s.Mode), s.TargetTemp, s.Pressure, s.PumpPower, p, s.ActiveWarnings())
}

func cmdWatch(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("watch")
	dur := fs.Duration("duration", 60*time.Second, "")
	interval := fs.Duration("interval", time.Second, "")
	changes := fs.Bool("changes", false, "")
	events := fs.Bool("events", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if err := capDuration("duration", *dur, 2*time.Hour); err != nil {
		return err
	}
	w, err := a.WS(ctx)
	if err != nil {
		return err
	}
	defer w.Close()
	sub := w.Subscribe("evt:", "res:")
	defer sub.Close()
	deadline := time.Now().Add(*dur)
	wctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var last time.Time
	lastKey := ""
	minT, maxT, maxP := math.Inf(1), math.Inf(-1), 0.0
	n := 0
	silence := time.NewTimer(a.Timeout)
	defer silence.Stop()
	for {
		select {
		case <-wctx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !a.JSON && n > 0 {
				a.progress("watched %s: %d samples, temp %.1f..%.1f °C, max pressure %.2f bar\n", dur.String(), n, minT, maxT, maxP)
			}
			return nil
		case <-silence.C:
			return timeoutErr("no messages from device for %s", a.Timeout)
		case msg, ok := <-sub.C:
			if !ok {
				return fmt.Errorf("connection closed: %v", w.Err())
			}
			silence.Reset(a.Timeout)
			if msg.Type != "evt:status" {
				if *events {
					if a.JSON {
						a.jsonLine(map[string]any{"t": msg.At.Format(time.RFC3339Nano), "event": msg.Type, "data": msg.Fields})
					} else {
						a.outf("%s %s %s\n", ts(msg.At), msg.Type, truncate(string(msg.Raw), 300))
					}
				}
				continue
			}
			if _, ok := msg.Fields["ct"]; !ok {
				continue
			}
			s, _, _ := w.StatusState()
			n++
			minT, maxT, maxP = math.Min(minT, s.CurrentTemp), math.Max(maxT, s.CurrentTemp), math.Max(maxP, s.Pressure)
			if *changes {
				k := changeKey(s)
				if k == lastKey {
					continue
				}
				lastKey = k
			} else if *interval > 0 && time.Since(last) < *interval {
				continue
			}
			last = time.Now()
			if a.JSON {
				a.jsonLine(compactRecord(s))
			} else {
				a.outf("%s\n", compactLine(s))
			}
		}
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// waitTemp polls /api/status until cond holds. Returns final status.
func (a *App) waitTemp(ctx context.Context, ge, le *float64, maxWait time.Duration, requireMode *int) (gaggimate.QuickStatus, error) {
	deadline := time.Now().Add(maxWait)
	var lastPrint time.Time
	var qs gaggimate.QuickStatus
	failures := 0
	for {
		octx, cancel := a.opCtx(ctx)
		s, err := a.Client().Status(octx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return qs, ctx.Err()
			}
			failures++
			if failures >= 5 {
				return qs, fmt.Errorf("status polling failed %d times: %w", failures, err)
			}
		} else {
			failures = 0
			qs = s
			if requireMode != nil && s.Mode != *requireMode {
				return qs, verifyErr("machine left %s mode (now %s)", gaggimate.ModeName(*requireMode), gaggimate.ModeName(s.Mode))
			}
			if (ge != nil && s.CurrentTemp >= *ge) || (le != nil && s.CurrentTemp <= *le) {
				return qs, nil
			}
			if time.Since(lastPrint) >= 10*time.Second {
				lastPrint = time.Now()
				target := ""
				if ge != nil {
					target = fmt.Sprintf(">= %.1f", *ge)
				} else {
					target = fmt.Sprintf("<= %.1f", *le)
				}
				a.progress("%s temp %.1f °C (waiting for %s, mode %s, target %.0f)\n", ts(time.Now()), s.CurrentTemp, target, gaggimate.ModeName(s.Mode), s.TargetTemp)
			}
		}
		if time.Now().After(deadline) {
			return qs, timeoutErr("temperature condition not reached within %s (last %.1f °C)", maxWait, qs.CurrentTemp)
		}
		// never sleep past the deadline; poll once more right at it
		if err := sleepCtx(ctx, min(a.PollInterval, time.Until(deadline)+time.Millisecond)); err != nil {
			return qs, err
		}
	}
}

func cmdWaitTemp(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("wait-temp")
	ge := fs.Float64("ge", math.NaN(), "")
	le := fs.Float64("le", math.NaN(), "")
	maxWait := fs.Duration("max-wait", 15*time.Minute, "")
	interval := fs.Duration("interval", 2*time.Second, "")
	mode := fs.String("mode", "", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var gp, lp *float64
	if !math.IsNaN(*ge) {
		gp = ge
	}
	if !math.IsNaN(*le) {
		lp = le
	}
	if (gp == nil) == (lp == nil) {
		return usageErr("exactly one of --ge or --le is required")
	}
	if err := capDuration("max-wait", *maxWait, 2*time.Hour); err != nil {
		return err
	}
	if *interval > 0 {
		a.PollInterval = *interval
	}
	var rm *int
	if *mode != "" {
		m, err := gaggimate.ParseMode(*mode)
		if err != nil {
			return usageErr("%v", err)
		}
		rm = &m
	}
	start := time.Now()
	qs, err := a.waitTemp(ctx, gp, lp, *maxWait, rm)
	if a.JSON {
		res := map[string]any{"ok": err == nil, "currentTemp": round(qs.CurrentTemp, 2), "targetTemp": qs.TargetTemp,
			"mode": qs.Mode, "waitedSeconds": round(time.Since(start).Seconds(), 1)}
		_ = a.printJSON(addErr(res, err))
		if err != nil {
			fmt.Fprintf(a.Err, "gaggictl wait-temp: %v\n", err)
			return &silentErr{err}
		}
		return nil
	}
	if err != nil {
		return err
	}
	a.outf("reached %.1f °C after %s\n", qs.CurrentTemp, time.Since(start).Round(time.Second))
	return nil
}

// silentErr carries an exit code for errors already reported.
type silentErr struct{ err error }

func (e *silentErr) Error() string { return e.err.Error() }
func (e *silentErr) Unwrap() error { return e.err }

func cmdMode(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("mode")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("expected exactly one mode")
	}
	m, err := gaggimate.ParseMode(pos[0])
	if err != nil {
		return usageErr("%v", err)
	}
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	cur, err := a.Client().Status(octx)
	if err != nil {
		return err
	}
	if m != gaggimate.ModeStandby && cur.Mode != m {
		if m == gaggimate.ModeGrind {
			return refuse("grind mode is not supported on this machine")
		}
		plan := fmt.Sprintf("Switching mode %s -> %s: the heater will turn on and stay on until standby or the standby timeout.", gaggimate.ModeName(cur.Mode), gaggimate.ModeName(m))
		if m == gaggimate.ModeSteam {
			plan += "\nSteam mode heats the boiler to the steam setpoint (~145 °C). Switch back to brew/standby when done."
		}
		if err := a.confirm(plan); err != nil {
			return err
		}
	}
	qs, err := a.setMode(ctx, m)
	if err != nil {
		return err
	}
	if a.JSON {
		return a.printJSON(map[string]any{"ok": true, "mode": qs.Mode, "modeName": gaggimate.ModeName(qs.Mode), "previousMode": cur.Mode, "targetTemp": qs.TargetTemp, "currentTemp": round(qs.CurrentTemp, 2)})
	}
	a.outf("mode %s (verified)  temp %.1f / %.0f °C\n", gaggimate.ModeName(qs.Mode), qs.CurrentTemp, qs.TargetTemp)
	return nil
}

// setMode sends req:change-mode and verifies via /api/status.
func (a *App) setMode(ctx context.Context, m int) (gaggimate.QuickStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, a.Timeout+5*time.Second)
	defer cancel()
	w, err := a.WS(ctx)
	if err != nil {
		return gaggimate.QuickStatus{}, err
	}
	defer w.Close()
	if err := w.Send(ctx, map[string]any{"tp": "req:change-mode", "mode": m}); err != nil {
		return gaggimate.QuickStatus{}, err
	}
	return a.verifyMode(ctx, m)
}

func (a *App) verifyMode(ctx context.Context, m int) (gaggimate.QuickStatus, error) {
	var qs gaggimate.QuickStatus
	vctx, vcancel := context.WithTimeout(ctx, a.VerifyWait)
	defer vcancel()
	for i := 0; ; i++ {
		if err := sleepCtx(vctx, a.shortPoll()); err != nil {
			if ctx.Err() != nil {
				return qs, ctx.Err()
			}
			return qs, verifyErr("mode did not change to %s (still %s)", gaggimate.ModeName(m), gaggimate.ModeName(qs.Mode))
		}
		var err error
		octx, cancel := a.opCtx(ctx)
		qs, err = a.Client().Status(octx)
		cancel()
		if err == nil && qs.Mode == m {
			return qs, nil
		}
	}
}

func cmdStop(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("stop")
	standby := fs.Bool("standby", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	ctx2, cancel := context.WithTimeout(ctx, a.Timeout+5*time.Second)
	defer cancel()
	w, err := a.WS(ctx2)
	if err != nil {
		return err
	}
	defer w.Close()
	for _, tp := range []string{"req:process:deactivate", "req:flush:stop", "req:process:clear"} {
		if err := w.SendType(ctx2, tp); err != nil {
			return err
		}
		_ = sleepCtx(ctx2, a.shortPoll())
	}
	var s gaggimate.Status
	ok := false
	for ctx2.Err() == nil {
		s, _, err = w.NextStatus(ctx2)
		if err != nil {
			break
		}
		if _, _, got := w.StatusState(); got && !s.ProcessActive() && s.PumpPower == 0 {
			ok = true
			break
		}
	}
	if !ok {
		return verifyErr("pump/process still active after stop (pump %.0f%%, process %s)", s.PumpPower, procString(s.Process))
	}
	res := map[string]any{"ok": true, "pumpPower": s.PumpPower, "process": s.Process}
	if *standby {
		qs, err := a.setMode(ctx, gaggimate.ModeStandby)
		if err != nil {
			return err
		}
		res["mode"] = qs.Mode
	}
	if a.JSON {
		return a.printJSON(res)
	}
	a.outf("stopped: pump %.0f%%, process %s\n", s.PumpPower, procString(s.Process))
	if *standby {
		a.outf("mode standby (verified)\n")
	}
	return nil
}
