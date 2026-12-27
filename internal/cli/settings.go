package cli

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gaggictl/gaggimate"
)

func init() {
	register(&command{name: "settings", summary: "get (secrets redacted) / set key=value (verified) device settings", run: cmdSettings, usage: `gaggictl settings get [KEY...] [--json]
gaggictl settings set KEY=VALUE [KEY=VALUE...] [--force] [--dry-run]
  Secrets (wifiPassword, apPassword, haPassword, ...) are always shown as ***.
  set only accepts keys the device already reports (unless --force); setting
  secret keys requires --force and their values are never echoed.
  Booleans accept true/false/1/0/on/off. Every write is re-read and verified.`})
	register(&command{name: "led", summary: "show or set the sunrise LED strip colors/brightness", run: cmdLED, usage: `gaggictl led [--json]
gaggictl led set [idle=#RRGGBB] [active=#RRGGBB] [finished=#RRGGBB] [error=#RRGGBB] [brightness=0-255|N%]
  idle = standby/idle color, active = brewing, finished = shot done, error = fault.`})
	register(&command{name: "water", summary: "read the ToF water-level sensor (median of N samples) or calibrate empty/full", run: cmdWater, usage: `gaggictl water [read] [--samples 20] [--json]
gaggictl water calibrate empty|full [--samples 30] [--dry-run]
  calibrate writes emptyTankDistance / fullTankDistance (mm) from the median ToF reading.
  Do it with the tank actually empty (or full). The sensor is noisy/unreliable: never rely on it
  alone before running the pump.`})
}

func cmdSettings(ctx context.Context, a *App, args []string) error {
	if len(args) == 0 {
		return usageErr("missing subcommand (get|set)")
	}
	sub := args[0]
	fs := a.newFlags("settings " + sub)
	force := fs.Bool("force", false, "")
	dry := fs.Bool("dry-run", false, "")
	pos, err := parse(fs, args[1:])
	if err != nil {
		return err
	}
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	switch sub {
	case "get":
		s, err := a.Client().GetSettings(octx)
		if err != nil {
			return err
		}
		r := s.Redacted()
		keys := r.Keys()
		if len(pos) > 0 {
			keys = nil
			for _, k := range pos {
				if _, ok := r[k]; !ok {
					return usageErr("unknown setting %q%s", k, suggest(k, r.Keys()))
				}
				keys = append(keys, k)
			}
		}
		if a.JSON {
			sel := gaggimate.Settings{}
			for _, k := range keys {
				sel[k] = r[k]
			}
			return a.printJSON(sel)
		}
		if len(pos) == 1 {
			a.outf("%s\n", gaggimate.FormatSettingValue(r[keys[0]]))
			return nil
		}
		for _, k := range keys {
			a.outf("%s=%s\n", k, gaggimate.FormatSettingValue(r[k]))
		}
		return nil
	case "set":
		if len(pos) == 0 {
			return usageErr("expected KEY=VALUE pairs")
		}
		cur, err := a.Client().GetSettings(octx)
		if err != nil {
			return err
		}
		kv := map[string]string{}
		for _, p := range pos {
			k, v, ok := strings.Cut(p, "=")
			if !ok || k == "" {
				return usageErr("bad pair %q (want KEY=VALUE)", p)
			}
			old, exists := cur[k]
			if !exists && !*force {
				return usageErr("unknown setting %q%s (use --force to send anyway)", k, suggest(k, cur.Keys()))
			}
			if gaggimate.IsSecretKey(k) && !*force {
				return refuse("%s is a secret; changing it can disconnect the device - pass --force if you really mean it", k)
			}
			if _, isObj := old.(map[string]any); isObj {
				return refuse("%s is a structured/read-only value and cannot be set", k)
			}
			kv[k] = gaggimate.NormalizeSettingInput(old, v)
		}
		if *dry {
			return a.reportSettingChanges(cur, cur, kv, true)
		}
		if _, err := a.Client().SetSettings(octx, kv); err != nil {
			return err
		}
		return a.verifySettings(ctx, cur, kv)
	default:
		return usageErr("unknown settings subcommand %q", sub)
	}
}

// verifySettings re-reads settings and checks each written key.
func (a *App) verifySettings(ctx context.Context, before gaggimate.Settings, kv map[string]string) error {
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	after, err := a.Client().GetSettings(octx)
	if err != nil {
		return fmt.Errorf("written, but re-reading settings failed: %w", err)
	}
	return a.reportSettingChanges(before, after, kv, false)
}

func (a *App) reportSettingChanges(before, after gaggimate.Settings, kv map[string]string, dry bool) error {
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var failed []string
	type change struct {
		Key      string `json:"key"`
		Old      any    `json:"old"`
		New      any    `json:"new"`
		Wanted   string `json:"wanted"`
		Verified bool   `json:"verified"`
	}
	var changes []change
	for _, k := range keys {
		secret := gaggimate.IsSecretKey(k)
		c := change{Key: k, Old: before[k], New: after[k], Wanted: kv[k]}
		if !dry {
			c.Verified = gaggimate.SettingMatches(after[k], kv[k])
			if !c.Verified {
				failed = append(failed, k)
			}
		}
		if secret {
			c.Old, c.New, c.Wanted = "***", "***", "***"
		}
		changes = append(changes, c)
	}
	var failErr error
	if len(failed) > 0 {
		failErr = verifyErr("settings not applied: %s", strings.Join(failed, ", "))
	}
	if a.JSON {
		_ = a.printJSON(addErr(map[string]any{"ok": true, "dryRun": dry, "changes": changes}, failErr))
	} else {
		for _, c := range changes {
			switch {
			case dry:
				a.outf("would set %s: %s -> %s\n", c.Key, gaggimate.FormatSettingValue(c.Old), c.Wanted)
			case c.Verified:
				a.outf("%s: %s -> %s (verified)\n", c.Key, gaggimate.FormatSettingValue(c.Old), gaggimate.FormatSettingValue(c.New))
			default:
				a.outf("%s: NOT applied (device reports %s, wanted %s)\n", c.Key, gaggimate.FormatSettingValue(c.New), c.Wanted)
			}
		}
	}
	if failErr != nil {
		err := failErr
		if a.JSON {
			fmt.Fprintf(a.Err, "gaggictl: %v\n", err)
			return &silentErr{err}
		}
		return err
	}
	return nil
}

func suggest(k string, keys []string) string {
	lk := strings.ToLower(k)
	var m []string
	for _, c := range keys {
		lc := strings.ToLower(c)
		if strings.Contains(lc, lk) || strings.Contains(lk, lc) {
			m = append(m, c)
		}
	}
	if len(m) == 0 || len(m) > 8 {
		return ""
	}
	return " (did you mean: " + strings.Join(m, ", ") + "?)"
}

var ledKeys = map[string]string{"idle": "sunriseIdle", "active": "sunriseActive", "finished": "sunriseFinished", "error": "sunriseError", "brightness": "sunriseExtBrightness"}
var hexColor = regexp.MustCompile(`^#?[0-9a-fA-F]{6}$`)

func cmdLED(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("led")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	cur, err := a.Client().GetSettings(octx)
	if err != nil {
		return err
	}
	if len(pos) == 0 || pos[0] == "get" {
		out := map[string]any{}
		for short, k := range ledKeys {
			out[short] = cur[k]
		}
		if a.JSON {
			return a.printJSON(out)
		}
		for _, s := range []string{"idle", "active", "finished", "error"} {
			a.outf("%-10s %v\n", s, out[s])
		}
		b, _ := cur["sunriseExtBrightness"].(float64)
		a.outf("%-10s %.0f (%.0f%%)\n", "brightness", b, b/255*100)
		return nil
	}
	if pos[0] != "set" || len(pos) < 2 {
		return usageErr("usage: gaggictl led set idle=#RRGGBB ...")
	}
	kv := map[string]string{}
	for _, p := range pos[1:] {
		k, v, ok := strings.Cut(p, "=")
		key, known := ledKeys[strings.ToLower(k)]
		if !ok || !known {
			return usageErr("bad argument %q (want idle|active|finished|error|brightness=VALUE)", p)
		}
		if key == "sunriseExtBrightness" {
			n, err := parseBrightness(v)
			if err != nil {
				return usageErr("%v", err)
			}
			kv[key] = strconv.Itoa(n)
			continue
		}
		if !hexColor.MatchString(v) {
			return usageErr("%s: color must be #RRGGBB", k)
		}
		kv[key] = "#" + strings.ToUpper(strings.TrimPrefix(v, "#"))
	}
	if _, err := a.Client().SetSettings(octx, kv); err != nil {
		return err
	}
	return a.verifySettings(ctx, cur, kv)
}

func parseBrightness(v string) (int, error) {
	if strings.HasSuffix(v, "%") {
		f, err := strconv.ParseFloat(strings.TrimSuffix(v, "%"), 64)
		if err != nil || f < 0 || f > 100 {
			return 0, fmt.Errorf("brightness percent must be 0-100%%")
		}
		return int(math.Round(f / 100 * 255)), nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 255 {
		return 0, fmt.Errorf("brightness must be 0-255 or N%%")
	}
	return n, nil
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// tofSamples collects n ToF readings from evt:status frames.
func (a *App) tofSamples(ctx context.Context, n int) ([]float64, gaggimate.Status, error) {
	w, err := a.WS(ctx)
	if err != nil {
		return nil, gaggimate.Status{}, err
	}
	defer w.Close()
	sub := w.Subscribe("evt:status")
	defer sub.Close()
	ctx, cancel := context.WithTimeout(ctx, a.Timeout+time.Duration(n)*time.Second)
	defer cancel()
	var vals []float64
	for len(vals) < n {
		select {
		case <-ctx.Done():
			if len(vals) > 0 {
				s, _, _ := w.StatusState()
				a.warn("only got %d of %d samples\n", len(vals), n)
				return vals, s, nil
			}
			return nil, gaggimate.Status{}, timeoutErr("no ToF readings received (is the water-level sensor installed?)")
		case m, ok := <-sub.C:
			if !ok {
				return nil, gaggimate.Status{}, fmt.Errorf("connection closed: %v", w.Err())
			}
			if v, ok := m.Fields["tof"].(float64); ok {
				vals = append(vals, v)
			}
		}
	}
	s, _, _ := w.StatusState()
	return vals, s, nil
}

func levelPercent(empty, full, d float64) float64 {
	if empty <= full {
		return math.NaN()
	}
	p := (empty - d) / (empty - full) * 100
	return math.Max(0, math.Min(100, p))
}

func cmdWater(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("water")
	samples := fs.Int("samples", 0, "")
	dry := fs.Bool("dry-run", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	sub := "read"
	if len(pos) > 0 {
		sub = pos[0]
	}
	if sub != "read" && sub != "calibrate" {
		return usageErr("unknown water subcommand %q", sub)
	}
	var which string
	if sub == "calibrate" {
		if len(pos) != 2 || (pos[1] != "empty" && pos[1] != "full") {
			return usageErr("usage: gaggictl water calibrate empty|full")
		}
		which = pos[1]
	}
	n := *samples
	if n == 0 {
		n = 20
		if sub == "calibrate" {
			n = 30
		}
	}
	if n < 1 || n > 500 {
		return usageErr("--samples must be 1-500")
	}
	octx, cancel := a.opCtx(ctx)
	set, err := a.Client().GetSettings(octx)
	cancel()
	if err != nil {
		return err
	}
	empty, _ := set["emptyTankDistance"].(float64)
	full, _ := set["fullTankDistance"].(float64)
	vals, st, err := a.tofSamples(ctx, n)
	if err != nil {
		return err
	}
	med := median(vals)
	mn, mx := math.Inf(1), math.Inf(-1)
	for _, v := range vals {
		mn, mx = math.Min(mn, v), math.Max(mx, v)
	}
	if sub == "read" {
		pct := levelPercent(empty, full, med)
		if a.JSON {
			out := map[string]any{"ok": true, "samples": vals, "median": med, "min": mn, "max": mx,
				"emptyTankDistance": empty, "fullTankDistance": full, "deviceLevelPercent": st.WaterLevel}
			if !math.IsNaN(pct) {
				out["levelPercentFromMedian"] = round(pct, 1)
			}
			return a.printJSON(out)
		}
		a.outf("ToF samples (mm): %v\n", vals)
		a.outf("median %.1f mm (min %.0f, max %.0f)   calibration: empty %.0f mm, full %.0f mm\n", med, mn, mx, empty, full)
		if !math.IsNaN(pct) {
			a.outf("level ~%.0f%% from median (device reports %.0f%%) - sensor is unreliable\n", pct, st.WaterLevel)
		}
		return nil
	}
	key := "emptyTankDistance"
	if which == "full" {
		key = "fullTankDistance"
	}
	newVal := strconv.Itoa(int(math.Round(med)))
	if mx-mn > 20 {
		a.warn("readings vary a lot (%.0f..%.0f mm); calibration may be poor\n", mn, mx)
	}
	ne, nf := empty, full
	if which == "empty" {
		ne = math.Round(med)
	} else {
		nf = math.Round(med)
	}
	if ne <= nf {
		a.warn("after this change empty (%.0f mm) <= full (%.0f mm); recalibrate the other end\n", ne, nf)
	}
	kv := map[string]string{key: newVal}
	if *dry {
		return a.reportSettingChanges(set, set, kv, true)
	}
	octx, cancel = a.opCtx(ctx)
	defer cancel()
	if _, err := a.Client().SetSettings(octx, kv); err != nil {
		return err
	}
	return a.verifySettings(ctx, set, kv)
}
