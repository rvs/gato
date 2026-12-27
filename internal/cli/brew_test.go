package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"gaggictl/internal/fakedev"
)

func brewDev(t *testing.T) *fakedev.Device {
	d := newDev(t)
	d.Mode, d.TT, d.CT = 1, 93, 93
	return d
}

func countType(d *fakedev.Device, tp string) int {
	n := 0
	for _, g := range d.Got() {
		if g == tp {
			n++
		}
	}
	return n
}

func TestShotRefusals(t *testing.T) {
	d := brewDev(t)
	r := cli(t, d, "shot")
	expectCode(t, r, ExitRefused)
	contains(t, r.errOut, "SHOT", "9 Bar Espresso", "--yes")
	r = runCLI(t, d, "no\n", true, "shot")
	expectCode(t, r, ExitRefused)

	d.Mode = 0
	expectCode(t, cli(t, d, "shot", "--yes"), ExitRefused)
	d.Mode, d.CT = 1, 80
	r = cli(t, d, "shot", "--yes")
	expectCode(t, r, ExitRefused)
	contains(t, r.errOut, "below", "--force-cold")
	d.CT = 93
	expectCode(t, cli(t, d, "shot", "--yes", "--profile", "flush"), ExitRefused) // utility
	expectCode(t, cli(t, d, "shot", "--yes", "--profile", "latte"), ExitUsage)   // unknown
	expectCode(t, cli(t, d, "shot", "--yes", "--max-duration", "5m"), ExitUsage) // > 3m cap
	if n := countType(d, "req:process:activate"); n != 0 {
		t.Fatalf("refused shots sent %d activates", n)
	}
	d.Start()
	r = cli(t, d, "shot", "--yes")
	expectCode(t, r, ExitRefused) // something already running
	contains(t, r.errOut, "already")
}

func TestShotRunsAndReports(t *testing.T) {
	d := brewDev(t)
	r := cli(t, d, "shot", "--yes", "--json")
	expectCode(t, r, 0)
	m := r.json(t)["result"].(map[string]any)
	if m["historyId"] != 42.0 || m["pumpOffVerified"] != true || m["endReason"] != "finished" || m["profile"] != "9 Bar Espresso" {
		t.Errorf("result = %v", m)
	}
	if m["maxPressure"] != 16.0 {
		t.Errorf("maxPressure = %v (spike should be recorded)", m["maxPressure"])
	}
	if m["deviceStats"] == nil {
		t.Error("deviceStats missing")
	}
	contains(t, r.errOut, "IGNORED") // volumetric target without scale
	if d.Active() || countType(d, "req:process:clear") == 0 {
		t.Errorf("not cleaned up: active=%v got=%v", d.Active(), d.Got())
	}
	// human output streams progress lines on stdout
	r = cli(t, d, "shot", "--yes", "--every", "10ms")
	expectCode(t, r, 0)
	contains(t, r.out, "bar", "ml/s", "°C", "id 43", "maxPressure=9")
}

func TestShotSelectsRequestedProfile(t *testing.T) {
	d := brewDev(t)
	d.TT = 92
	r := cli(t, d, "shot", "--yes", "--profile", "merry", "--json")
	expectCode(t, r, 0)
	got := strings.Join(d.Got(), " ")
	if strings.Index(got, "req:profiles:select") > strings.Index(got, "req:process:activate") {
		t.Errorf("select must precede activate: %s", got)
	}
	if r.json(t)["result"].(map[string]any)["profileId"] != "bloom" {
		t.Errorf("result = %s", r.out)
	}
}

func TestShotDeviceWarnings(t *testing.T) {
	d := brewDev(t)
	d.Confirm = true
	r := cli(t, d, "shot", "--yes")
	expectCode(t, r, ExitRefused)
	contains(t, r.errOut, "water", "--ignore-warnings")
	if countType(d, "req:brew:confirm:cancel") != 1 || d.Active() {
		t.Errorf("got %v active %v", d.Got(), d.Active())
	}
	r = cli(t, d, "shot", "--yes", "--ignore-warnings", "--json")
	expectCode(t, r, 0)
	d.Mu.Lock()
	confirmed := false
	for _, m := range d.Received {
		if m["tp"] == "req:process:activate" && m["ignoreWarnings"] == true {
			confirmed = true
		}
	}
	d.Mu.Unlock()
	if !confirmed {
		t.Error("no activate with ignoreWarnings")
	}
}

func TestShotDidNotStart(t *testing.T) {
	d := brewDev(t)
	d.NoStart = true
	r := cli(t, d, "shot", "--yes")
	expectCode(t, r, ExitVerify)
	if countType(d, "req:process:deactivate") == 0 {
		t.Error("stop not sent after failed start")
	}
}

func TestShotMaxDurationStopsPump(t *testing.T) {
	d := brewDev(t)
	d.ShotLen = time.Hour
	start := time.Now()
	r := cli(t, d, "shot", "--yes", "--max-duration", "300ms", "--json")
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
	if d.Active() {
		t.Fatal("pump still running after max duration")
	}
	if m := r.json(t)["result"].(map[string]any); m["endReason"] != "max-duration" {
		t.Errorf("result = %v", m)
	}
}

func TestShotInterruptStopsPump(t *testing.T) {
	d := brewDev(t)
	d.ShotLen = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for !d.Active() {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	var out, errOut bytes.Buffer
	code := run(ctx, []string{"--host", d.Host(), "--timeout", "2s", "shot", "--yes"}, &out, &errOut, strings.NewReader(""), false, 20*time.Millisecond)
	if code != ExitInterrupted {
		t.Errorf("exit %d\n%s", code, errOut.String())
	}
	time.Sleep(100 * time.Millisecond)
	if d.Active() {
		t.Fatal("pump still running after interrupt")
	}
	contains(t, errOut.String(), "stop")
}

func TestShotConnectionLost(t *testing.T) {
	d := brewDev(t)
	d.ShotLen = time.Hour
	go func() {
		for !d.Active() {
			time.Sleep(5 * time.Millisecond)
		}
		d.DropWS()
	}()
	start := time.Now()
	r := cli(t, d, "shot", "--yes")
	if r.code == 0 {
		t.Fatalf("connection loss reported success:\n%s", r.errOut)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %v to notice connection loss", time.Since(start))
	}
	contains(t, r.errOut, "connection")
}

func TestFlush(t *testing.T) {
	d := brewDev(t)
	d.ShotLen = time.Hour
	expectCode(t, cli(t, d, "flush", "2"), ExitRefused)
	expectCode(t, cli(t, d, "flush", "61", "--yes"), ExitUsage)
	expectCode(t, cli(t, d, "flush", "x", "--yes"), ExitUsage)
	start := time.Now()
	r := cli(t, d, "flush", "0.3", "--yes", "--json")
	expectCode(t, r, 0)
	el := time.Since(start)
	if el < 300*time.Millisecond || el > 1500*time.Millisecond { // no long grace once the pump is verified off
		t.Errorf("flush took %v", el)
	}
	if d.Active() || countType(d, "req:process:deactivate") == 0 {
		t.Error("flush did not stop the pump")
	}
	if m := r.json(t)["result"].(map[string]any); m["endReason"] != "stopped" || m["pumpOffVerified"] != true {
		t.Errorf("result = %v", m)
	}
	d.ShotLen = 200 * time.Millisecond
	expectCode(t, cli(t, d, "flush", "--native", "--yes"), 0)
	if countType(d, "req:flush:start") != 1 {
		t.Errorf("native flush: %v", d.Got())
	}
	d.Mode = 2
	expectCode(t, cli(t, d, "flush", "--yes"), ExitRefused) // steam mode
}
