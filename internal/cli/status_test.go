package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestStatusHumanAndJSON(t *testing.T) {
	d := newDev(t)
	d.Mode, d.TT, d.CT = 1, 93, 92.5
	r := cli(t, d, "status")
	expectCode(t, r, 0)
	contains(t, r.out, "brew", "92.5", "93", "9 Bar Espresso", "flush") // active warning shown
	m := cli(t, d, "status", "--json").json(t)
	if m["mode"] != 1.0 || m["modeName"] != "brew" {
		t.Errorf("json = %v", m)
	}
	q := cli(t, d, "status", "--quick", "--json")
	expectCode(t, q, 0)
	if qm := q.json(t); qm["currentTemp"] != 92.5 {
		t.Errorf("quick = %v", qm)
	}
	if len(d.Got()) != 0 {
		t.Errorf("status sent WS writes: %v", d.Got())
	}
}

func TestStatusUnreachable(t *testing.T) {
	start := time.Now()
	r := cli(t, nil, "--host", "127.0.0.1:1", "--timeout", "500ms", "status")
	if r.code == 0 || time.Since(start) > 5*time.Second {
		t.Fatalf("code %d after %v", r.code, time.Since(start))
	}
	if r.errOut == "" {
		t.Error("no error message")
	}
}

func TestWatchIsBoundedAndJSONL(t *testing.T) {
	d := newDev(t)
	start := time.Now()
	r := cli(t, d, "watch", "--duration", "300ms", "--interval", "50ms", "--json")
	expectCode(t, r, 0)
	if el := time.Since(start); el > 3*time.Second {
		t.Errorf("watch took %v", el)
	}
	sc := bufio.NewScanner(strings.NewReader(r.out))
	n := 0
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %d not JSON: %q", n, sc.Text())
		}
		n++
	}
	if n < 2 {
		t.Errorf("only %d JSONL lines", n)
	}
	expectCode(t, cli(t, d, "watch", "--duration", "3h"), ExitUsage) // capped
}

func TestWaitTemp(t *testing.T) {
	d := newDev(t)
	d.CT = 80
	go func() {
		time.Sleep(150 * time.Millisecond)
		d.Mu.Lock()
		d.CT = 93.2
		d.Mu.Unlock()
	}()
	r := cli(t, d, "wait-temp", "--ge", "93", "--max-wait", "5s", "--interval", "20ms")
	expectCode(t, r, 0)
	contains(t, r.out+r.errOut, "93.2")

	r = cli(t, d, "wait-temp", "--le", "50", "--max-wait", "200ms", "--interval", "20ms")
	expectCode(t, r, ExitTimeout)

	expectCode(t, cli(t, d, "wait-temp"), ExitUsage)
	expectCode(t, cli(t, d, "wait-temp", "--ge", "1", "--le", "2"), ExitUsage)
	if len(d.Got()) != 0 {
		t.Errorf("wait-temp without --mode must not write: %v", d.Got())
	}
}

func TestModeNeedsYesForHeating(t *testing.T) {
	d := newDev(t)
	r := cli(t, d, "mode", "steam")
	expectCode(t, r, ExitRefused)
	contains(t, r.errOut, "--yes")
	if len(d.Got()) != 0 {
		t.Fatalf("refused mode change sent %v", d.Got())
	}
	// interactive confirmation
	r = runCLI(t, d, "n\n", true, "mode", "brew")
	expectCode(t, r, ExitRefused)
	r = runCLI(t, d, "y\n", true, "mode", "brew")
	expectCode(t, r, 0)
	if d.Mode != 1 {
		t.Errorf("mode = %d", d.Mode)
	}
	r = cli(t, d, "mode", "steam", "--yes", "--json")
	expectCode(t, r, 0)
	if m := r.json(t); m["mode"] != 2.0 {
		t.Errorf("json = %v", m)
	}
	// standby is safe: no --yes needed
	expectCode(t, cli(t, d, "mode", "standby"), 0)
	if d.Mode != 0 {
		t.Errorf("mode = %d", d.Mode)
	}
	expectCode(t, cli(t, d, "mode", "espresso"), ExitUsage)
}

func TestModeVerifyFailure(t *testing.T) {
	d := newDev(t)
	d.StuckMode = true
	r := cli(t, d, "mode", "brew", "--yes")
	expectCode(t, r, ExitVerify)
}

func TestStopSendsDeactivateAndClear(t *testing.T) {
	d := newDev(t)
	d.Mode = 1
	d.ShotLen = time.Hour
	d.Start()
	r := cli(t, d, "stop")
	expectCode(t, r, 0)
	if d.Active() {
		t.Error("still active")
	}
	got := strings.Join(d.Got(), " ")
	contains(t, got, "req:process:deactivate", "req:process:clear")
	expectCode(t, cli(t, d, "stop", "--standby"), 0)
	if d.Mode != 0 {
		t.Errorf("mode = %d after --standby", d.Mode)
	}
}

func TestWatchHumanChangesAndEvents(t *testing.T) {
	d := newDev(t)
	d.Mode, d.TT, d.CT = 1, 93, 92
	r := cli(t, d, "watch", "--duration", "250ms", "--interval", "20ms")
	expectCode(t, r, 0)
	lines := strings.Split(strings.TrimSpace(r.out), "\n")
	if len(lines) < 3 {
		t.Fatalf("lines = %d:\n%s", len(lines), r.out)
	}
	contains(t, lines[len(lines)-1], "brew", "92.0/93", "bar", "warn:flush")

	// --changes: identical status frames collapse to one line; a shot adds more
	r = cli(t, d, "watch", "--duration", "250ms", "--interval", "20ms", "--changes")
	expectCode(t, r, 0)
	if n := strings.Count(strings.TrimSpace(r.out), "\n") + 1; n != 1 {
		t.Errorf("--changes on a static machine printed %d lines:\n%s", n, r.out)
	}
	d.ShotLen = 150 * time.Millisecond
	go func() { time.Sleep(50 * time.Millisecond); d.Start() }()
	r = cli(t, d, "watch", "--duration", "400ms", "--interval", "20ms", "--changes", "--events")
	expectCode(t, r, 0)
	contains(t, r.out, "[", "evt:shot-finished-stats", "evt:history-shot-saved")
	if len(d.Got()) != 0 {
		t.Errorf("watch wrote to the device: %v", d.Got())
	}
}

func TestRunEntryPointUsesEnv(t *testing.T) {
	d := newDev(t)
	d.Mode, d.TT = 1, 93
	t.Setenv("GAGGIMATE_HOST", d.Host())
	t.Setenv("GAGGIMATE_TIMEOUT", "2s")
	var out, errOut strings.Builder
	if code := Run(context.Background(), []string{"status", "--quick"}, &out, &errOut, strings.NewReader(""), false); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	contains(t, out.String(), "brew", "93")
}
