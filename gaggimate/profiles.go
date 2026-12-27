package gaggimate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Profile is a brew profile. Profiles are kept as generic maps so that saving
// round-trips unknown fields; use the accessor helpers for common fields.
type Profile map[string]any

func (p Profile) str(k string) string { s, _ := p[k].(string); return s }
func (p Profile) num(k string) float64 {
	f, _ := p[k].(float64)
	return f
}
func (p Profile) flag(k string) bool { b, _ := p[k].(bool); return b }

func (p Profile) ID() string           { return p.str("id") }
func (p Profile) Label() string        { return p.str("label") }
func (p Profile) Type() string         { return p.str("type") }
func (p Profile) Description() string  { return p.str("description") }
func (p Profile) Temperature() float64 { return p.num("temperature") }
func (p Profile) Dose() float64        { return p.num("dose") }
func (p Profile) Selected() bool       { return p.flag("selected") }
func (p Profile) Favorite() bool       { return p.flag("favorite") }
func (p Profile) Utility() bool        { return p.flag("utility") }

// Phases returns the phase list as maps.
func (p Profile) Phases() []map[string]any {
	arr, _ := p["phases"].([]any)
	out := make([]map[string]any, 0, len(arr))
	for _, a := range arr {
		if m, ok := a.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// TotalDuration is the sum of phase durations (seconds; upper bound).
func (p Profile) TotalDuration() float64 {
	t := 0.0
	for _, ph := range p.Phases() {
		if d, ok := ph["duration"].(float64); ok {
			t += d
		}
	}
	return t
}

// TargetTypes returns the distinct stop-target types used by the profile.
func (p Profile) TargetTypes() []string {
	seen := map[string]bool{}
	var out []string
	for _, ph := range p.Phases() {
		ts, _ := ph["targets"].([]any)
		for _, t := range ts {
			m, _ := t.(map[string]any)
			if typ, ok := m["type"].(string); ok && !seen[typ] {
				seen[typ] = true
				out = append(out, typ)
			}
		}
	}
	return out
}

// Validate does basic structural checks before saving.
func (p Profile) Validate() error {
	if strings.TrimSpace(p.Label()) == "" {
		return fmt.Errorf("profile has no label")
	}
	if t := p.Type(); t != "standard" && t != "pro" {
		return fmt.Errorf("profile type must be standard or pro, got %q", t)
	}
	temp := p.Temperature()
	if temp < 20 || temp > 100 {
		return fmt.Errorf("profile temperature %.1f out of range 20-100", temp)
	}
	phases := p.Phases()
	if len(phases) == 0 {
		return fmt.Errorf("profile has no phases")
	}
	for i, ph := range phases {
		if d, ok := ph["duration"].(float64); !ok || d <= 0 {
			return fmt.Errorf("phase %d (%v): duration must be > 0", i+1, ph["name"])
		}
		if pm, ok := ph["pump"].(map[string]any); ok {
			if pr, ok := pm["pressure"].(float64); ok && (pr < 0 || pr > 12) {
				return fmt.Errorf("phase %d: pump pressure %.1f out of range 0-12 bar", i+1, pr)
			}
		}
		if pt, ok := ph["temperature"].(float64); ok && pt != 0 && (pt < 20 || pt > 100) {
			return fmt.Errorf("phase %d: temperature %.1f out of range", i+1, pt)
		}
	}
	return nil
}

// ParseProfileJSON accepts a bare profile object, {"profile":{...}}, or a
// single-element list.
func ParseProfileJSON(b []byte) (Profile, error) {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	switch x := v.(type) {
	case map[string]any:
		if inner, ok := x["profile"].(map[string]any); ok {
			return Profile(inner), nil
		}
		return Profile(x), nil
	case []any:
		if len(x) == 1 {
			if m, ok := x[0].(map[string]any); ok {
				return Profile(m), nil
			}
		}
	}
	return nil, fmt.Errorf("expected a profile JSON object")
}

// ListProfiles returns all profiles (req:profiles:list).
func (w *WS) ListProfiles(ctx context.Context) ([]Profile, error) {
	var r struct {
		Profiles []Profile `json:"profiles"`
	}
	_, err := w.Request(ctx, "req:profiles:list", nil, &r)
	return r.Profiles, err
}

// LoadProfile returns one profile (req:profiles:load).
func (w *WS) LoadProfile(ctx context.Context, id string) (Profile, error) {
	var r struct {
		Profile Profile `json:"profile"`
	}
	_, err := w.Request(ctx, "req:profiles:load", map[string]any{"id": id}, &r)
	if err == nil && r.Profile == nil {
		err = fmt.Errorf("profile %q not found", id)
	}
	return r.Profile, err
}

// SaveProfile saves (creates if no id, else overwrites) and returns the stored profile.
func (w *WS) SaveProfile(ctx context.Context, p Profile) (Profile, error) {
	var r struct {
		Profile Profile `json:"profile"`
	}
	_, err := w.Request(ctx, "req:profiles:save", map[string]any{"profile": map[string]any(p)}, &r)
	if err == nil && r.Profile == nil {
		err = fmt.Errorf("save returned no profile")
	}
	return r.Profile, err
}

// SelectProfile selects a profile (req:profiles:select).
func (w *WS) SelectProfile(ctx context.Context, id string) error {
	_, err := w.Request(ctx, "req:profiles:select", map[string]any{"id": id}, nil)
	return err
}

// DeleteProfile deletes a profile (req:profiles:delete).
func (w *WS) DeleteProfile(ctx context.Context, id string) error {
	_, err := w.Request(ctx, "req:profiles:delete", map[string]any{"id": id}, nil)
	return err
}

// SetFavorite favorites/unfavorites a profile.
func (w *WS) SetFavorite(ctx context.Context, id string, fav bool) error {
	tp := "req:profiles:unfavorite"
	if fav {
		tp = "req:profiles:favorite"
	}
	_, err := w.Request(ctx, tp, map[string]any{"id": id}, nil)
	return err
}

// FindProfile matches by exact id, then case-insensitive label, then unique label prefix/substring.
func FindProfile(ps []Profile, q string) (Profile, error) {
	for _, p := range ps {
		if p.ID() == q {
			return p, nil
		}
	}
	lq := strings.ToLower(q)
	for _, p := range ps {
		if strings.ToLower(p.Label()) == lq {
			return p, nil
		}
	}
	var m []Profile
	for _, p := range ps {
		if strings.Contains(strings.ToLower(p.Label()), lq) {
			m = append(m, p)
		}
	}
	switch len(m) {
	case 1:
		return m[0], nil
	case 0:
		return nil, fmt.Errorf("no profile matches %q", q)
	}
	names := make([]string, len(m))
	for i, p := range m {
		names[i] = fmt.Sprintf("%s (%s)", p.Label(), p.ID())
	}
	return nil, fmt.Errorf("%q is ambiguous: %s", q, strings.Join(names, ", "))
}

// SelectedProfile returns the profile with selected=true.
func SelectedProfile(ps []Profile) Profile {
	for _, p := range ps {
		if p.Selected() {
			return p
		}
	}
	return nil
}
