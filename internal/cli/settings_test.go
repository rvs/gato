package cli

import (
	"math"
	"strings"
	"testing"
)

var secrets = []string{"hunter2", "ap-secret", "ha-secret"}

func TestSettingsGetRedacts(t *testing.T) {
	d := newDev(t)
	for _, args := range [][]string{{"settings", "get"}, {"settings", "get", "--json"}, {"settings", "get", "wifiPassword"}, {"settings", "get", "wifiPassword", "--json"}} {
		r := cli(t, d, args...)
		expectCode(t, r, 0)
		notContains(t, r.out+r.errOut, secrets...)
	}
	r := cli(t, d, "settings", "get", "timezone", "standbyTimeout")
	expectCode(t, r, 0)
	contains(t, r.out, "America/Los_Angeles", "900")
	notContains(t, r.out, "wifiSsid")
	expectCode(t, cli(t, d, "settings", "get", "noSuchKey"), ExitUsage)
}

func TestSettingsSet(t *testing.T) {
	d := newDev(t)
	r := cli(t, d, "settings", "set", "standbyTimeout=600", "homekit=on")
	expectCode(t, r, 0)
	if d.Settings["standbyTimeout"] != 600.0 || d.Settings["homekit"] != true {
		t.Errorf("settings = %v %v", d.Settings["standbyTimeout"], d.Settings["homekit"])
	}
	expectCode(t, cli(t, d, "settings", "set", "standbyTimeout=1", "--dry-run"), 0)
	if d.Settings["standbyTimeout"] != 600.0 {
		t.Error("dry-run wrote")
	}
	expectCode(t, cli(t, d, "settings", "set", "bogus=1"), ExitUsage)
	expectCode(t, cli(t, d, "settings", "set", "novalue"), ExitUsage)
	expectCode(t, cli(t, d, "settings", "set"), ExitUsage)
	// device ignores the write -> verification failure
	expectCode(t, cli(t, d, "settings", "set", "readOnlyThing=changed"), ExitVerify)
}

func TestSettingsSetSecretNeedsForceAndIsNotEchoed(t *testing.T) {
	d := newDev(t)
	r := cli(t, d, "settings", "set", "wifiPassword=newsecret")
	expectCode(t, r, ExitRefused)
	if d.Settings["wifiPassword"] != "hunter2" {
		t.Fatal("secret written without --force")
	}
	for _, j := range []string{"", "--json"} {
		args := []string{"settings", "set", "wifiPassword=newsecret", "--force"}
		if j != "" {
			args = append(args, j)
		}
		r = cli(t, d, args...)
		expectCode(t, r, 0)
		notContains(t, r.out+r.errOut, append(secrets, "newsecret")...)
	}
	if d.Settings["wifiPassword"] != "newsecret" {
		t.Error("secret not written")
	}
}

func TestLED(t *testing.T) {
	d := newDev(t)
	r := cli(t, d, "led")
	expectCode(t, r, 0)
	contains(t, strings.ToUpper(r.out), "#FF2DA0", "#0000FF")
	expectCode(t, cli(t, d, "led", "set", "idle=#112233", "brightness=50%"), 0)
	if d.Settings["sunriseIdle"] != "#112233" || d.Settings["sunriseExtBrightness"] != 128.0 {
		t.Errorf("led = %v %v", d.Settings["sunriseIdle"], d.Settings["sunriseExtBrightness"])
	}
	for _, bad := range []string{"idle=red", "idle=#12345", "brightness=300", "glow=#112233", "brightness=120%"} {
		expectCode(t, cli(t, d, "led", "set", bad), ExitUsage)
	}
}

func TestWater(t *testing.T) {
	d := newDev(t) // tof cycles 40,41,42 mm; empty 139, full 3
	r := cli(t, d, "water", "--samples", "9", "--json")
	expectCode(t, r, 0)
	m := r.json(t)
	if m["median"] != 41.0 {
		t.Errorf("water = %v", m)
	}
	if lp, _ := m["levelPercentFromMedian"].(float64); lp < 71 || lp > 73 {
		t.Errorf("level = %v, want ~72", m["levelPercentFromMedian"])
	}
	expectCode(t, cli(t, d, "water", "calibrate", "full", "--samples", "5", "--dry-run"), 0)
	if d.Settings["fullTankDistance"] != 3.0 {
		t.Fatal("dry-run wrote")
	}
	expectCode(t, cli(t, d, "water", "calibrate", "full", "--samples", "5"), 0)
	if v := d.Settings["fullTankDistance"]; v != 41.0 {
		t.Errorf("fullTankDistance = %v", v)
	}
	expectCode(t, cli(t, d, "water", "calibrate", "half"), ExitUsage)
	expectCode(t, cli(t, d, "water", "--samples", "-1"), ExitUsage)
}

func TestMedianAndLevel(t *testing.T) {
	if median([]float64{3, 1, 2}) != 2 || median([]float64{4, 1, 3, 2}) != 2.5 {
		t.Error("median")
	}
	if levelPercent(139, 3, 139) != 0 || levelPercent(139, 3, 3) != 100 || levelPercent(139, 3, 200) != 0 || levelPercent(139, 3, 0) != 100 || !math.IsNaN(levelPercent(3, 139, 50)) {
		t.Error("levelPercent clamps")
	}
}
