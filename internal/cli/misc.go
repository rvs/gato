package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"gaggictl/gaggimate"
)

func init() {
	register(&command{name: "autotune", summary: "PID autotune: wait for the boiler to cool, start, await the result - needs --yes", run: cmdAutotune, usage: `gaggictl autotune --yes [--below 50] [--max-cool 60m] [--time 120] [--samples 6] [--wattage 1350] [--max 30m] [--apply]
  Switches to standby and waits until the boiler is <= --below °C, then sends req:autotune-start.
  The heater runs at full power during the test. Prints the new "Kp,Ki,Kd,Kff" and whether the
  device's pid setting now matches; --apply writes it to settings if it does not.
  On timeout/interrupt the machine is put into standby.`})
	register(&command{name: "scale", summary: "Bluetooth scale: info, list, scan, connect, forget, tare", run: cmdScale, usage: `gaggictl scale info|list [--json]
gaggictl scale scan [--wait 10s]
gaggictl scale connect <UUID>
gaggictl scale forget
gaggictl scale tare`})
	register(&command{name: "raw", summary: "send a raw WebSocket message (advanced; non-read-only types need --yes)", run: cmdRaw, usage: `gaggictl raw <req:TYPE> ['{"json":"params"}'] [--no-wait]
  Sends {"tp":TYPE,"rid":...,...params} and prints the matching res: frame.
  --no-wait sends fire-and-forget (no rid). Only a few read-only types run without --yes.`})
	register(&command{name: "version", summary: "print version", run: func(ctx context.Context, a *App, args []string) error {
		pos, err := parse(a.newFlags("version"), args)
		if err != nil {
			return err
		}
		if len(pos) > 0 {
			return usageErr("version takes no arguments")
		}
		if a.JSON {
			return a.printJSON(map[string]any{"version": Version})
		}
		a.outf("gaggictl %s\n", Version)
		return nil
	}, usage: "gaggictl version"})
}

func cmdAutotune(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("autotune")
	below := fs.Float64("below", 50, "")
	maxCool := fs.Duration("max-cool", 60*time.Minute, "")
	testTime := fs.Int("time", 120, "")
	samples := fs.Int("samples", 6, "")
	wattage := fs.Int("wattage", 1350, "")
	maxRun := fs.Duration("max", 30*time.Minute, "")
	apply := fs.Bool("apply", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if *testTime < 30 || *testTime > 300 || *samples < 4 || *samples > 20 || *wattage < 300 || *wattage > 1500 {
		return usageErr("--time 30-300, --samples 4-20, --wattage 300-1500")
	}
	if err := capDuration("max-cool", *maxCool, 3*time.Hour); err != nil {
		return err
	}
	if err := capDuration("max", *maxRun, time.Hour); err != nil {
		return err
	}
	octx, cancel := a.opCtx(ctx)
	qs, err := a.Client().Status(octx)
	cancel()
	if err != nil {
		return err
	}
	plan := fmt.Sprintf("AUTOTUNE: runs the heater at full power to measure the boiler (test %ds, %d samples, %d W).\n  boiler now %.1f °C, mode %s; will wait in standby until <= %.0f °C (max %s), then run (max %s).\n  Stay near the machine; it ends in standby on timeout/interrupt.",
		*testTime, *samples, *wattage, qs.CurrentTemp, gaggimate.ModeName(qs.Mode), *below, *maxCool, *maxRun)
	if err := a.confirm(plan); err != nil {
		return err
	}
	octx, cancel = a.opCtx(ctx)
	before, err := a.Client().GetSettings(octx)
	cancel()
	if err != nil {
		return err
	}
	oldPID, _ := before["pid"].(string)
	if qs.CurrentTemp > *below {
		if qs.Mode != gaggimate.ModeStandby {
			if _, err := a.setMode(ctx, gaggimate.ModeStandby); err != nil {
				return err
			}
			a.progress("switched to standby to cool down\n")
		}
		st := gaggimate.ModeStandby
		if _, err := a.waitTemp(ctx, nil, below, *maxCool, &st); err != nil {
			return err
		}
	}
	w, err := a.WS(ctx)
	if err != nil {
		return err
	}
	defer w.Close()
	sub := w.Subscribe("evt:autotune-result", "evt:autotune-failed", "evt:status")
	defer sub.Close()
	safeStandby := func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = w.Send(c, map[string]any{"tp": "req:change-mode", "mode": gaggimate.ModeStandby})
	}
	sctx, cancel := a.opCtx(ctx)
	err = w.Send(sctx, map[string]any{"tp": "req:autotune-start", "time": *testTime, "samples": *samples, "wattage": *wattage})
	cancel()
	if err != nil {
		return err
	}
	start := time.Now()
	a.progress("%s autotune started\n", ts(start))
	deadline := time.NewTimer(*maxRun)
	defer deadline.Stop()
	silence := time.NewTimer(a.Timeout * 3)
	defer silence.Stop()
	var lastPrint time.Time
	for {
		select {
		case <-ctx.Done():
			safeStandby()
			return ctx.Err()
		case <-deadline.C:
			safeStandby()
			return timeoutErr("no autotune result within %s; machine set to standby", *maxRun)
		case <-silence.C:
			safeStandby()
			return timeoutErr("device went silent; standby sent")
		case m, ok := <-sub.C:
			if !ok {
				return fmt.Errorf("connection lost during autotune: %v", w.Err())
			}
			silence.Reset(a.Timeout * 3)
			switch m.Type {
			case "evt:autotune-failed":
				safeStandby()
				return verifyErr("device reported autotune failure; machine set to standby")
			case "evt:autotune-result":
				pid := fmt.Sprint(m.Fields["pid"])
				return a.autotuneDone(ctx, pid, oldPID, *apply, time.Since(start))
			case "evt:status":
				if time.Since(lastPrint) >= 15*time.Second {
					if _, ok := m.Fields["ct"]; ok {
						lastPrint = time.Now()
						s, _, _ := w.StatusState()
						sys := ""
						if s.System != nil {
							sys = s.System.State + " " + s.System.Message
						}
						a.progress("%s %5.0fs temp %.1f °C heater %.0f%% %s\n", ts(time.Now()), time.Since(start).Seconds(), s.CurrentTemp, s.HeaterPower, strings.TrimSpace(sys))
					}
				}
			}
		}
	}
}

func (a *App) autotuneDone(ctx context.Context, pid, oldPID string, apply bool, took time.Duration) error {
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	after, err := a.Client().GetSettings(octx)
	if err != nil {
		return err
	}
	cur, _ := after["pid"].(string)
	saved := gaggimate.SettingMatches(cur, pid) || pidEqual(cur, pid)
	applied := false
	if !saved && apply {
		if _, err := a.Client().SetSettings(octx, map[string]string{"pid": pid}); err != nil {
			return err
		}
		if s2, err := a.Client().GetSettings(octx); err == nil {
			cur, _ = s2["pid"].(string)
			applied = pidEqual(cur, pid)
		}
	}
	if a.JSON {
		return a.printJSON(map[string]any{"ok": true, "pid": pid, "previousPid": oldPID, "settingsPid": cur, "savedByDevice": saved, "applied": applied, "tookSeconds": round(took.Seconds(), 0)})
	}
	a.outf("autotune result: %s (took %s)\n  previous pid: %s\n  settings pid: %s\n", pid, took.Round(time.Second), oldPID, cur)
	switch {
	case saved:
		a.outf("  device already saved the new PID\n")
	case applied:
		a.outf("  applied to settings (verified)\n")
	default:
		a.outf("  not saved; apply with: gaggictl settings set pid=%s\n", pid)
	}
	return nil
}

func pidEqual(a, b string) bool {
	pa, pb := strings.Split(a, ","), strings.Split(b, ",")
	if len(pa) != len(pb) {
		return false
	}
	for i := range pa {
		if !gaggimate.SettingMatches(strings.TrimSpace(pa[i]), strings.TrimSpace(pb[i])) {
			return false
		}
	}
	return true
}

func cmdScale(ctx context.Context, a *App, args []string) error {
	if len(args) == 0 {
		return usageErr("missing subcommand")
	}
	sub := args[0]
	fs := a.newFlags("scale " + sub)
	wait := fs.Duration("wait", 10*time.Second, "")
	pos, err := parse(fs, args[1:])
	if err != nil {
		return err
	}
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	c := a.Client()
	show := func(v any) error {
		if a.JSON {
			return a.printJSON(v)
		}
		b, _ := json.MarshalIndent(v, "", "  ")
		a.outf("%s\n", b)
		return nil
	}
	switch sub {
	case "info", "list":
		var v any
		if err := c.GetJSON(octx, "/api/scales/"+sub, &v); err != nil {
			return err
		}
		return show(v)
	case "scan":
		w, err := a.WS(octx)
		if err != nil {
			return err
		}
		defer w.Close()
		subs := w.Subscribe("evt:scale:scan:complete")
		defer subs.Close()
		if err := c.PostForm(octx, "/api/scales/scan", url.Values{}, nil); err != nil {
			return err
		}
		a.progress("scanning (up to %s)...\n", *wait)
		select {
		case <-subs.C:
		case <-time.After(*wait):
		case <-ctx.Done():
			return ctx.Err()
		}
		var v any
		lctx, c2 := a.opCtx(ctx)
		defer c2()
		if err := c.GetJSON(lctx, "/api/scales/list", &v); err != nil {
			return err
		}
		return show(v)
	case "connect":
		if len(pos) != 1 {
			return usageErr("scale connect expects a UUID (see gaggictl scale list)")
		}
		w, err := a.WS(octx)
		if err != nil {
			return err
		}
		defer w.Close()
		subs := w.Subscribe("evt:scale:connect:success", "evt:scale:connect:error")
		defer subs.Close()
		if err := c.PostForm(octx, "/api/scales/connect", url.Values{"uuid": {pos[0]}}, nil); err != nil {
			return err
		}
		select {
		case m := <-subs.C:
			if m.Type == "evt:scale:connect:error" {
				return verifyErr("scale connect failed: %v", m.Fields["reason"])
			}
		case <-octx.Done():
			return timeoutErr("no connect result within %s", a.Timeout)
		}
		a.say("scale connected\n")
		if a.JSON {
			return a.printJSON(map[string]any{"ok": true})
		}
		return nil
	case "forget":
		if err := c.PostForm(octx, "/api/scales/forget", url.Values{}, nil); err != nil {
			return err
		}
		a.say("saved scale forgotten\n")
		return nil
	case "tare":
		w, err := a.WS(octx)
		if err != nil {
			return err
		}
		defer w.Close()
		if err := w.SendType(octx, "req:scale:tare"); err != nil {
			return err
		}
		a.say("tare sent\n")
		return nil
	}
	return usageErr("unknown scale subcommand %q", sub)
}

// Read-only request types that raw may send without --yes.
var rawReadOnly = map[string]bool{"req:profiles:list": true, "req:profiles:load": true, "req:history:notes:get": true}

func cmdRaw(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("raw")
	noWait := fs.Bool("no-wait", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 {
		return usageErr("expected TYPE [JSON]")
	}
	tp := pos[0]
	if !strings.HasPrefix(tp, "req:") {
		return usageErr("type must start with req:")
	}
	params := map[string]any{}
	if len(pos) == 2 {
		if err := json.Unmarshal([]byte(pos[1]), &params); err != nil {
			return usageErr("params must be a JSON object: %v", err)
		}
	}
	if !rawReadOnly[tp] && !a.Yes {
		return refuse("%s may change machine state; pass --yes", tp)
	}
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	w, err := a.WS(octx)
	if err != nil {
		return err
	}
	defer w.Close()
	if *noWait {
		params["tp"] = tp
		if err := w.Send(octx, params); err != nil {
			return err
		}
		a.say("sent %s\n", tp)
		if a.JSON {
			return a.printJSON(map[string]any{"ok": true, "sent": tp})
		}
		return nil
	}
	r, err := w.Request(octx, tp, params, nil)
	if err != nil && len(r.Raw) == 0 {
		return err
	}
	var v any
	_ = json.Unmarshal(r.Raw, &v)
	if pe := a.printJSON(v); pe != nil {
		return pe
	}
	return err
}
