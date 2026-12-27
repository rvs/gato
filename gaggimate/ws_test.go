package gaggimate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// wsPeer is the server side of one test connection.
type wsPeer struct {
	t    *testing.T
	c    *websocket.Conn
	ctx  context.Context
	recv chan map[string]any
}

func (p *wsPeer) send(v any) {
	b, _ := json.Marshal(v)
	if err := p.c.Write(p.ctx, websocket.MessageText, b); err != nil {
		p.t.Logf("server write: %v", err)
	}
}

func (p *wsPeer) sendRaw(s string) { p.c.Write(p.ctx, websocket.MessageText, []byte(s)) }

func (p *wsPeer) next() map[string]any {
	select {
	case m := <-p.recv:
		return m
	case <-time.After(3 * time.Second):
		p.t.Fatal("server: no message from client")
		return nil
	}
}

// startWS runs script for each connection and returns a connected client.
func startWS(t *testing.T, script func(p *wsPeer)) *WS {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p := &wsPeer{t: t, c: c, ctx: ctx, recv: make(chan map[string]any, 16)}
		go func() {
			for {
				_, b, err := c.Read(ctx)
				if err != nil {
					cancel()
					return
				}
				var m map[string]any
				json.Unmarshal(b, &m)
				p.recv <- m
			}
		}()
		script(p)
		<-ctx.Done()
	}))
	t.Cleanup(srv.Close)
	w, err := DialWSURL(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	return w
}

func TestRequestCorrelatesOutOfOrderReplies(t *testing.T) {
	w := startWS(t, func(p *wsPeer) {
		a, b := p.next(), p.next()
		p.send(map[string]any{"tp": "evt:status", "ct": 90.0})
		p.send(map[string]any{"tp": "res:profiles:load", "rid": "someone-else", "profile": map[string]any{"id": "wrong"}})
		p.sendRaw("not json")
		p.send(map[string]any{"tp": "res:profiles:load", "rid": b["rid"], "profile": map[string]any{"id": b["id"]}})
		p.send(map[string]any{"tp": "res:profiles:load", "rid": a["rid"], "profile": map[string]any{"id": a["id"]}})
	})
	var wg sync.WaitGroup
	got := make([]string, 2)
	errs := make([]error, 2)
	for i, id := range []string{"first", "second"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := w.LoadProfile(context.Background(), id)
			got[i], errs[i] = p.ID(), err
		}()
		time.Sleep(50 * time.Millisecond) // deterministic send order
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || got[0] != "first" || got[1] != "second" {
		t.Fatalf("got %v errs %v", got, errs)
	}
}

func TestRequestSendsTypeRidAndParams(t *testing.T) {
	seen := make(chan map[string]any, 1)
	w := startWS(t, func(p *wsPeer) {
		m := p.next()
		seen <- m
		p.send(map[string]any{"tp": "res:profiles:select", "rid": m["rid"]})
	})
	if err := w.SelectProfile(context.Background(), "9bar"); err != nil {
		t.Fatal(err)
	}
	m := <-seen
	uuid := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	if m["tp"] != "req:profiles:select" || m["id"] != "9bar" || !uuid.MatchString(m["rid"].(string)) {
		t.Errorf("request = %v", m)
	}
}

func TestRequestDeviceError(t *testing.T) {
	w := startWS(t, func(p *wsPeer) {
		m := p.next()
		p.send(map[string]any{"tp": "res:profiles:load", "rid": m["rid"], "error": "Profile not found"})
		m = p.next()
		p.send(map[string]any{"tp": "res:profiles:save", "rid": m["rid"], "success": false})
	})
	_, err := w.LoadProfile(context.Background(), "nope")
	var re *RequestError
	if !errors.As(err, &re) || re.Msg != "Profile not found" || re.Type != "req:profiles:load" {
		t.Fatalf("err = %v", err)
	}
	_, err = w.SaveProfile(context.Background(), Profile{"label": "x"})
	if !errors.As(err, &re) || re.Msg != "request failed" {
		t.Fatalf("success:false err = %v", err)
	}
}

func TestRequestTimeoutAndCleanup(t *testing.T) {
	w := startWS(t, func(p *wsPeer) { p.next() })
	w.RequestTimeout = 150 * time.Millisecond
	start := time.Now()
	_, err := w.Request(context.Background(), "req:never", nil, nil)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > time.Second {
		t.Errorf("took %v", d)
	}
	w.mu.Lock()
	n := len(w.pending)
	w.mu.Unlock()
	if n != 0 {
		t.Errorf("pending not cleaned: %d", n)
	}
	// caller cancellation is reported as cancellation, not timeout
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := w.Request(ctx, "req:x", nil, nil); errors.Is(err, ErrTimeout) || err == nil {
		t.Errorf("cancelled err = %v", err)
	}
	if _, err := w.Request(context.Background(), "evt:status", nil, nil); err == nil {
		t.Error("non-req type should be rejected")
	}
}

func TestRequestFailsFastWhenConnectionCloses(t *testing.T) {
	w := startWS(t, func(p *wsPeer) {
		p.next()
		p.c.Close(websocket.StatusGoingAway, "reboot")
	})
	w.RequestTimeout = 5 * time.Second
	start := time.Now()
	_, err := w.Request(context.Background(), "req:profiles:list", nil, nil)
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
	select {
	case <-w.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed")
	}
	if w.Err() == nil {
		t.Error("Err() should report why")
	}
	if err := w.Send(context.Background(), map[string]any{"tp": "x"}); err == nil {
		t.Error("send after close should fail")
	}
	sub := w.Subscribe()
	if _, ok := <-sub.C; ok {
		t.Error("subscription on dead connection should be closed")
	}
}

func recvType(t *testing.T, s *Subscription) string {
	t.Helper()
	select {
	case m, ok := <-s.C:
		if !ok {
			return "<closed>"
		}
		return m.Type
	case <-time.After(2 * time.Second):
		t.Fatal("no message")
		return ""
	}
}

func TestSubscribeFilters(t *testing.T) {
	go1 := make(chan struct{})
	w := startWS(t, func(p *wsPeer) {
		<-go1
		for _, tp := range []string{"evt:status", "res:x", "evt:autotune-result", "evt:scale:connect:success", "evt:shot-finished-stats"} {
			p.send(map[string]any{"tp": tp})
		}
	})
	all := w.Subscribe()
	exact := w.Subscribe("evt:autotune-result", "evt:shot-finished-stats")
	prefix := w.Subscribe("evt:")
	star := w.Subscribe("evt:scale*")
	closed := w.Subscribe()
	closed.Close()
	closed.Close() // idempotent
	close(go1)
	for _, want := range []string{"evt:status", "res:x", "evt:autotune-result", "evt:scale:connect:success", "evt:shot-finished-stats"} {
		if got := recvType(t, all); got != want {
			t.Errorf("all: %s want %s", got, want)
		}
	}
	for _, want := range []string{"evt:autotune-result", "evt:shot-finished-stats"} {
		if got := recvType(t, exact); got != want {
			t.Errorf("exact: %s want %s", got, want)
		}
	}
	for _, want := range []string{"evt:status", "evt:autotune-result", "evt:scale:connect:success", "evt:shot-finished-stats"} {
		if got := recvType(t, prefix); got != want {
			t.Errorf("prefix: %s want %s", got, want)
		}
	}
	if got := recvType(t, star); got != "evt:scale:connect:success" {
		t.Errorf("star: %s", got)
	}
	if _, ok := <-closed.C; ok {
		t.Error("closed subscription delivered")
	}
}

func TestStatusMerging(t *testing.T) {
	step := make(chan struct{})
	w := startWS(t, func(p *wsPeer) {
		// static frame without ct first, like the real device
		p.send(map[string]any{"tp": "evt:status", "m": 1, "p": "Bloom", "puid": "abc", "led": true,
			"warn": []any{map[string]any{"k": "water", "l": 1, "a": false}, map[string]any{"k": "flush", "l": 1, "a": true}, map[string]any{"k": "legacy"}}})
		p.send(map[string]any{"tp": "evt:status", "ct": 92.5, "tt": 93, "pr": 8.9, "pw": 60,
			"process": map[string]any{"a": 1, "s": "brew", "l": "Peak", "e": 12000, "tt": "time", "pt": 8000}})
		<-step
		p.send(map[string]any{"tp": "evt:status", "ct": 92.0, "process": nil})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s, m, err := w.WaitStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode == nil || *s.Mode != 1 || s.SelectedID != "abc" || s.CurrentTemp != 92.5 || s.Pressure != 8.9 || !s.LEDControl {
		t.Errorf("merged = %+v", s)
	}
	if !s.ProcessActive() || s.Process.Label != "Peak" || s.Process.ElapsedMs != 12000 {
		t.Errorf("process = %+v", s.Process)
	}
	if got := strings.Join(s.ActiveWarnings(), ","); got != "flush,legacy" {
		t.Errorf("active warnings = %s (missing 'a' counts as active)", got)
	}
	if _, ok := m["tp"]; ok {
		t.Error("tp should not be merged into state")
	}
	close(step)
	s, _, err = w.NextStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.ProcessActive() || s.Process != nil || s.CurrentTemp != 92 || s.SelectedID != "abc" {
		t.Errorf("after update = %+v", s)
	}
}

func TestWaitStatusTimesOutWithoutCT(t *testing.T) {
	w := startWS(t, func(p *wsPeer) {
		p.send(map[string]any{"tp": "evt:status", "m": 0}) // never a ct frame
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, _, err := w.WaitStatus(ctx); !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	if _, _, ok := w.StatusState(); ok {
		t.Error("gotCT should be false")
	}
	ctx2, c2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer c2()
	if _, _, err := w.NextStatus(ctx2); !errors.Is(err, ErrTimeout) {
		t.Errorf("NextStatus err = %v", err)
	}
}

func TestSlowSubscriberDoesNotBlock(t *testing.T) {
	const n = 1500 // more than the subscription buffer
	w := startWS(t, func(p *wsPeer) {
		for i := 0; i < n; i++ {
			p.send(map[string]any{"tp": "evt:status", "ct": float64(i)})
		}
		m := p.next()
		p.send(map[string]any{"tp": "res:profiles:list", "rid": m["rid"], "profiles": []any{}})
	})
	slow := w.Subscribe() // never read
	_ = slow
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := w.ListProfiles(ctx); err != nil {
		t.Fatalf("request blocked by slow subscriber: %v", err)
	}
	for {
		s, _, _ := w.StatusState()
		if s.CurrentTemp == n-1 {
			break
		}
		if _, _, err := w.NextStatus(ctx); err != nil {
			t.Fatal(err)
		}
	}
	w.mu.Lock()
	dropped := slow.Dropped
	w.mu.Unlock()
	if dropped == 0 {
		t.Error("expected drops to be counted")
	}
}

func TestDialFailsWithinTimeout(t *testing.T) {
	start := time.Now()
	_, err := DialWSURL(context.Background(), "ws://127.0.0.1:1/ws", 500*time.Millisecond)
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
	// HTTP server that is not a websocket (like an unknown route returning HTML)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>")) }))
	defer srv.Close()
	if _, err := DialWSURL(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), time.Second); err == nil {
		t.Error("expected handshake failure")
	}
}

func TestStatusFromMapTolerant(t *testing.T) {
	s := StatusFromMap(map[string]any{"ct": 93.0, "led": 1.0, "bc": "weird", "pr": 2.0})
	if s.CurrentTemp != 93 || !s.LEDControl || s.Pressure != 2 {
		t.Errorf("tolerant decode = %+v", s)
	}
	if NewRID() == NewRID() {
		t.Error("rids must be unique")
	}
}
