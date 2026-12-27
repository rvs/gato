package gaggimate

import (
	"encoding/json"
	"strings"
	"testing"
)

func realProfiles(t *testing.T) []Profile {
	t.Helper()
	var r struct {
		Profiles []Profile `json:"profiles"`
	}
	if err := json.Unmarshal(readFixture(t, "profiles-list.json"), &r); err != nil {
		t.Fatal(err)
	}
	return r.Profiles
}

func TestRealProfilesAccessorsAndValidate(t *testing.T) {
	ps := realProfiles(t)
	if len(ps) < 8 {
		t.Fatalf("only %d profiles", len(ps))
	}
	for _, p := range ps {
		if p.Utility() {
			continue // descale has temperature 0 etc.
		}
		if err := p.Validate(); err != nil {
			t.Errorf("stock profile %q fails validation: %v", p.Label(), err)
		}
	}
	sel := SelectedProfile(ps)
	if sel == nil || sel.ID() != "9bar" || sel.Label() != "9 Bar Espresso" || sel.Type() != "standard" || sel.Temperature() != 93 {
		t.Fatalf("selected = %v", sel)
	}
	if sel.TotalDuration() != 28 || len(sel.Phases()) != 1 || strings.Join(sel.TargetTypes(), ",") != "volumetric" || !sel.Favorite() {
		t.Errorf("9bar accessors: %v %v %v", sel.TotalDuration(), sel.Phases(), sel.TargetTypes())
	}
	def, _ := FindProfile(ps, "Default")
	if _, isNum := def.Phases()[0]["pump"].(float64); !isNum {
		t.Error("Default profile pump should be a plain percentage")
	}
}

func TestFindProfile(t *testing.T) {
	ps := []Profile{
		{"id": "VniIfxmQUT", "label": "Merry & Bright Bloom"},
		{"id": "XzU2XNRCxL", "label": "Colombia Dark Bloom"},
		{"id": "9bar", "label": "9 Bar Espresso"},
		{"id": "adapt", "label": "9bar"}, // label colliding with another id
	}
	for q, want := range map[string]string{"9bar": "9bar", "colombia dark bloom": "XzU2XNRCxL", "merry": "VniIfxmQUT", "ESPRESSO": "9bar", "VniIfxmQUT": "VniIfxmQUT"} {
		p, err := FindProfile(ps, q)
		if err != nil || p.ID() != want {
			t.Errorf("FindProfile(%q) = %v, %v; want %s", q, p.ID(), err, want)
		}
	}
	if _, err := FindProfile(ps, "bloom"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("ambiguous: %v", err)
	}
	if _, err := FindProfile(ps, "latte"); err == nil {
		t.Error("no match should error")
	}
	if SelectedProfile(ps) != nil {
		t.Error("none selected")
	}
}

func validProfile() Profile {
	p, _ := ParseProfileJSON([]byte(`{"label":"T","type":"pro","temperature":92,"phases":[
	  {"name":"Fill","phase":"preinfusion","duration":10,"temperature":0,"pump":{"target":"pressure","pressure":3}},
	  {"name":"Brew","phase":"brew","duration":20,"temperature":92,"pump":{"target":"pressure","pressure":9}}]}`))
	return p
}

func TestValidate(t *testing.T) {
	if err := validProfile().Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(p Profile){
		"no label":       func(p Profile) { p["label"] = " " },
		"bad type":       func(p Profile) { p["type"] = "fancy" },
		"too hot":        func(p Profile) { p["temperature"] = 120.0 },
		"missing temp":   func(p Profile) { delete(p, "temperature") },
		"no phases":      func(p Profile) { p["phases"] = []any{} },
		"zero duration":  func(p Profile) { p.Phases()[0]["duration"] = 0.0 },
		"no duration":    func(p Profile) { delete(p.Phases()[1], "duration") },
		"pressure 15":    func(p Profile) { p.Phases()[1]["pump"].(map[string]any)["pressure"] = 15.0 },
		"phase temp 150": func(p Profile) { p.Phases()[1]["temperature"] = 150.0 },
	}
	for name, mut := range cases {
		p := validProfile()
		mut(p)
		if err := p.Validate(); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}

func TestParseProfileJSONShapes(t *testing.T) {
	for name, in := range map[string]string{
		"bare":    `{"label":"A"}`,
		"wrapped": `{"tp":"res:profiles:load","profile":{"label":"A"}}`,
		"list1":   `[{"label":"A"}]`,
	} {
		p, err := ParseProfileJSON([]byte(in))
		if err != nil || p.Label() != "A" {
			t.Errorf("%s: %v %v", name, p, err)
		}
	}
	for _, bad := range []string{`[]`, `[{"a":1},{"b":2}]`, `"str"`, `{`} {
		if _, err := ParseProfileJSON([]byte(bad)); err == nil {
			t.Errorf("%s: expected error", bad)
		}
	}
}

func TestProfileRoundTripsUnknownFields(t *testing.T) {
	in := `{"id":"x","label":"A","futureField":{"nested":[1,2]},"phases":[{"name":"P","duration":5,"newKnob":true}]}`
	p, err := ParseProfileJSON([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p)
	for _, want := range []string{`"futureField":{"nested":[1,2]}`, `"newKnob":true`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("lost %s: %s", want, b)
		}
	}
}
