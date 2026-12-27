package gaggimate

import "encoding/json"

// Process describes the active/finished brew process (evt:status "process").
type Process struct {
	Active     int     `json:"a"` // 1 while running
	State      string  `json:"s"` // e.g. "brew"
	Label      string  `json:"l"` // phase label or "Finished"
	ElapsedMs  float64 `json:"e"` // elapsed ms
	U          any     `json:"u,omitempty"`
	TargetType string  `json:"tt"` // "time" or "volumetric"
	PhaseTotal float64 `json:"pt"` // phase total ms
	PP         any     `json:"pp,omitempty"`
}

// Warning is one entry of evt:status "warn".
type Warning struct {
	Key    string `json:"k"`
	Level  int    `json:"l"`
	Active *bool  `json:"a"`
}

// IsActive treats a missing "a" as active (like the web UI).
func (w Warning) IsActive() bool { return w.Active == nil || *w.Active }

// SystemState is evt:status "sys".
type SystemState struct {
	State   string `json:"s"`
	Message string `json:"m"`
	Code    int    `json:"c"`
}

// Status is the merged evt:status state. Field meanings follow the web UI.
type Status struct {
	Mode            *int         `json:"m,omitempty"`
	CurrentTemp     float64      `json:"ct"`
	TargetTemp      float64      `json:"tt"`
	Pressure        float64      `json:"pr"`
	TargetPressure  float64      `json:"pt"`
	Flow            float64      `json:"fl"`
	TargetFlow      float64      `json:"tf"`
	PuckFlow        float64      `json:"pf"`
	PuckResistance  float64      `json:"pkr"`
	PumpPower       float64      `json:"pw"`
	HeaterPower     float64      `json:"hp"`
	WaterLevel      float64      `json:"wl"`
	ToF             float64      `json:"tof"`
	CurrentWeight   float64      `json:"cw"`
	BrewWeight      float64      `json:"bw"`
	TargetWeight    float64      `json:"tw"`
	CoffeeVolume    float64      `json:"cv"`
	SteamTemp       float64      `json:"cst"`
	SteamTarget     float64      `json:"tst"`
	SelectedProfile string       `json:"p"`
	SelectedID      string       `json:"puid"`
	BluetoothScale  bool         `json:"bc"`
	ScaleSource     string       `json:"scaleSource"`
	Link            string       `json:"lnk"`
	RSSI            float64      `json:"rssi"`
	Latency         float64      `json:"lat"`
	Process         *Process     `json:"process"`
	System          *SystemState `json:"sys"`
	Warnings        []Warning    `json:"warn"`
	LEDControl      bool         `json:"led"`
	DualBoiler      bool         `json:"db"`
}

// StatusFromMap converts a merged status map into a Status (best effort).
func StatusFromMap(m map[string]any) Status {
	var s Status
	b, _ := json.Marshal(m)
	_ = json.Unmarshal(b, &s)
	// tolerate types that don't fit (e.g. led as number)
	if v, ok := m["led"].(float64); ok {
		s.LEDControl = v != 0
	}
	return s
}

// ActiveWarnings returns keys of active warnings.
func (s Status) ActiveWarnings() []string {
	var out []string
	for _, w := range s.Warnings {
		if w.IsActive() {
			out = append(out, w.Key)
		}
	}
	return out
}

// ProcessActive reports whether a process is running.
func (s Status) ProcessActive() bool { return s.Process != nil && s.Process.Active == 1 }
