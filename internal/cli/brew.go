package cli

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"gaggictl/gaggimate"
)

func init() {
	register(&command{name: "flush", summary: "run the pump for N seconds (group head flush) - needs --yes", run: cmdFlush, usage: `gaggictl flush [SECONDS] --yes [--min-temp C] [--max-wait 10m] [--ignore-warnings] [--native]
  SECONDS          pump time, default 5, max 60
  --min-temp C     first wait until the boiler is at least C (e.g. 90)
  --native         use the firmware flush (req:flush:start, runs the settings' flushDuration)
                   instead of starting the selected profile and stopping it after SECONDS
  --ignore-warnings  start even if the device raises brew warnings (e.g. water level)
Requires brew mode. Hot water comes out of the group head: a cup/drip tray must be in place.
The default method is recorded in shot history as a short shot.`})
	register(&command{name: "shot", summary: "pull a shot with the selected (or given) profile, stream progress, report stats - needs --yes", run: cmdShot, usage: `gaggictl shot --yes [--profile ID|LABEL] [--max-duration D] [--force-cold] [--ignore-warnings] [--every 1s]
  --profile        select this profile first (verified)
  --max-duration   hard stop (default: profile phase total + 20s, max 3m)
  --force-cold     allow starting more than 5 °C below target
  --every D        progress line interval (default 1s; phase changes always print)
Requires brew mode. A prepared portafilter and cup must be in place. Ctrl-C stops the pump.
In --json mode progress goes to stderr and a single JSON summary is printed on stdout.`})
	commands = append(commands, &command{name: "brew", summary: "alias for shot", run: cmdShot, usage: "see gaggictl help shot"})
}

type runOpts struct {
	kind           string // "shot" or "flush"
	stopAfter      time.Duration
	maxDuration    time.Duration
	ignoreWarnings bool
	native         bool
	every          time.Duration
	startTimeout   time.Duration
}

type phaseSeen struct {
	Name   string  `json:"name"`
	StartS float64 `json:"startS"`
}

type runResult struct {
	Kind             string         `json:"kind"`
	Profile          string         `json:"profile"`
	ProfileID        string         `json:"profileId"`
	EndReason        string         `json:"endReason"` // finished | stopped | max-duration | interrupted
	DurationS        float64        `json:"durationS"`
	Phases           []phaseSeen    `json:"phases"`
	MaxPressure      float64        `json:"maxPressure"`
	MaxPressureNoSpk float64        `json:"maxPressureAfter3s"`
	AvgFlow          float64        `json:"avgFlowObserved"`
	MaxFlow          float64        `json:"maxFlow"`
	FinalWeight      float64        `json:"finalWeight"`
	StartTemp        float64        `json:"startTemp"`
	MinTemp          float64        `json:"minTemp"`
	MaxTemp          float64        `json:"maxTemp"`
	FinishedStats    map[string]any `json:"deviceStats,omitempty"`
	HistoryID        any            `json:"historyId,omitempty"`
	PumpOffVerified  bool           `json:"pumpOffVerified"`
	Warnings         []string       `json:"warnings,omitempty"`
}

// preflight checks brew mode and no active process; returns quick+rich status.
func (a *App) preflight(ctx context.Context, w *gaggimate.WS) (gaggimate.QuickStatus, gaggimate.Status, error) {
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	qs, err := a.Client().Status(octx)
	if err != nil {
		return qs, gaggimate.Status{}, err
	}
	if qs.Mode != gaggimate.ModeBrew {
		return qs, gaggimate.Status{}, refuse("machine is in %s mode; switch first with: gaggictl mode brew --yes", gaggimate.ModeName(qs.Mode))
	}
	s, _, err := w.WaitStatus(octx)
	if err != nil {
		return qs, s, err
	}
	if s.ProcessActive() {
		return qs, s, refuse("a process is already active (%s); run gaggictl stop first", procString(s.Process))
	}
	return qs, s, nil
}

func (a *App) sendStop(w *gaggimate.WS, native bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if native {
		_ = w.SendType(ctx, "req:flush:stop")
	}
	_ = w.SendType(ctx, "req:process:deactivate")
}

// runProcess starts the brew process and monitors it to completion. The pump
// is always told to stop on every exit path after activation.
func (a *App) runProcess(ctx context.Context, w *gaggimate.WS, o runOpts) (*runResult, error) {
	sub := w.Subscribe("evt:")
	defer sub.Close()
	res := &runResult{Kind: o.kind, MinTemp: math.Inf(1), MaxTemp: math.Inf(-1), Phases: []phaseSeen{}}
	if s, _, ok := w.StatusState(); ok {
		res.StartTemp = round(s.CurrentTemp, 2)
		res.Profile, res.ProfileID = s.SelectedProfile, s.SelectedID
	}

	activate := func(ignore bool) error {
		sctx, cancel := a.opCtx(ctx)
		defer cancel()
		if o.native {
			_, err := w.Request(sctx, "req:flush:start", nil, nil)
			return err
		}
		m := map[string]any{"tp": "req:process:activate"}
		if ignore {
			m["ignoreWarnings"] = true
		}
		return w.Send(sctx, m)
	}
	stopSent := false
	stop := func(reason string) {
		if res.EndReason == "" {
			res.EndReason = reason
		}
		if !stopSent {
			stopSent = true
			a.sendStop(w, o.native)
		}
	}
	defer func() {
		// Belt and braces: never leave the pump running.
		if !stopSent {
			a.sendStop(w, o.native)
		}
	}()

	if err := activate(o.ignoreWarnings); err != nil {
		stop("error") // nothing may have started, but stop anyway
		return nil, fmt.Errorf("start: %w", err)
	}
	startTimer := time.NewTimer(o.startTimeout)
	defer startTimer.Stop()
	maxTimer := time.NewTimer(o.maxDuration)
	defer maxTimer.Stop()
	var stopAfter <-chan time.Time
	silence := time.NewTimer(a.Timeout)
	defer silence.Stop()

	seenActive, finished := false, false
	var activeAt time.Time
	var lastPrint time.Time
	lastLabel := ""
	flowSum, flowN := 0.0, 0
	var grace <-chan time.Time

	for {
		select {
		case <-ctx.Done():
			stop("interrupted")
			a.progress("interrupted: pump stop sent\n")
			return res, ctx.Err()
		case <-silence.C:
			stop("connection-silent")
			return res, timeoutErr("no status from device for %s; stop sent", a.Timeout)
		case <-startTimer.C:
			if !seenActive {
				stop("did-not-start")
				return res, verifyErr("process did not start within %s", o.startTimeout)
			}
		case <-maxTimer.C:
			if !finished {
				a.progress("max duration %s reached: stopping\n", o.maxDuration)
				stop("max-duration")
			}
		case <-stopAfter:
			stopAfter = nil
			if !finished {
				stop("stopped")
			}
		case <-grace:
			return res, nil
		case msg, ok := <-sub.C:
			if !ok {
				stop("connection-lost")
				return res, fmt.Errorf("connection lost: %v (stop sent)", w.Err())
			}
			switch msg.Type {
			case "evt:brew:confirm":
				var ws []string
				if arr, ok := msg.Fields["warn"].([]any); ok {
					for _, x := range arr {
						if m, ok := x.(map[string]any); ok {
							ws = append(ws, fmt.Sprint(m["k"]))
						}
					}
				}
				res.Warnings = ws
				if o.ignoreWarnings {
					a.progress("device warnings %v: confirming (--ignore-warnings)\n", ws)
					if err := activate(true); err != nil {
						stop("error")
						return res, err
					}
					continue
				}
				cctx, cancel := a.opCtx(context.Background())
				_ = w.SendType(cctx, "req:brew:confirm:cancel")
				cancel()
				stop("refused-warnings")
				return res, refuse("device requires confirmation of warnings %v; fix them or pass --ignore-warnings", ws)
			case "evt:shot-finished-stats":
				res.FinishedStats = msg.Fields
				delete(res.FinishedStats, "tp")
			case "evt:history-shot-saved":
				res.HistoryID = msg.Fields["id"]
				if finished && o.kind == "shot" {
					grace = time.After(300 * time.Millisecond)
				}
			case "evt:status":
				silence.Reset(a.Timeout)
				_, hasProc := msg.Fields["process"]
				_, hasCT := msg.Fields["ct"]
				if !hasProc && !hasCT {
					continue
				}
				s, _, _ := w.StatusState()
				if s.ProcessActive() {
					if !seenActive {
						seenActive = true
						activeAt = time.Now()
						if o.stopAfter > 0 {
							stopAfter = time.After(o.stopAfter)
						}
						a.progress("%s started (%s)\n", o.kind, s.SelectedProfile)
					}
					el := s.Process.ElapsedMs / 1000
					if el == 0 {
						el = time.Since(activeAt).Seconds()
					}
					res.DurationS = round(el, 2)
					if hasCT {
						res.MaxPressure = math.Max(res.MaxPressure, round(s.Pressure, 2))
						if el >= 3 {
							res.MaxPressureNoSpk = math.Max(res.MaxPressureNoSpk, round(s.Pressure, 2))
						}
						res.MaxFlow = math.Max(res.MaxFlow, round(s.Flow, 2))
						if s.PumpPower > 0 {
							flowSum += s.Flow
							flowN++
						}
						res.MinTemp = math.Min(res.MinTemp, round(s.CurrentTemp, 2))
						res.MaxTemp = math.Max(res.MaxTemp, round(s.CurrentTemp, 2))
						res.FinalWeight = s.CurrentWeight
					}
					phaseChange := s.Process.Label != lastLabel
					if phaseChange {
						lastLabel = s.Process.Label
						res.Phases = append(res.Phases, phaseSeen{Name: s.Process.Label, StartS: round(el, 1)})
					}
					if hasCT && (phaseChange || time.Since(lastPrint) >= o.every) {
						lastPrint = time.Now()
						line := fmt.Sprintf("%6.1fs %-12s %5.2f bar %5.2f ml/s pump %3.0f%% %5.1f °C", el, truncate(s.Process.Label, 12), s.Pressure, s.Flow, s.PumpPower, s.CurrentTemp)
						if s.BluetoothScale {
							line += fmt.Sprintf(" %5.1f g", s.CurrentWeight)
						}
						a.progressOrSay(line + "\n")
					}
				} else if seenActive && !finished {
					finished = true
					if res.EndReason == "" {
						res.EndReason = "finished"
					}
					if s.Process != nil && s.Process.ElapsedMs > 0 {
						res.DurationS = round(s.Process.ElapsedMs/1000, 2)
					}
					stopSent = true // process ended on its own or after our stop
					wait := 2 * time.Second
					if o.kind == "shot" {
						wait = 6 * time.Second
					}
					if res.HistoryID != nil && o.kind == "shot" {
						wait = 300 * time.Millisecond
					}
					grace = time.After(wait)
				}
				if finished && hasCT && s.PumpPower == 0 && !s.ProcessActive() {
					res.PumpOffVerified = true
					// Nothing more to wait for: flushes are not saved to history.
					if o.kind != "shot" || res.HistoryID != nil {
						return res, nil
					}
				}
			}
		}
		if flowN > 0 {
			res.AvgFlow = round(flowSum/float64(flowN), 2)
		}
	}
}

// progressOrSay prints live progress: stdout in human mode, stderr in JSON mode.
func (a *App) progressOrSay(s string) {
	if a.JSON {
		a.progress("%s", s)
	} else {
		a.outf("%s", s)
	}
}

// finishProcess clears the finished state and verifies the pump is off.
func (a *App) finishProcess(w *gaggimate.WS, res *runResult) {
	ctx, cancel := context.WithTimeout(context.Background(), a.Timeout)
	defer cancel()
	_ = w.SendType(ctx, "req:process:clear")
	for i := 0; i < 20 && !res.PumpOffVerified; i++ {
		s, m, err := w.NextStatus(ctx)
		if err != nil {
			return
		}
		if _, ok := m["pw"]; ok && s.PumpPower == 0 && !s.ProcessActive() {
			res.PumpOffVerified = true
		}
	}
}

func fixInf(r *runResult) {
	if math.IsInf(r.MinTemp, 0) {
		r.MinTemp = 0
	}
	if math.IsInf(r.MaxTemp, 0) {
		r.MaxTemp = 0
	}
}

func (a *App) reportRun(res *runResult, runErr error) error {
	if res == nil {
		return runErr
	}
	fixInf(res)
	if a.JSON {
		out := map[string]any{"ok": runErr == nil && res.PumpOffVerified, "result": res}
		if runErr != nil {
			out["error"] = runErr.Error()
		}
		_ = a.printJSON(out)
	} else {
		var ph []string
		for _, p := range res.Phases {
			ph = append(ph, fmt.Sprintf("%s@%.0fs", p.Name, p.StartS))
		}
		a.outf("\n%s %s: %.1fs, profile %q\n", res.Kind, res.EndReason, res.DurationS, res.Profile)
		if len(ph) > 0 {
			a.outf("  phases:   %s\n", strings.Join(ph, ", "))
		}
		a.outf("  pressure: max %.2f bar after 3s (%.2f incl. start spike)\n", res.MaxPressureNoSpk, res.MaxPressure)
		a.outf("  flow:     avg %.2f ml/s, max %.2f ml/s (estimated)\n", res.AvgFlow, res.MaxFlow)
		a.outf("  temp:     start %.1f, range %.1f..%.1f °C\n", res.StartTemp, res.MinTemp, res.MaxTemp)
		if res.FinalWeight > 0 {
			a.outf("  weight:   %.1f g\n", res.FinalWeight)
		}
		if res.FinishedStats != nil {
			a.outf("  device:   %s\n", kvString(res.FinishedStats))
		}
		if res.HistoryID != nil {
			a.outf("  history:  id %v (gaggictl history show %v)\n", res.HistoryID, res.HistoryID)
		}
		a.outf("  pump off: %v\n", res.PumpOffVerified)
	}
	if runErr != nil {
		if a.JSON {
			fmt.Fprintf(a.Err, "gaggictl %s: %v\n", res.Kind, runErr)
			return &silentErr{runErr}
		}
		return runErr
	}
	if !res.PumpOffVerified {
		err := verifyErr("could not verify the pump stopped; check the machine (gaggictl stop)")
		if a.JSON {
			fmt.Fprintf(a.Err, "gaggictl %s: %v\n", res.Kind, err)
			return &silentErr{err}
		}
		return err
	}
	return nil
}

func cmdFlush(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("flush")
	minTemp := fs.Float64("min-temp", 0, "")
	maxWait := fs.Duration("max-wait", 10*time.Minute, "")
	ignore := fs.Bool("ignore-warnings", false, "")
	native := fs.Bool("native", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	secs := 5.0
	if len(pos) > 1 {
		return usageErr("too many arguments")
	}
	if len(pos) == 1 {
		if _, err := fmt.Sscanf(pos[0], "%g", &secs); err != nil || secs <= 0 || secs > 60 {
			return usageErr("SECONDS must be a number in (0, 60]")
		}
	}
	if err := capDuration("max-wait", *maxWait, time.Hour); err != nil {
		return err
	}
	w, err := a.WS(ctx)
	if err != nil {
		return err
	}
	defer w.Close()
	qs, s, err := a.preflight(ctx, w)
	if err != nil {
		return err
	}
	how := fmt.Sprintf("start the selected profile %q and stop it after %.0fs", s.SelectedProfile, secs)
	if *native {
		how = "run the firmware flush (duration = settings flushDuration)"
	}
	plan := fmt.Sprintf("FLUSH: will run the pump - hot water will come out of the group head.\n  method: %s\n  boiler: %.1f °C (target %.0f)", how, qs.CurrentTemp, qs.TargetTemp)
	if *minTemp > 0 {
		plan += fmt.Sprintf("\n  first waits until boiler >= %.1f °C (max %s)", *minTemp, *maxWait)
	}
	if wn := s.ActiveWarnings(); len(wn) > 0 {
		plan += "\n  active warnings: " + strings.Join(wn, ", ")
	}
	if err := a.confirm(plan); err != nil {
		return err
	}
	if *minTemp > 0 {
		brew := gaggimate.ModeBrew
		if _, err := a.waitTemp(ctx, minTemp, nil, *maxWait, &brew); err != nil {
			return err
		}
	}
	o := runOpts{kind: "flush", stopAfter: time.Duration(secs * float64(time.Second)), maxDuration: time.Duration(secs*float64(time.Second)) + 5*time.Second,
		ignoreWarnings: *ignore, native: *native, every: time.Second, startTimeout: 2 * a.VerifyWait}
	if *native {
		o.stopAfter = 0
		o.maxDuration = 65 * time.Second
	}
	res, err := a.runProcess(ctx, w, o)
	if res != nil {
		a.finishProcess(w, res)
	}
	return a.reportRun(res, err)
}

func cmdShot(ctx context.Context, a *App, args []string) error {
	fs := a.newFlags("shot")
	profile := fs.String("profile", "", "")
	maxDur := fs.Duration("max-duration", 0, "")
	forceCold := fs.Bool("force-cold", false, "")
	ignore := fs.Bool("ignore-warnings", false, "")
	every := fs.Duration("every", time.Second, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if *maxDur != 0 {
		if err := capDuration("max-duration", *maxDur, 3*time.Minute); err != nil {
			return err
		}
	}
	w, err := a.WS(ctx)
	if err != nil {
		return err
	}
	defer w.Close()
	qs, s, err := a.preflight(ctx, w)
	if err != nil {
		return err
	}
	octx, cancel := a.opCtx(ctx)
	profiles, err := w.ListProfiles(octx)
	cancel()
	if err != nil {
		return err
	}
	var prof gaggimate.Profile
	if *profile != "" {
		if prof, err = gaggimate.FindProfile(profiles, *profile); err != nil {
			return usageErr("%v", err)
		}
	} else if prof = gaggimate.SelectedProfile(profiles); prof == nil {
		return fmt.Errorf("no profile is selected")
	}
	if prof.Utility() {
		return refuse("profile %q is a utility profile (flush/descale); use gaggictl flush or the device UI", prof.Label())
	}
	if *maxDur == 0 {
		d := time.Duration(prof.TotalDuration()*float64(time.Second)) + 20*time.Second
		if d > 3*time.Minute {
			d = 3 * time.Minute
		}
		*maxDur = d
	}
	target := prof.Temperature()
	plan := fmt.Sprintf("SHOT: will pull a shot - pump runs at brew pressure through the portafilter.\n  profile: %q (%s), %.0f °C, %d phases, up to %.0fs; hard stop after %s\n  boiler: %.1f °C (target %.0f)",
		prof.Label(), prof.ID(), target, len(prof.Phases()), prof.TotalDuration(), *maxDur, qs.CurrentTemp, qs.TargetTemp)
	for _, t := range prof.TargetTypes() {
		if t == "volumetric" && !s.BluetoothScale {
			plan += "\n  NOTE: profile has volumetric (weight) targets but no scale is connected - they will be IGNORED;\n        phases run to their full durations. Stop manually with Ctrl-C / gaggictl stop."
		}
	}
	if wn := s.ActiveWarnings(); len(wn) > 0 {
		plan += "\n  active warnings: " + strings.Join(wn, ", ")
	}
	if qs.CurrentTemp < target-5 && !*forceCold {
		return refuse("boiler %.1f °C is more than 5 °C below the profile's %.0f °C; wait (gaggictl wait-temp --ge %.0f) or pass --force-cold", qs.CurrentTemp, target, target-1)
	}
	if err := a.confirm(plan); err != nil {
		return err
	}
	if prof.ID() != s.SelectedID {
		octx, cancel := a.opCtx(ctx)
		err := w.SelectProfile(octx, prof.ID())
		cancel()
		if err != nil {
			return fmt.Errorf("select profile: %w", err)
		}
		if err := a.awaitSelected(ctx, w, prof.ID()); err != nil {
			return err
		}
		a.progress("selected profile %q\n", prof.Label())
	}
	res, err := a.runProcess(ctx, w, runOpts{kind: "shot", maxDuration: *maxDur, ignoreWarnings: *ignore, every: *every, startTimeout: 2 * a.VerifyWait})
	if res != nil {
		res.Profile, res.ProfileID = prof.Label(), prof.ID()
		a.finishProcess(w, res)
	}
	return a.reportRun(res, err)
}

// awaitSelected waits until evt:status reports puid == id.
func (a *App) awaitSelected(ctx context.Context, w *gaggimate.WS, id string) error {
	ctx, cancel := a.opCtx(ctx)
	defer cancel()
	for {
		if s, _, _ := w.StatusState(); s.SelectedID == id {
			return nil
		}
		if _, _, err := w.NextStatus(ctx); err != nil {
			return verifyErr("profile %s was not reported as selected", id)
		}
	}
}

// kvString renders a map as sorted "k=v" pairs.
func kvString(m map[string]any) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%v", k, m[k])
	}
	return strings.Join(parts, " ")
}
