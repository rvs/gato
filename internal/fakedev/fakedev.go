// Package fakedev is an in-memory fake GaggiMate device (HTTP + WebSocket)
// for tests. It models just enough state: mode, temperature, a brew process,
// settings, profiles and history.
package fakedev

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"gaggictl/gaggimate"
)

// Device is the fake machine. Lock Mu when touching fields from tests.
type Device struct {
	Mu             sync.Mutex
	Mode           int
	CT, TT         float64
	TOF            float64
	Settings       map[string]any
	Profiles       []map[string]any
	ShotLen        time.Duration // process auto-finishes after this
	Confirm        bool          // activate without ignoreWarnings triggers evt:brew:confirm
	NoStart        bool          // ignore activate
	StuckMode      bool          // ignore change-mode (verification failure)
	AutotuneFail   bool          // reply evt:autotune-failed instead of a result
	AutotuneSilent bool          // never reply to autotune
	ScaleConnectOK bool          // /api/scales/connect emits success (else error)
	Index          []byte
	Slogs          map[uint32][]byte
	Tick           time.Duration
	Received       []map[string]any
	NextShotID     int

	active    bool
	finished  bool
	startedAt time.Time
	elapsed   time.Duration
	conns     map[*websocket.Conn]chan []byte
	Srv       *httptest.Server
}

// New starts a fake device server.
func New() *Device {
	d := &Device{
		Mode: 0, CT: 92, TT: 0, TOF: 40, ShotLen: 600 * time.Millisecond, Tick: 20 * time.Millisecond, NextShotID: 42,
		Settings: map[string]any{
			"wifiSsid": "net", "wifiPassword": "hunter2", "apPassword": "ap-secret", "haPassword": "ha-secret",
			"timezone": "America/Los_Angeles", "standbyTimeout": 900.0, "temperatureOffset": "8", "homekit": false,
			"emptyTankDistance": 139.0, "fullTankDistance": 3.0, "pid": "20.590,0.229,91.817,0.741",
			"sunriseIdle": "#FF2DA0", "sunriseActive": "#0000FF", "sunriseFinished": "#00FF00", "sunriseError": "#FF0000",
			"sunriseExtBrightness": 75.0, "flushDuration": 5.0, "machineProfileCapabilities": map[string]any{"pressure": true},
			"readOnlyThing": "fixed",
		},
		Profiles: []map[string]any{
			{"id": "9bar", "label": "9 Bar Espresso", "type": "standard", "temperature": 93.0, "dose": 18.0, "selected": true, "favorite": true, "utility": false,
				"phases": []any{map[string]any{"name": "Pump", "phase": "brew", "valve": 1.0, "duration": 28.0, "temperature": 0.0,
					"pump":    map[string]any{"target": "pressure", "pressure": 9.0, "flow": 0.0},
					"targets": []any{map[string]any{"type": "volumetric", "operator": "gte", "value": 36.0}}}}},
			{"id": "bloom", "label": "Merry & Bright Bloom", "type": "pro", "temperature": 92.0, "dose": 18.0, "selected": false, "favorite": true, "utility": false,
				"phases": []any{
					map[string]any{"name": "Fill", "phase": "preinfusion", "duration": 12.0, "temperature": 92.0, "pump": map[string]any{"target": "pressure", "pressure": 3.0}},
					map[string]any{"name": "Peak", "phase": "brew", "duration": 8.0, "temperature": 92.0, "pump": map[string]any{"target": "pressure", "pressure": 9.0}},
				}},
			{"id": "flush", "label": "Flush", "type": "standard", "temperature": 93.0, "utility": true, "selected": false,
				"phases": []any{map[string]any{"name": "Flush", "phase": "brew", "duration": 10.0, "pump": 100.0}}},
		},
		Slogs: map[uint32][]byte{},
		conns: map[*websocket.Conn]chan []byte{},
	}
	vol := 36.5
	mp := 9.1
	d.Index = gaggimate.EncodeIndex(43, []gaggimate.IndexEntry{
		{ID: 41, Timestamp: 1798000000, DurationMs: 30500, Flags: gaggimate.FlagCompleted, ProfileID: "9bar", ProfileName: "9 Bar Espresso", Volume: &vol, MaxPressure: &mp},
		{ID: 40, Timestamp: 1797990000, DurationMs: 5000, Flags: gaggimate.FlagCompleted | gaggimate.FlagDeleted, ProfileID: "9bar", ProfileName: "9 Bar Espresso"},
	})
	d.Srv = httptest.NewServer(http.HandlerFunc(d.serve))
	return d
}

// Host returns host:port for the CLI --host flag.
func (d *Device) Host() string { return strings.TrimPrefix(d.Srv.URL, "http://") }

// Close stops the server.
func (d *Device) Close() { d.DropWS(); d.Srv.CloseClientConnections(); d.Srv.Close() }

// DropWS abruptly closes all WebSocket connections (like a device reboot or
// Wi-Fi drop). httptest does not track hijacked connections, so Close alone
// would leave them open.
func (d *Device) DropWS() {
	d.Mu.Lock()
	cs := make([]*websocket.Conn, 0, len(d.conns))
	for c := range d.conns {
		cs = append(cs, c)
	}
	d.Mu.Unlock()
	for _, c := range cs {
		c.CloseNow()
	}
}

// Got returns received WS message types in order.
func (d *Device) Got() []string {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	var out []string
	for _, m := range d.Received {
		out = append(out, m["tp"].(string))
	}
	return out
}

// Start begins a process as if the button had been pressed on the machine.
func (d *Device) Start() {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	d.active, d.finished, d.startedAt = true, false, time.Now()
}

// Active reports whether the fake pump is running.
func (d *Device) Active() bool { d.Mu.Lock(); defer d.Mu.Unlock(); return d.active }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (d *Device) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/ws":
		d.serveWS(w, r)
	case r.URL.Path == "/api/status":
		d.Mu.Lock()
		v := map[string]any{"mode": d.Mode, "tt": d.TT, "ct": d.CT}
		d.Mu.Unlock()
		writeJSON(w, v)
	case r.URL.Path == "/api/settings" && r.Method == http.MethodGet:
		d.Mu.Lock()
		b, _ := json.Marshal(d.Settings)
		d.Mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
	case r.URL.Path == "/api/settings" && r.Method == http.MethodPost:
		_ = r.ParseForm()
		d.Mu.Lock()
		for k, vs := range r.PostForm {
			if k == "readOnlyThing" {
				continue // device ignores it
			}
			v := vs[0]
			switch cur := d.Settings[k].(type) {
			case bool:
				d.Settings[k] = v == "1" || v == "true"
			case float64:
				if f, err := strconv.ParseFloat(v, 64); err == nil {
					d.Settings[k] = f
				} else {
					d.Settings[k] = cur
				}
			default:
				d.Settings[k] = v
			}
		}
		b, _ := json.Marshal(d.Settings)
		d.Mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
	case r.URL.Path == "/api/scales/info":
		writeJSON(w, map[string]any{"connected": false, "name": "", "uuid": ""})
	case r.URL.Path == "/api/scales/list":
		writeJSON(w, []any{map[string]any{"name": "Decent Scale", "uuid": "aa:bb"}})
	case r.URL.Path == "/api/scales/scan" && r.Method == http.MethodPost:
		writeJSON(w, map[string]any{"ok": true})
		go func() {
			time.Sleep(50 * time.Millisecond)
			d.broadcast(map[string]any{"tp": "evt:scale:scan:complete"})
		}()
	case r.URL.Path == "/api/scales/connect" && r.Method == http.MethodPost:
		_ = r.ParseForm()
		uuid := r.PostForm.Get("uuid")
		d.Mu.Lock()
		ok := d.ScaleConnectOK
		d.Mu.Unlock()
		writeJSON(w, map[string]any{"ok": true})
		go func() {
			time.Sleep(50 * time.Millisecond)
			if ok {
				d.broadcast(map[string]any{"tp": "evt:scale:connect:success", "uuid": uuid})
			} else {
				d.broadcast(map[string]any{"tp": "evt:scale:connect:error", "error": "not found"})
			}
		}()
	case r.URL.Path == "/api/scales/forget" && r.Method == http.MethodPost:
		writeJSON(w, map[string]any{"ok": true})
	case r.URL.Path == "/api/history/index.bin" || r.URL.Path == "/api/history/recent.bin":
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(d.Index)
	case strings.HasPrefix(r.URL.Path, "/api/history/") && strings.HasSuffix(r.URL.Path, ".slog"):
		id, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/history/"), ".slog"))
		if b, ok := d.Slogs[uint32(id)]; ok {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(b)
			return
		}
		fallthrough
	default:
		// Like the real device: unknown routes return the SPA with 200.
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!DOCTYPE html><html><body>GaggiMate</body></html>"))
	}
}

func (d *Device) broadcast(v any) {
	b, _ := json.Marshal(v)
	d.Mu.Lock()
	defer d.Mu.Unlock()
	for _, ch := range d.conns {
		select {
		case ch <- b:
		default:
		}
	}
}

func (d *Device) serveWS(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan []byte, 256)
	d.Mu.Lock()
	d.conns[c] = out
	d.Mu.Unlock()
	defer func() {
		d.Mu.Lock()
		delete(d.conns, c)
		d.Mu.Unlock()
		c.CloseNow()
	}()
	go func() { // writer
		t := time.NewTicker(d.Tick)
		defer t.Stop()
		n := 0
		for {
			select {
			case <-ctx.Done():
				return
			case b := <-out:
				if c.Write(ctx, websocket.MessageText, b) != nil {
					cancel()
					return
				}
			case <-t.C:
				for _, f := range d.statusFrames(n) {
					b, _ := json.Marshal(f)
					if c.Write(ctx, websocket.MessageText, b) != nil {
						cancel()
						return
					}
				}
				n++
			}
		}
	}()
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		var m map[string]any
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		d.Mu.Lock()
		d.Received = append(d.Received, m)
		d.Mu.Unlock()
		if resp := d.handle(m); resp != nil {
			if rid, ok := m["rid"]; ok {
				resp["rid"] = rid
			}
			resp["tp"] = "res:" + strings.TrimPrefix(m["tp"].(string), "req:")
			b, _ := json.Marshal(resp)
			select {
			case out <- b:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (d *Device) selectedLocked() map[string]any {
	for _, p := range d.Profiles {
		if p["selected"] == true {
			return p
		}
	}
	return map[string]any{}
}

// statusFrames builds the periodic evt:status frames (and advances the process).
func (d *Device) statusFrames(n int) []map[string]any {
	d.Mu.Lock()
	var events []map[string]any
	if d.active {
		d.elapsed = time.Since(d.startedAt)
		if d.elapsed >= d.ShotLen {
			events = d.finishLocked()
		}
	}
	f := map[string]any{"tp": "evt:status", "ct": d.CT, "tt": d.TT, "pr": 0.05, "fl": 0.0, "pw": 0.0, "hp": 10.0,
		"wl": 80.0, "tof": d.TOF + float64(n%3), "lnk": "ble", "rssi": -55.0, "bw": 0.0, "cw": 0.0, "process": nil}
	if d.active {
		pr := 9.0
		if d.elapsed < 100*time.Millisecond {
			pr = 16.0 // start spike
		}
		label := "Fill"
		if d.elapsed > d.ShotLen/2 {
			label = "Peak"
		}
		f["pr"], f["fl"], f["pw"] = pr, 2.0, 60.0
		f["process"] = map[string]any{"a": 1, "s": "brew", "l": label, "e": float64(d.elapsed.Milliseconds()), "tt": "time", "pt": 1000}
	} else if d.finished {
		f["process"] = map[string]any{"a": 0, "s": "brew", "l": "Finished", "e": float64(d.elapsed.Milliseconds()), "tt": "time"}
	}
	frames := []map[string]any{}
	if n%5 == 0 {
		sel := d.selectedLocked()
		frames = append(frames, map[string]any{"tp": "evt:status", "m": d.Mode, "p": sel["label"], "puid": sel["id"], "bc": false, "led": true,
			"sys": map[string]any{"s": "ready", "m": "", "c": 0}, "warn": []any{map[string]any{"k": "water", "l": 1, "a": false}, map[string]any{"k": "flush", "l": 1, "a": true}}})
	}
	frames = append(frames, f)
	d.Mu.Unlock()
	for _, e := range events {
		frames = append(frames, e)
	}
	return frames
}

func (d *Device) finishLocked() []map[string]any {
	d.active = false
	d.finished = true
	id := d.NextShotID
	d.NextShotID++
	return []map[string]any{
		{"tp": "evt:shot-finished-stats", "maxPressure": 9.0, "avgFlow": 2.0},
		{"tp": "evt:history-shot-saved", "id": id},
	}
}

func (d *Device) handle(m map[string]any) map[string]any {
	tp, _ := m["tp"].(string)
	d.Mu.Lock()
	defer d.Mu.Unlock()
	switch tp {
	case "req:change-mode":
		if d.StuckMode {
			break
		}
		mode, _ := m["mode"].(float64)
		d.Mode = int(mode)
		switch d.Mode {
		case 0:
			d.TT = 0
		case 1:
			d.TT = d.selectedLocked()["temperature"].(float64)
		case 2:
			d.TT = 145
		}
	case "req:process:activate", "req:flush:start":
		if d.NoStart || d.Mode != 1 {
			break
		}
		if d.Confirm && m["ignoreWarnings"] != true && tp == "req:process:activate" {
			go d.broadcast(map[string]any{"tp": "evt:brew:confirm", "warn": []any{map[string]any{"k": "water", "l": 1, "a": true}}})
			break
		}
		d.active, d.finished, d.startedAt = true, false, time.Now()
		if tp == "req:flush:start" {
			return map[string]any{}
		}
	case "req:process:deactivate", "req:flush:stop":
		if d.active {
			ev := d.finishLocked()
			go func() {
				for _, e := range ev {
					d.broadcast(e)
				}
			}()
		}
	case "req:process:clear":
		d.finished = false
	case "req:autotune-start":
		if d.AutotuneSilent {
			break
		}
		if d.AutotuneFail {
			go d.broadcast(map[string]any{"tp": "evt:autotune-failed"})
			break
		}
		go func() {
			time.Sleep(100 * time.Millisecond)
			d.broadcast(map[string]any{"tp": "evt:autotune-result", "pid": "21.0,0.3,90.0,0.7"})
		}()
	case "req:profiles:list":
		b, _ := json.Marshal(d.Profiles)
		var ps []any
		_ = json.Unmarshal(b, &ps)
		return map[string]any{"profiles": ps}
	case "req:profiles:load":
		for _, p := range d.Profiles {
			if p["id"] == m["id"] {
				b, _ := json.Marshal(p)
				var cp map[string]any
				_ = json.Unmarshal(b, &cp)
				return map[string]any{"profile": cp}
			}
		}
		return map[string]any{"error": "Profile not found"}
	case "req:profiles:save":
		p, _ := m["profile"].(map[string]any)
		id, _ := p["id"].(string)
		if id == "" {
			id = "new" + strconv.Itoa(len(d.Profiles))
			p["id"] = id
		}
		for i, q := range d.Profiles {
			if q["id"] == id {
				p["selected"] = q["selected"]
				d.Profiles[i] = p
				return map[string]any{"profile": p}
			}
		}
		p["selected"] = false
		d.Profiles = append(d.Profiles, p)
		return map[string]any{"profile": p}
	case "req:profiles:select":
		found := false
		for _, p := range d.Profiles {
			if p["id"] == m["id"] {
				found = true
			}
		}
		if !found {
			return map[string]any{"error": "Profile not found"}
		}
		for _, p := range d.Profiles {
			p["selected"] = p["id"] == m["id"]
		}
		return map[string]any{}
	case "req:profiles:delete":
		for i, p := range d.Profiles {
			if p["id"] == m["id"] {
				d.Profiles = append(d.Profiles[:i], d.Profiles[i+1:]...)
				break
			}
		}
		return map[string]any{}
	case "req:profiles:favorite", "req:profiles:unfavorite":
		for _, p := range d.Profiles {
			if p["id"] == m["id"] {
				p["favorite"] = tp == "req:profiles:favorite"
				return map[string]any{}
			}
		}
		return map[string]any{"error": "Profile not found"}
	case "req:history:delete":
		return map[string]any{}
	case "req:never-replies":
		return nil
	}
	return nil
}
