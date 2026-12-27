package gaggimate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewClient(strings.TrimPrefix(srv.URL, "http://"), 2*time.Second)
}

func TestURLs(t *testing.T) {
	for host, want := range map[string][2]string{
		"192.168.86.158":         {"http://192.168.86.158", "ws://192.168.86.158/ws"},
		"gaggimate.local:8080":   {"http://gaggimate.local:8080", "ws://gaggimate.local:8080/ws"},
		"http://10.0.0.2/":       {"http://10.0.0.2", "ws://10.0.0.2/ws"},
		"https://secure.example": {"https://secure.example", "wss://secure.example/ws"},
	} {
		c := NewClient(host, 0)
		if c.BaseURL() != want[0] || c.WSURL() != want[1] {
			t.Errorf("%s: %s %s", host, c.BaseURL(), c.WSURL())
		}
		if c.Timeout != 10*time.Second {
			t.Errorf("default timeout = %v", c.Timeout)
		}
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]int{"standby": 0, "BREW": 1, " steam ": 2, "water": 3, "grind": 4, "0": 0, "2": 2} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %d, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "espresso", "5", "-1"} {
		if _, err := ParseMode(bad); err == nil {
			t.Errorf("ParseMode(%q) should fail", bad)
		}
	}
	if ModeName(1) != "brew" || ModeName(9) != "mode9" {
		t.Error("ModeName")
	}
}

func TestStatus(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"mode":1,"tt":93,"ct":92.49824}`))
	})
	s, err := c.Status(context.Background())
	if err != nil || s.Mode != 1 || s.TargetTemp != 93 || s.CurrentTemp != 92.49824 {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestHTMLFallbackIsAnError(t *testing.T) {
	// The device answers unknown routes with index.html and 200.
	for name, h := range map[string]http.HandlerFunc{
		"content-type": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`{"looks":"like json"}`))
		},
		"sniffed": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write([]byte("  <!DOCTYPE html><html></html>"))
		},
	} {
		c := newTestClient(t, h)
		if _, err := c.GetBytes(context.Background(), "/api/history/000999.slog"); !errors.Is(err, ErrNotAPI) {
			t.Errorf("%s: err = %v, want ErrNotAPI", name, err)
		}
		var v any
		if err := c.GetJSON(context.Background(), "/api/nope", &v); !errors.Is(err, ErrNotAPI) {
			t.Errorf("%s: GetJSON err = %v", name, err)
		}
	}
}

func TestHTTPErrors(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/500":
			http.Error(w, "boom", 500)
		case "/badjson":
			w.Write([]byte("{nope"))
		case "/slow":
			select {
			case <-time.After(3 * time.Second):
			case <-r.Context().Done():
			}
		}
	})
	var v any
	if err := c.GetJSON(context.Background(), "/500", &v); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("500: %v", err)
	}
	if err := c.GetJSON(context.Background(), "/badjson", &v); err == nil || !strings.Contains(err.Error(), "bad JSON") {
		t.Errorf("badjson: %v", err)
	}
	c.Timeout = 100 * time.Millisecond
	start := time.Now()
	if err := c.GetJSON(context.Background(), "/slow", &v); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("slow: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Error("timeout not honored")
	}
}

func TestSettingsRedaction(t *testing.T) {
	s := Settings{"wifiPassword": "hunter2", "apPassword": "x", "haPassword": "", "mqttToken": "t", "apiKey": "k",
		"wifiSsid": "net", "homeAssistant": true, "timezone": "UTC"}
	r := s.Redacted()
	b, _ := json.Marshal(r)
	for _, secret := range []string{"hunter2", `"x"`, `"t"`, `"k"`} {
		if strings.Contains(string(b), secret) {
			t.Errorf("redacted output leaks %s: %s", secret, b)
		}
	}
	if r["wifiPassword"] != "***" || r["haPassword"] != "" || r["wifiSsid"] != "net" || r["homeAssistant"] != true {
		t.Errorf("redacted = %v", r)
	}
	if s["wifiPassword"] != "hunter2" {
		t.Error("Redacted must not mutate the original")
	}
	if k := s.Keys(); len(k) != len(s) || k[0] != "apPassword" {
		t.Errorf("keys = %v", k)
	}
}

func TestSettingValueEncoding(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string
	}{{true, "1"}, {false, "0"}, {900.0, "900"}, {0.229, "0.229"}, {"#FF2DA0", "#FF2DA0"}, {nil, ""}, {[]any{"a"}, `["a"]`}} {
		if got := FormatSettingValue(c.in); got != c.want {
			t.Errorf("FormatSettingValue(%v) = %q want %q", c.in, got, c.want)
		}
	}
	for _, c := range []struct {
		got  any
		want string
		ok   bool
	}{
		{true, "1", true}, {true, "true", true}, {false, "off", true}, {true, "0", false},
		{"8", "8", true}, {"8.00", "8", true}, {"16.00", "16", true}, {"8", "9", false},
		{139.0, "139", true}, {139.0, "139.0", true}, {139.0, "140", false},
		{"America/Los_Angeles", "america/los_angeles", true}, {"abc", "abd", false},
		{nil, "x", false},
	} {
		if SettingMatches(c.got, c.want) != c.ok {
			t.Errorf("SettingMatches(%v, %q) != %v", c.got, c.want, c.ok)
		}
	}
	if NormalizeSettingInput(false, "true") != "1" || NormalizeSettingInput(true, "off") != "0" || NormalizeSettingInput("x", "true") != "true" || NormalizeSettingInput(1.0, "yes") != "yes" {
		t.Error("NormalizeSettingInput")
	}
}

func TestSetSettingsPostsForm(t *testing.T) {
	var gotCT string
	var form map[string][]string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/settings" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		gotCT = r.Header.Get("Content-Type")
		r.ParseForm()
		form = r.PostForm
		w.Write([]byte(`{"timezone":"UTC","standbyTimeout":600}`))
	})
	s, err := c.SetSettings(context.Background(), map[string]string{"timezone": "UTC", "standbyTimeout": "600"})
	if err != nil {
		t.Fatal(err)
	}
	if gotCT != "application/x-www-form-urlencoded" || len(form) != 2 || form["timezone"][0] != "UTC" || form["standbyTimeout"][0] != "600" {
		t.Errorf("ct=%q form=%v", gotCT, form)
	}
	if s["standbyTimeout"] != 600.0 {
		t.Errorf("reply = %v", s)
	}
}

func TestHistoryAndShotLogPaths(t *testing.T) {
	index := readFixture(t, "index.bin")
	slog := readFixture(t, "000007.slog")
	var paths []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/octet-stream")
		switch r.URL.Path {
		case "/api/history/index.bin", "/api/history/recent.bin":
			w.Write(index)
		case "/api/history/000007.slog":
			w.Write(slog)
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<!doctype html>"))
		}
	})
	ctx := context.Background()
	if idx, err := c.History(ctx, 0); err != nil || len(idx.Entries) != 9 {
		t.Fatalf("History(0): %v", err)
	}
	if _, err := c.History(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if l, raw, err := c.ShotLog(ctx, 7); err != nil || len(l.Samples) != 162 || len(raw) != len(slog) {
		t.Fatalf("ShotLog(7): %v", err)
	}
	if _, _, err := c.ShotLog(ctx, 999); !errors.Is(err, ErrNotAPI) {
		t.Errorf("ShotLog(999) err = %v", err)
	}
	want := []string{"/api/history/index.bin", "/api/history/recent.bin?limit=5", "/api/history/000007.slog", "/api/history/000999.slog"}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Errorf("paths = %v", paths)
	}
}
