package cli

import (
	"context"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"text/tabwriter"
	"time"

	"gaggictl/gaggimate"
)

func init() {
	register(&command{name: "history", summary: "list shot history (SIDX index) and decode shot logs (.slog)", run: cmdHistory, usage: `gaggictl history list [--limit 20] [--all] [--json]   (--all includes deleted entries)
gaggictl history show <ID> [--samples] [--every 1s] [--json]
gaggictl history export <ID> --out FILE.slog        (raw binary)
gaggictl history delete <ID> --yes`})
}

func optf(p *float64, f string) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprintf(f, *p)
}

func cmdHistory(ctx context.Context, a *App, args []string) error {
	if len(args) == 0 {
		return usageErr("missing subcommand (list|show|export|delete)")
	}
	sub := args[0]
	fs := a.newFlags("history " + sub)
	limit := fs.Int("limit", 20, "")
	all := fs.Bool("all", false, "")
	samples := fs.Bool("samples", false, "")
	every := fs.Duration("every", time.Second, "")
	out := fs.String("out", "", "")
	pos, err := parse(fs, args[1:])
	if err != nil {
		return err
	}
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	switch sub {
	case "list":
		if len(pos) != 0 {
			return usageErr("history list takes no arguments")
		}
		if *limit < 0 {
			return usageErr("--limit must be >= 0 (0 = all)")
		}
		idx, err := a.Client().History(octx, *limit)
		if err != nil {
			return err
		}
		entries := []gaggimate.IndexEntry{}
		for _, e := range idx.Entries {
			if e.Deleted && !*all {
				continue
			}
			entries = append(entries, e)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Timestamp > entries[j].Timestamp })
		if *limit > 0 && len(entries) > *limit {
			entries = entries[:*limit]
		}
		if a.JSON {
			return a.printJSON(map[string]any{"header": idx.Header, "entries": entries})
		}
		tw := tabwriter.NewWriter(a.Out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tTIME\tPROFILE\tSECS\tMAXBAR\tAVGFLOW\tAVGTEMP\tGRAMS\tFLAGS")
		for _, e := range entries {
			flags := ""
			if !e.Completed {
				flags += "incomplete "
			}
			if e.Deleted {
				flags += "deleted "
			}
			if e.HasNotes {
				flags += "notes "
			}
			if e.Rating > 0 {
				flags += fmt.Sprintf("rating=%d", e.Rating)
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%.1f\t%s\t%s\t%s\t%s\t%s\n", e.ID, time.Unix(int64(e.Timestamp), 0).Format("2006-01-02 15:04"), e.ProfileName,
				float64(e.DurationMs)/1000, optf(e.MaxPressure, "%.1f"), optf(e.AvgFlow, "%.2f"), optf(e.AvgTemp, "%.1f"), optf(e.Volume, "%.1f"), flags)
		}
		tw.Flush()
		return nil
	case "show", "export":
		if len(pos) != 1 {
			return usageErr("history %s expects a shot ID", sub)
		}
		id, err := strconv.ParseUint(pos[0], 10, 32)
		if err != nil {
			return usageErr("bad shot id %q", pos[0])
		}
		if sub == "export" {
			if *out == "" {
				return usageErr("--out FILE is required")
			}
			b, err := a.Client().GetBytes(octx, gaggimate.ShotLogPath(uint32(id)))
			if err != nil {
				return err
			}
			if !gaggimate.IsShotLog(b) {
				return fmt.Errorf("shot %d: response is not a shot log", id)
			}
			if err := os.WriteFile(*out, b, 0o644); err != nil {
				return err
			}
			a.say("wrote %d bytes to %s\n", len(b), *out)
			if a.JSON {
				return a.printJSON(map[string]any{"ok": true, "bytes": len(b), "file": *out})
			}
			return nil
		}
		l, _, err := a.Client().ShotLog(octx, uint32(id))
		if err != nil {
			return fmt.Errorf("shot %d: %w", id, err)
		}
		if a.JSON {
			if !*samples {
				cp := *l
				cp.Samples = nil
				return a.printJSON(map[string]any{"id": id, "log": cp, "summary": gaggimate.Summarize(l), "sampleCount": len(l.Samples)})
			}
			return a.printJSON(map[string]any{"id": id, "log": l, "summary": gaggimate.Summarize(l)})
		}
		printShotLog(a, uint32(id), l, *samples, *every)
		return nil
	case "delete":
		if len(pos) != 1 {
			return usageErr("history delete expects a shot ID")
		}
		id, err := strconv.ParseUint(pos[0], 10, 32)
		if err != nil {
			return usageErr("bad shot id %q", pos[0])
		}
		if !a.Yes {
			return refuse("deleting shot %d is permanent; pass --yes", id)
		}
		w, err := a.WS(octx)
		if err != nil {
			return err
		}
		defer w.Close()
		if _, err := w.Request(octx, "req:history:delete", map[string]any{"id": id}, nil); err != nil {
			return err
		}
		a.say("deleted shot %d\n", id)
		if a.JSON {
			return a.printJSON(map[string]any{"ok": true, "deleted": id})
		}
		return nil
	}
	return usageErr("unknown history subcommand %q", sub)
}

func printShotLog(a *App, id uint32, l *gaggimate.ShotLog, samples bool, every time.Duration) {
	sm := gaggimate.Summarize(l)
	a.outf("shot %d: %q (%s) at %s\n", id, l.ProfileName, l.ProfileID, time.Unix(int64(l.Timestamp), 0).Format("2006-01-02 15:04:05"))
	a.outf("  duration %.1fs, %d samples @ %dms, log v%d%s\n", sm.DurationS, sm.Samples, l.SampleIntervalMs, l.Version, map[bool]string{true: " (incomplete)", false: ""}[l.Incomplete])
	a.outf("  max pressure %.1f bar after 3s (%.1f incl. start spike), avg pump flow %.2f ml/s, avg temp %.1f °C\n", sm.MaxPressureAfter3s, sm.MaxPressure, sm.AvgFlow, sm.AvgTemp)
	if sm.PumpedMl > 0 {
		a.outf("  pumped %.0f ml (estimated from pump, not a scale)\n", sm.PumpedMl)
	}
	if sm.FinalWeight > 0 {
		a.outf("  weight %.1f g\n", sm.FinalWeight)
	}
	if sm.SkippedLeadingPhases > 0 {
		a.outf("  skipped %d leading phase(s) at t=0 (start-of-shot pressure spike can trip pressure targets)\n", sm.SkippedLeadingPhases)
	}
	for _, p := range l.Phases {
		t := 0.0
		if p.SampleIndex < len(l.Samples) {
			t = l.Samples[p.SampleIndex].Values["t"] / 1000
		}
		a.outf("  phase %d %-14q from %5.1fs  (%s)\n", p.Phase+1, p.Name, t, p.ReasonLabel)
	}
	if l.Version >= 5 {
		a.outf("  ended by: %s\n", l.FinalExitLabel)
	}
	if !samples {
		return
	}
	tw := tabwriter.NewWriter(a.Out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "t(s)\tphase\tbar\ttgt\tml/s\ttgt\tpuck\t°C\tg\tml\t")
	last := -1e9
	for i, s := range l.Samples {
		v := s.Values
		if v["t"]-last < float64(every.Milliseconds()) && i != len(l.Samples)-1 {
			continue
		}
		last = v["t"]
		fmt.Fprintf(tw, "%.1f\t%s\t%.2f\t%.1f\t%.2f\t%.2f\t%.2f\t%.1f\t%.1f\t%.0f\t\n", v["t"]/1000, s.PhaseName, v["cp"], v["tp"], v["fl"], v["tf"], v["pf"], v["ct"], v["v"], math.Max(v["wp"], v["ev"]))
	}
	tw.Flush()
}
