package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func profileByID(_ any, ps []map[string]any, id string) map[string]any {
	for _, p := range ps {
		if p["id"] == id {
			return p
		}
	}
	return nil
}

func TestProfilesListShow(t *testing.T) {
	d := newDev(t)
	r := cli(t, d, "profiles", "list")
	expectCode(t, r, 0)
	contains(t, r.out, "9bar", "9 Bar Espresso", "bloom", "Merry & Bright Bloom", "flush")
	var arr []any
	r = cli(t, d, "profiles", "list", "--json")
	if err := json.Unmarshal([]byte(r.out), &arr); err != nil {
		var m map[string]any
		if json.Unmarshal([]byte(r.out), &m) != nil {
			t.Fatalf("list --json not JSON: %s", r.out)
		}
	}
	r = cli(t, d, "profiles", "show", "merry")
	expectCode(t, r, 0)
	contains(t, r.out, "Fill", "Peak", "92")
	r = cli(t, d, "profiles", "show", "bloom", "--json") // id match wins over label substring
	expectCode(t, r, 0)
	if m := r.json(t); m["id"] != "bloom" || m["phases"] == nil {
		t.Errorf("show --json should be the raw profile: %v", m)
	}
	expectCode(t, cli(t, d, "profiles", "show", "latte"), ExitUsage)
	expectCode(t, cli(t, d, "profiles", "frobnicate"), ExitUsage)
	expectCode(t, cli(t, d, "profiles"), ExitUsage)
}

func TestProfilesSelect(t *testing.T) {
	d := newDev(t)
	expectCode(t, cli(t, d, "profiles", "select", "merry"), 0)
	d.Mu.Lock()
	sel := profileByID(nil, d.Profiles, "bloom")["selected"]
	d.Mu.Unlock()
	if sel != true {
		t.Error("bloom not selected")
	}
}

func TestProfilesSaveFromFile(t *testing.T) {
	d := newDev(t)
	dir := t.TempDir()
	exp := cli(t, d, "profiles", "show", "9bar", "--json")
	expectCode(t, exp, 0)
	var p map[string]any
	json.Unmarshal([]byte(exp.out), &p)
	p["label"] = "9 Bar Hotter"
	p["temperature"] = 95.0
	b, _ := json.Marshal(p)
	f := filepath.Join(dir, "p.json")
	os.WriteFile(f, b, 0o644)

	r := cli(t, d, "profiles", "save", f, "--dry-run")
	expectCode(t, r, 0)
	if strings.Contains(strings.Join(d.Got(), " "), "req:profiles:save") {
		t.Fatal("dry-run saved")
	}
	expectCode(t, cli(t, d, "profiles", "save", f), 0) // overwrite by id
	d.Mu.Lock()
	n := len(d.Profiles)
	got := profileByID(nil, d.Profiles, "9bar")
	d.Mu.Unlock()
	if n != 3 || got["label"] != "9 Bar Hotter" || got["temperature"] != 95.0 {
		t.Errorf("overwrite: n=%d %v", n, got)
	}
	r = cli(t, d, "profiles", "save", f, "--new", "--select", "--json")
	expectCode(t, r, 0)
	d.Mu.Lock()
	n = len(d.Profiles)
	newest := d.Profiles[n-1]
	d.Mu.Unlock()
	if n != 4 || newest["id"] == "9bar" || newest["selected"] != true {
		t.Errorf("--new --select: n=%d %v", n, newest)
	}

	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{"label":"x","temperature":150,"phases":[]}`), 0o644)
	r = cli(t, d, "profiles", "save", bad)
	expectCode(t, r, ExitUsage)
	os.WriteFile(bad, []byte(`not json`), 0o644)
	expectCode(t, cli(t, d, "profiles", "save", bad), ExitUsage)
	expectCode(t, cli(t, d, "profiles", "save", filepath.Join(dir, "missing.json")), ExitFailure)

	// stdin
	r = runCLI(t, d, string(b), false, "profiles", "save", "-", "--dry-run")
	expectCode(t, r, 0)
}

func TestProfilesSetTemp(t *testing.T) {
	d := newDev(t)
	r := cli(t, d, "profiles", "set-temp", "merry", "94")
	expectCode(t, r, 0)
	d.Mu.Lock()
	p := profileByID(nil, d.Profiles, "bloom")
	d.Mu.Unlock()
	if p["temperature"] != 94.0 {
		t.Errorf("temperature = %v", p["temperature"])
	}
	for _, ph := range p["phases"].([]any) {
		if ph.(map[string]any)["temperature"] != 94.0 {
			t.Errorf("phase temp equal to old temp should follow: %v", ph)
		}
	}
	expectCode(t, cli(t, d, "profiles", "set-temp", "merry", "130"), ExitUsage)
	expectCode(t, cli(t, d, "profiles", "set-temp", "merry", "hot"), ExitUsage)
}

func TestProfilesFavoriteDeleteExport(t *testing.T) {
	d := newDev(t)
	expectCode(t, cli(t, d, "profiles", "favorite", "merry", "--off"), 0)
	d.Mu.Lock()
	fav := profileByID(nil, d.Profiles, "bloom")["favorite"]
	d.Mu.Unlock()
	if fav != false || !strings.Contains(strings.Join(d.Got(), " "), "req:profiles:unfavorite") {
		t.Errorf("favorite=%v got=%v", fav, d.Got())
	}

	expectCode(t, cli(t, d, "profiles", "delete", "merry"), ExitRefused)
	expectCode(t, cli(t, d, "profiles", "delete", "merry", "--yes"), 0)
	d.Mu.Lock()
	n := len(d.Profiles)
	d.Mu.Unlock()
	if n != 2 {
		t.Errorf("profiles after delete = %d", n)
	}
	out := filepath.Join(t.TempDir(), "all.json")
	expectCode(t, cli(t, d, "profiles", "export", "--out", out), 0)
	var arr []map[string]any
	b, _ := os.ReadFile(out)
	if err := json.Unmarshal(b, &arr); err != nil || len(arr) != 2 {
		t.Errorf("export: %v %d", err, len(arr))
	}
}
