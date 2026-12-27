// Package gaggimate is a client library for the GaggiMate espresso machine
// controller's HTTP and WebSocket APIs (firmware v1.10.x).
package gaggimate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Mode values used by /api/status and req:change-mode.
const (
	ModeStandby = 0
	ModeBrew    = 1
	ModeSteam   = 2
	ModeWater   = 3
	ModeGrind   = 4
)

var modeNames = map[int]string{0: "standby", 1: "brew", 2: "steam", 3: "water", 4: "grind"}

// ModeName returns the human name of a mode number.
func ModeName(m int) string {
	if n, ok := modeNames[m]; ok {
		return n
	}
	return "mode" + strconv.Itoa(m)
}

// ParseMode accepts a mode name or number.
func ParseMode(s string) (int, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	for k, v := range modeNames {
		if v == s {
			return k, nil
		}
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 0 && n <= 4 {
		return n, nil
	}
	return 0, fmt.Errorf("unknown mode %q (want standby|brew|steam|water|grind or 0-4)", s)
}

// ErrNotAPI is returned when the device answered with its SPA index.html
// instead of API data (it does this, with status 200, for unknown routes).
var ErrNotAPI = errors.New("device returned HTML (unknown route or missing resource)")

// Client talks to one GaggiMate device.
type Client struct {
	Host    string        // host or host:port, e.g. 192.168.86.158
	Timeout time.Duration // per-request timeout for HTTP calls (default 10s)
	HTTP    *http.Client
}

// NewClient returns a client for host.
func NewClient(host string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Client{Host: host, Timeout: timeout, HTTP: &http.Client{}}
}

// BaseURL returns http://host.
func (c *Client) BaseURL() string {
	h := c.Host
	if strings.HasPrefix(h, "http://") || strings.HasPrefix(h, "https://") {
		return strings.TrimRight(h, "/")
	}
	return "http://" + strings.TrimRight(h, "/")
}

// WSURL returns ws://host/ws.
func (c *Client) WSURL() string {
	b := c.BaseURL()
	b = strings.Replace(b, "https://", "wss://", 1)
	b = strings.Replace(b, "http://", "ws://", 1)
	return b + "/ws"
}

func (c *Client) do(ctx context.Context, req *http.Request) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	req = req.WithContext(ctx)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return resp, nil, err
	}
	if resp.StatusCode/100 != 2 {
		return resp, body, fmt.Errorf("%s %s: HTTP %d: %s", req.Method, req.URL.Path, resp.StatusCode, truncate(string(body), 200))
	}
	if looksHTML(resp, body) {
		return resp, body, fmt.Errorf("%s %s: %w", req.Method, req.URL.Path, ErrNotAPI)
	}
	return resp, body, nil
}

func looksHTML(resp *http.Response, body []byte) bool {
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return true
	}
	b := bytes.TrimSpace(body)
	if len(b) > 15 {
		b = b[:15]
	}
	l := strings.ToLower(string(b))
	return strings.HasPrefix(l, "<!doctype") || strings.HasPrefix(l, "<html")
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// GetJSON fetches path and decodes JSON into out.
func (c *Client) GetJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequest(http.MethodGet, c.BaseURL()+path, nil)
	if err != nil {
		return err
	}
	_, body, err := c.do(ctx, req)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("GET %s: bad JSON: %w", path, err)
	}
	return nil
}

// GetBytes fetches path and returns the body (HTML fallback is an error).
func (c *Client) GetBytes(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, c.BaseURL()+path, nil)
	if err != nil {
		return nil, err
	}
	_, body, err := c.do(ctx, req)
	return body, err
}

// PostForm posts url-encoded values to path and decodes the JSON reply into out (may be nil).
func (c *Client) PostForm(ctx context.Context, path string, vals url.Values, out any) error {
	req, err := http.NewRequest(http.MethodPost, c.BaseURL()+path, strings.NewReader(vals.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, body, err := c.do(ctx, req)
	if err != nil {
		return err
	}
	if out != nil && len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("POST %s: bad JSON: %w", path, err)
		}
	}
	return nil
}

// QuickStatus is the response of GET /api/status.
type QuickStatus struct {
	Mode        int     `json:"mode"`
	TargetTemp  float64 `json:"tt"`
	CurrentTemp float64 `json:"ct"`
}

// Status returns GET /api/status.
func (c *Client) Status(ctx context.Context) (QuickStatus, error) {
	var s QuickStatus
	err := c.GetJSON(ctx, "/api/status", &s)
	return s, err
}

// Settings is the flat settings map from /api/settings.
type Settings map[string]any

var secretKeyRE = regexp.MustCompile(`(?i)(password|passwd|secret|token|apikey|api_key|psk)`)

// IsSecretKey reports whether a settings key holds a secret that must never be printed.
func IsSecretKey(k string) bool { return secretKeyRE.MatchString(k) }

// Redacted returns a copy with secret values replaced by "***" (or "" if unset).
func (s Settings) Redacted() Settings {
	out := make(Settings, len(s))
	for k, v := range s {
		if IsSecretKey(k) {
			if str, ok := v.(string); ok && str == "" {
				out[k] = ""
			} else {
				out[k] = "***"
			}
			continue
		}
		out[k] = v
	}
	return out
}

// Keys returns sorted keys.
func (s Settings) Keys() []string {
	ks := make([]string, 0, len(s))
	for k := range s {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// GetSettings returns GET /api/settings (contains secrets; use Redacted before printing).
func (c *Client) GetSettings(ctx context.Context) (Settings, error) {
	var s Settings
	err := c.GetJSON(ctx, "/api/settings", &s)
	return s, err
}

// FormatSettingValue renders a value for form submission the way the web UI
// does: booleans as "1"/"0", numbers without exponent, objects as JSON.
func FormatSettingValue(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "1"
		}
		return "0"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case string:
		return x
	case nil:
		return ""
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

// SetSettings POSTs a partial update and returns the full settings reply.
func (c *Client) SetSettings(ctx context.Context, kv map[string]string) (Settings, error) {
	vals := url.Values{}
	for k, v := range kv {
		vals.Set(k, v)
	}
	var s Settings
	if err := c.PostForm(ctx, "/api/settings", vals, &s); err != nil {
		return nil, err
	}
	return s, nil
}

// SettingMatches reports whether the device value equals the string we wrote,
// tolerating number formatting ("8" vs 8 vs "8.00") and bool encodings.
func SettingMatches(got any, want string) bool {
	if FormatSettingValue(got) == want {
		return true
	}
	switch g := got.(type) {
	case bool:
		w := strings.ToLower(want)
		return (g && (w == "true" || w == "1" || w == "on")) || (!g && (w == "false" || w == "0" || w == "off"))
	case string:
		if strings.EqualFold(g, want) {
			return true
		}
		a, e1 := strconv.ParseFloat(g, 64)
		b, e2 := strconv.ParseFloat(want, 64)
		return e1 == nil && e2 == nil && a == b
	case float64:
		b, err := strconv.ParseFloat(want, 64)
		return err == nil && b == g
	}
	return false
}

// NormalizeSettingInput converts a user-supplied value into the encoding the
// device expects, based on the type of the current value.
func NormalizeSettingInput(cur any, in string) string {
	if _, ok := cur.(bool); ok {
		switch strings.ToLower(in) {
		case "true", "on", "yes", "1":
			return "1"
		case "false", "off", "no", "0":
			return "0"
		}
	}
	return in
}

// History fetches the SIDX index (recent.bin?limit=N when limit>0, else index.bin).
func (c *Client) History(ctx context.Context, limit int) (*HistoryIndex, error) {
	path := "/api/history/index.bin"
	if limit > 0 {
		path = fmt.Sprintf("/api/history/recent.bin?limit=%d", limit)
	}
	b, err := c.GetBytes(ctx, path)
	if err != nil {
		return nil, err
	}
	return DecodeIndex(b)
}

// ShotLogPath is the URL path of a shot's sample log.
func ShotLogPath(id uint32) string { return fmt.Sprintf("/api/history/%06d.slog", id) }

// ShotLog fetches and decodes /api/history/{id}.slog.
func (c *Client) ShotLog(ctx context.Context, id uint32) (*ShotLog, []byte, error) {
	b, err := c.GetBytes(ctx, ShotLogPath(id))
	if err != nil {
		return nil, nil, err
	}
	l, err := DecodeShotLog(b)
	return l, b, err
}
