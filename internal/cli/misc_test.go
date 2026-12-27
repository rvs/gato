package cli

import (
	"strings"
	"testing"
	"time"
)

func TestAutotune(t *testing.T) {
	d := newDev(t)
	d.CT = 45
	expectCode(t, cli(t, d, "autotune"), ExitRefused)
	if strings.Contains(strings.Join(d.Got(), " "), "autotune") {
		t.Fatal("refused autotune was sent")
	}
	for _, bad := range [][]string{{"--time", "10"}, {"--samples", "30"}, {"--wattage", "2000"}, {"--max", "2h"}} {
		expectCode(t, cli(t, d, append([]string{"autotune", "--yes"}, bad...)...), ExitUsage)
	}
	r := cli(t, d, "autotune", "--yes", "--json")
	expectCode(t, r, 0)
	contains(t, r.out, "21.0,0.3,90.0,0.7")
	if d.Settings["pid"] != "20.590,0.229,91.817,0.741" {
		t.Error("pid changed without --apply")
	}
	expectCode(t, cli(t, d, "autotune", "--yes", "--apply"), 0)
	if d.Settings["pid"] != "21.0,0.3,90.0,0.7" {
		t.Errorf("--apply: pid = %v", d.Settings["pid"])
	}
}

func TestAutotuneWaitsForCooldownInStandby(t *testing.T) {
	d := newDev(t)
	d.Mode, d.CT = 1, 92
	go func() {
		time.Sleep(200 * time.Millisecond)
		d.Mu.Lock()
		d.CT = 48
		d.Mu.Unlock()
	}()
	r := cli(t, d, "autotune", "--yes", "--max-cool", "5s")
	expectCode(t, r, 0)
	got := strings.Join(d.Got(), " ")
	if !strings.Contains(got, "req:change-mode") || strings.Index(got, "req:change-mode") > strings.Index(got, "req:autotune-start") {
		t.Errorf("should go to standby before starting: %s", got)
	}
	d.CT = 92
	r = cli(t, d, "autotune", "--yes", "--max-cool", "200ms")
	expectCode(t, r, ExitTimeout)
	if strings.Count(strings.Join(d.Got(), " "), "req:autotune-start") != 1 {
		t.Error("autotune started without cooling")
	}
}

func TestAutotuneFailureAndTimeoutEndInStandby(t *testing.T) {
	d := newDev(t)
	d.CT, d.Mode = 40, 0
	d.AutotuneFail = true
	expectCode(t, cli(t, d, "autotune", "--yes"), ExitVerify)
	d.AutotuneFail, d.AutotuneSilent = false, true
	d.Mode = 1 // make sure standby is (re)sent
	expectCode(t, cli(t, d, "autotune", "--yes", "--max", "300ms"), ExitTimeout)
	if d.Mode != 0 {
		t.Errorf("mode = %d after autotune timeout, want standby", d.Mode)
	}
}

func TestScale(t *testing.T) {
	d := newDev(t)
	expectCode(t, cli(t, d, "scale", "info"), 0)
	r := cli(t, d, "scale", "list")
	expectCode(t, r, 0)
	contains(t, r.out, "Decent Scale")
	expectCode(t, cli(t, d, "scale", "scan", "--wait", "2s"), 0)
	expectCode(t, cli(t, d, "scale", "connect", "aa:bb"), ExitVerify)
	d.ScaleConnectOK = true
	expectCode(t, cli(t, d, "scale", "connect", "aa:bb"), 0)
	expectCode(t, cli(t, d, "scale", "connect"), ExitUsage)
	expectCode(t, cli(t, d, "scale", "forget"), 0)
	expectCode(t, cli(t, d, "scale", "tare"), 0)
	contains(t, strings.Join(d.Got(), " "), "req:scale:tare")
	expectCode(t, cli(t, d, "scale", "weigh"), ExitUsage)
}

func TestRaw(t *testing.T) {
	d := newDev(t)
	r := cli(t, d, "raw", "req:profiles:load", `{"id":"9bar"}`)
	expectCode(t, r, 0)
	contains(t, r.out, "9 Bar Espresso")
	expectCode(t, cli(t, d, "raw", "req:profiles:load", `{"id":"nope"}`), ExitFailure)
	expectCode(t, cli(t, d, "raw", "req:process:activate"), ExitRefused)
	expectCode(t, cli(t, d, "raw", "evt:status"), ExitUsage)
	expectCode(t, cli(t, d, "raw", "req:x", "[1]"), ExitUsage)
	if strings.Contains(strings.Join(d.Got(), " "), "activate") {
		t.Fatal("refused raw was sent")
	}
	expectCode(t, cli(t, d, "raw", "req:process:clear", "--yes", "--no-wait"), 0)
	r = cli(t, d, "raw", "req:never-replies", "--yes", "--timeout", "200ms")
	expectCode(t, r, ExitTimeout)
}

func TestAppLevel(t *testing.T) {
	expectCode(t, cli(t, nil), ExitUsage)
	r := cli(t, nil, "help")
	expectCode(t, r, 0)
	for _, c := range []string{"status", "watch", "wait-temp", "mode", "stop", "flush", "shot", "profiles", "settings", "history", "water", "autotune", "led", "scale", "raw", "version"} {
		contains(t, r.out+r.errOut, c)
	}
	r = cli(t, nil, "help", "shot")
	expectCode(t, r, 0)
	contains(t, r.out, "--max-duration")
	expectCode(t, cli(t, nil, "frobnicate"), ExitUsage)
	expectCode(t, cli(t, nil, "status", "--bogus-flag"), ExitUsage)
	r = cli(t, nil, "version", "--json")
	expectCode(t, r, 0)
	if r.json(t)["version"] == nil {
		t.Error("version")
	}
	// global flags work before or after the command; env var sets host
	d := newDev(t)
	t.Setenv("GAGGIMATE_HOST", d.Host())
	expectCode(t, cli(t, nil, "status", "--quick"), 0)
	expectCode(t, cli(t, nil, "--json", "status", "--quick"), 0)
	t.Setenv("GAGGIMATE_HOST", "127.0.0.1:1")
	expectCode(t, cli(t, nil, "status", "--quick", "--host", d.Host()), 0)
}

func TestJSONErrorsAreJSON(t *testing.T) {
	d := newDev(t)
	var start time.Time
	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{"shot", "--json"}, ExitRefused},
		{[]string{"--json", "history", "show", "999"}, ExitFailure},
		{[]string{"settings", "set", "readOnlyThing=x", "--json"}, ExitVerify},
		{[]string{"wait-temp", "--le", "1", "--max-wait", "100ms", "--json"}, ExitTimeout},
	} {
		start = time.Now()
		r := cli(t, d, c.args...)
		expectCode(t, r, c.code)
		m := r.json(t)
		if m["ok"] != false || m["error"] == nil || m["exitCode"] != float64(c.code) {
			t.Errorf("%v: json error = %v", c.args, m)
		}
	}
	if el := time.Since(start); el > time.Second {
		t.Errorf("wait-temp --max-wait 100ms overslept: %v", el)
	}
	d.Mode, d.TT, d.CT, d.NoStart = 1, 93, 93, true
	r := cli(t, d, "shot", "--yes", "--json")
	expectCode(t, r, ExitVerify)
	if m := r.json(t); m["ok"] != false || m["exitCode"] != float64(ExitVerify) || m["result"] == nil {
		t.Errorf("failed shot json = %v", m)
	}
	// usage errors too, so agents can always parse stdout
	r = cli(t, d, "mode", "espresso", "--json")
	expectCode(t, r, ExitUsage)
	if r.json(t)["ok"] != false {
		t.Error("usage error not JSON")
	}
}

// Every command must reject unknown flags (a typo must never be ignored on a
// pump command) and must terminate promptly when the device is unreachable.
func TestAllCommandsRejectUnknownFlagsAndTerminate(t *testing.T) {
	invocations := map[string][]string{
		"status": {"status"}, "watch": {"watch", "--duration", "1s"}, "wait-temp": {"wait-temp", "--ge", "90", "--max-wait", "1s"},
		"mode": {"mode", "brew", "--yes"}, "stop": {"stop"}, "flush": {"flush", "--yes"}, "shot": {"shot", "--yes"},
		"brew": {"brew", "--yes"}, "profiles": {"profiles", "list"}, "settings": {"settings", "get"}, "history": {"history", "list"},
		"water": {"water"}, "autotune": {"autotune", "--yes"}, "led": {"led"}, "scale": {"scale", "info"},
		"raw": {"raw", "req:profiles:list"}, "version": {"version"},
	}
	for _, c := range commands {
		if _, ok := invocations[c.name]; !ok {
			t.Errorf("command %q missing from this test", c.name)
		}
	}
	for name, args := range invocations {
		r := cli(t, nil, append(args, "--bogus-flag")...)
		if r.code != ExitUsage {
			t.Errorf("%s --bogus-flag: exit %d", name, r.code)
		}
		if name == "version" {
			continue
		}
		start := time.Now()
		r = cli(t, nil, append([]string{"--host", "127.0.0.1:1", "--timeout", "300ms"}, args...)...)
		if r.code == 0 || time.Since(start) > 3*time.Second {
			t.Errorf("%s unreachable: exit %d after %v", name, r.code, time.Since(start))
		}
	}
}
