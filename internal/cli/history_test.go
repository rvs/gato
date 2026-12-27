package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHistoryList(t *testing.T) {
	d := newDev(t)
	r := cli(t, d, "history", "list")
	expectCode(t, r, 0)
	contains(t, r.out, "41", "9 Bar Espresso", "30.5")
	notContains(t, r.out, "\n40 ") // deleted hidden by default
	r = cli(t, d, "history", "list", "--all", "--json")
	expectCode(t, r, 0)
	if n := len(r.json(t)["entries"].([]any)); n != 2 {
		t.Errorf("--all entries = %d", n)
	}
}

func TestHistoryShowRealLog(t *testing.T) {
	d := newDev(t)
	d.Slogs[7] = fixture(t, "000007.slog")
	r := cli(t, d, "history", "show", "7", "--samples", "--every", "10s")
	expectCode(t, r, 0)
	contains(t, r.out, "Merry & Bright Bloom", "40.5s", "162 samples",
		"pumped 77 ml",                   // from wp, not ev
		"9.1 bar after 3s", "16.0 incl.", // spike called out
		`"Soak"`, "Decline", "ended by: Duration",
		"skipped 1 leading phase") // Fill tripped by the spike
	// samples table: ml column uses wp; last row is always printed
	contains(t, r.out, "40.2", "77")
	r = cli(t, d, "history", "show", "7", "--json")
	expectCode(t, r, 0)
	sum := r.json(t)["summary"].(map[string]any)
	if sum["pumpedMl"] != 77.1 || sum["skippedLeadingPhases"] != 1.0 || sum["startSpike"] != true {
		t.Errorf("summary = %v", sum)
	}
}

func TestHistoryShowMissingIsError(t *testing.T) {
	d := newDev(t)
	r := cli(t, d, "history", "show", "999")
	expectCode(t, r, ExitFailure)
	contains(t, r.errOut, "999")
	expectCode(t, cli(t, d, "history", "show", "abc"), ExitUsage)
	expectCode(t, cli(t, d, "history", "show"), ExitUsage)
}

func TestHistoryExportAndDelete(t *testing.T) {
	d := newDev(t)
	raw := fixture(t, "000008.slog")
	d.Slogs[8] = raw
	out := filepath.Join(t.TempDir(), "s.slog")
	expectCode(t, cli(t, d, "history", "export", "8", "--out", out), 0)
	if b, _ := os.ReadFile(out); len(b) != len(raw) {
		t.Errorf("exported %d bytes, want %d", len(b), len(raw))
	}
	r := cli(t, d, "history", "delete", "8")
	expectCode(t, r, ExitRefused)
	if len(d.Got()) != 0 {
		t.Errorf("refused delete still sent %v", d.Got())
	}
	expectCode(t, cli(t, d, "history", "delete", "8", "--yes"), 0)
	contains(t, d.Got()[len(d.Got())-1], "req:history:delete")
}
