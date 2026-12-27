package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"gaggictl/gaggimate"
)

func init() {
	register(&command{name: "profiles", summary: "list/show/select/save/set-temp/delete/export brew profiles", run: cmdProfiles, usage: `gaggictl profiles list [--json]
gaggictl profiles show <ID|LABEL> [--json]           (--json prints the exact profile object)
gaggictl profiles select <ID|LABEL>                   (verified)
gaggictl profiles save <FILE|-> [--new] [--select] [--dry-run]
    FILE is a profile JSON object (or {"profile":{...}}). With an "id" that exists the
    profile is overwritten; --new drops the id and creates a copy. Validated before saving.
gaggictl profiles set-temp <ID|LABEL> <CELSIUS>       (also updates phase temps equal to the old temp)
gaggictl profiles favorite <ID|LABEL> [--off]
gaggictl profiles delete <ID|LABEL> --yes
gaggictl profiles export [--out FILE]                 (all profiles as a JSON array)
IDs match exactly; otherwise a case-insensitive label or unique label substring is used.`})
}

func cmdProfiles(ctx context.Context, a *App, args []string) error {
	if len(args) == 0 {
		return usageErr("missing subcommand")
	}
	sub, rest := args[0], args[1:]
	fs := a.newFlags("profiles " + sub)
	newFlag := fs.Bool("new", false, "")
	selectFlag := fs.Bool("select", false, "")
	dry := fs.Bool("dry-run", false, "")
	off := fs.Bool("off", false, "")
	out := fs.String("out", "", "")
	pos, err := parse(fs, rest)
	if err != nil {
		return err
	}
	need := map[string]int{"list": 0, "export": 0, "show": 1, "select": 1, "save": 1, "set-temp": 2, "delete": 1, "favorite": 1}
	n, ok := need[sub]
	if !ok {
		return usageErr("unknown profiles subcommand %q", sub)
	}
	if len(pos) != n {
		return usageErr("profiles %s expects %d argument(s)", sub, n)
	}
	if sub == "save" && *dry {
		// validate offline
		p, err := readProfile(a, pos[0])
		if err != nil {
			return err
		}
		if err := p.Validate(); err != nil {
			return usageErr("invalid profile: %v", err)
		}
		a.say("profile %q is valid (%d phases, %.0fs, %.0f °C)\n", p.Label(), len(p.Phases()), p.TotalDuration(), p.Temperature())
		if a.JSON {
			return a.printJSON(map[string]any{"ok": true, "valid": true, "profile": p})
		}
		return nil
	}
	w, err := a.WS(ctx)
	if err != nil {
		return err
	}
	defer w.Close()
	octx, cancel := a.opCtx(ctx)
	defer cancel()
	list, err := w.ListProfiles(octx)
	if err != nil {
		return err
	}
	find := func(q string) (gaggimate.Profile, error) {
		p, err := gaggimate.FindProfile(list, q)
		if err != nil {
			return nil, usageErr("%v", err)
		}
		return p, nil
	}
	switch sub {
	case "list":
		if a.JSON {
			type row struct {
				ID          string   `json:"id"`
				Label       string   `json:"label"`
				Type        string   `json:"type"`
				Temperature float64  `json:"temperature"`
				Dose        float64  `json:"dose"`
				Selected    bool     `json:"selected"`
				Favorite    bool     `json:"favorite"`
				Utility     bool     `json:"utility"`
				Phases      int      `json:"phases"`
				DurationS   float64  `json:"totalDurationS"`
				Targets     []string `json:"targetTypes"`
			}
			rows := []row{}
			for _, p := range list {
				rows = append(rows, row{p.ID(), p.Label(), p.Type(), p.Temperature(), p.Dose(), p.Selected(), p.Favorite(), p.Utility(), len(p.Phases()), p.TotalDuration(), nonNil(p.TargetTypes())})
			}
			return a.printJSON(rows)
		}
		tw := tabwriter.NewWriter(a.Out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "SEL\tID\tLABEL\tTYPE\tTEMP\tDOSE\tPHASES\tSECS\tTARGETS")
		for _, p := range list {
			mark := ""
			if p.Selected() {
				mark = "*"
			}
			if p.Favorite() {
				mark += "f"
			}
			if p.Utility() {
				mark += "u"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%.0f\t%.0f\t%d\t%.0f\t%s\n", mark, p.ID(), p.Label(), p.Type(), p.Temperature(), p.Dose(), len(p.Phases()), p.TotalDuration(), strings.Join(p.TargetTypes(), ","))
		}
		tw.Flush()
		fmt.Fprintln(a.Out, "(* selected, f favorite, u utility)")
		return nil
	case "export":
		var wr io.Writer = a.Out
		if *out != "" {
			f, err := os.Create(*out)
			if err != nil {
				return err
			}
			defer f.Close()
			wr = f
		}
		enc := json.NewEncoder(wr)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(list); err != nil {
			return err
		}
		if *out != "" {
			a.progress("wrote %d profiles to %s\n", len(list), *out)
		}
		return nil
	case "show":
		p, err := find(pos[0])
		if err != nil {
			return err
		}
		if a.JSON {
			return a.printJSON(p)
		}
		printProfile(a.Out, p)
		return nil
	case "select":
		p, err := find(pos[0])
		if err != nil {
			return err
		}
		if err := w.SelectProfile(octx, p.ID()); err != nil {
			return err
		}
		if err := verifySelected(octx, w, p.ID()); err != nil {
			return err
		}
		if a.JSON {
			return a.printJSON(map[string]any{"ok": true, "selected": p.ID(), "label": p.Label()})
		}
		a.outf("selected %q (%s), %.0f °C (verified)\n", p.Label(), p.ID(), p.Temperature())
		return nil
	case "save":
		p, err := readProfile(a, pos[0])
		if err != nil {
			return err
		}
		if *newFlag {
			delete(p, "id")
		}
		if err := p.Validate(); err != nil {
			return usageErr("invalid profile: %v", err)
		}
		action := "created"
		if id := p.ID(); id != "" {
			if _, err := gaggimate.FindProfile(list, id); err == nil && hasID(list, id) {
				action = "overwrote"
			}
		}
		saved, err := w.SaveProfile(octx, p)
		if err != nil {
			return err
		}
		loaded, err := w.LoadProfile(octx, saved.ID())
		if err != nil {
			return verifyErr("saved but could not re-load profile %s: %v", saved.ID(), err)
		}
		if loaded.Label() != p.Label() || loaded.Temperature() != p.Temperature() || len(loaded.Phases()) != len(p.Phases()) {
			return verifyErr("re-loaded profile differs from what was saved")
		}
		if *selectFlag {
			if err := w.SelectProfile(octx, saved.ID()); err != nil {
				return err
			}
			if err := verifySelected(octx, w, saved.ID()); err != nil {
				return err
			}
		}
		if a.JSON {
			return a.printJSON(map[string]any{"ok": true, "action": action, "id": saved.ID(), "selected": *selectFlag, "profile": loaded})
		}
		a.outf("%s profile %q id %s (verified)%s\n", action, loaded.Label(), saved.ID(), map[bool]string{true: ", selected", false: ""}[*selectFlag])
		return nil
	case "set-temp":
		p, err := find(pos[0])
		if err != nil {
			return err
		}
		t, err := strconv.ParseFloat(pos[1], 64)
		if err != nil || t < 20 || t > 100 {
			return usageErr("temperature must be a number between 20 and 100")
		}
		full, err := w.LoadProfile(octx, p.ID())
		if err != nil {
			return err
		}
		old := full.Temperature()
		full["temperature"] = t
		changed := 0
		var others []string
		for _, ph := range full.Phases() {
			pt, _ := ph["temperature"].(float64)
			switch {
			case pt == old:
				ph["temperature"] = t
				changed++
			case pt != 0:
				others = append(others, fmt.Sprintf("%v=%.0f", ph["name"], pt))
			}
		}
		if err := full.Validate(); err != nil {
			return usageErr("invalid profile after edit: %v", err)
		}
		if _, err := w.SaveProfile(octx, full); err != nil {
			return err
		}
		loaded, err := w.LoadProfile(octx, p.ID())
		if err != nil {
			return err
		}
		if loaded.Temperature() != t {
			return verifyErr("temperature is %.1f after save, want %.1f", loaded.Temperature(), t)
		}
		if len(others) > 0 {
			a.warn("phases with their own temperature were left unchanged: %s\n", strings.Join(others, ", "))
		}
		if a.JSON {
			return a.printJSON(map[string]any{"ok": true, "id": p.ID(), "oldTemperature": old, "temperature": t, "phasesUpdated": changed})
		}
		a.outf("%q: temperature %.1f -> %.1f °C (%d phase temps updated, verified)\n", p.Label(), old, t, changed)
		return nil
	case "favorite":
		p, err := find(pos[0])
		if err != nil {
			return err
		}
		if err := w.SetFavorite(octx, p.ID(), !*off); err != nil {
			return err
		}
		a.say("%q favorite=%v\n", p.Label(), !*off)
		if a.JSON {
			return a.printJSON(map[string]any{"ok": true, "id": p.ID(), "favorite": !*off})
		}
		return nil
	case "delete":
		p, err := find(pos[0])
		if err != nil {
			return err
		}
		if p.Selected() {
			return refuse("%q is the selected profile; select another first", p.Label())
		}
		if !a.Yes {
			return refuse("deleting profile %q (%s) is permanent; pass --yes (tip: profiles show %s --json > backup.json)", p.Label(), p.ID(), p.ID())
		}
		if err := w.DeleteProfile(octx, p.ID()); err != nil {
			return err
		}
		after, err := w.ListProfiles(octx)
		if err != nil {
			return err
		}
		if hasID(after, p.ID()) {
			return verifyErr("profile %s still present after delete", p.ID())
		}
		if a.JSON {
			return a.printJSON(map[string]any{"ok": true, "deleted": p.ID()})
		}
		a.outf("deleted %q (%s)\n", p.Label(), p.ID())
		return nil
	}
	return nil
}

func hasID(ps []gaggimate.Profile, id string) bool {
	for _, p := range ps {
		if p.ID() == id {
			return true
		}
	}
	return false
}

func verifySelected(ctx context.Context, w *gaggimate.WS, id string) error {
	list, err := w.ListProfiles(ctx)
	if err != nil {
		return err
	}
	if sp := gaggimate.SelectedProfile(list); sp == nil || sp.ID() != id {
		return verifyErr("profile %s is not selected after select", id)
	}
	return nil
}

func readProfile(a *App, path string) (gaggimate.Profile, error) {
	var b []byte
	var err error
	if path == "-" {
		if a.In == nil {
			return nil, usageErr("no stdin")
		}
		b, err = io.ReadAll(io.LimitReader(a.In, 1<<20))
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	p, err := gaggimate.ParseProfileJSON(b)
	if err != nil {
		return nil, usageErr("%s: %v", path, err)
	}
	return p, nil
}

func printProfile(w io.Writer, p gaggimate.Profile) {
	fmt.Fprintf(w, "%s (%s)  type %s  %.0f °C  dose %.1f g", p.Label(), p.ID(), p.Type(), p.Temperature(), p.Dose())
	if p.Selected() {
		fmt.Fprint(w, "  [selected]")
	}
	fmt.Fprintln(w)
	if d := p.Description(); d != "" {
		fmt.Fprintf(w, "  %s\n", d)
	}
	t := 0.0
	for i, ph := range p.Phases() {
		dur, _ := ph["duration"].(float64)
		fmt.Fprintf(w, "  %d. %-12v %-11v %4.0fs  (t=%3.0f..%3.0fs)  pump %s", i+1, ph["name"], ph["phase"], dur, t, t+dur, pumpString(ph["pump"]))
		t += dur
		if tr, ok := ph["transition"].(map[string]any); ok {
			if typ, _ := tr["type"].(string); typ != "" && typ != "instant" {
				fmt.Fprintf(w, "  %s over %vs", typ, tr["duration"])
			}
		}
		if pt, ok := ph["temperature"].(float64); ok && pt != 0 {
			fmt.Fprintf(w, "  %.0f °C", pt)
		}
		if ts, ok := ph["targets"].([]any); ok && len(ts) > 0 {
			var parts []string
			for _, x := range ts {
				m, _ := x.(map[string]any)
				op := ">="
				if m["operator"] == "lte" {
					op = "<="
				}
				parts = append(parts, fmt.Sprintf("%v%s%v", m["type"], op, m["value"]))
			}
			fmt.Fprintf(w, "  stop: %s", strings.Join(parts, " | "))
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "  total max %.0fs\n", t)
}

func pumpString(v any) string {
	switch p := v.(type) {
	case float64:
		return fmt.Sprintf("%.0f%%", p)
	case map[string]any:
		if p["target"] == "flow" {
			return fmt.Sprintf("flow %v ml/s (max %v bar)", p["flow"], p["pressure"])
		}
		return fmt.Sprintf("%v bar", p["pressure"])
	}
	return fmt.Sprint(v)
}
