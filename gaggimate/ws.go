package gaggimate

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Message is one JSON frame received from the device.
type Message struct {
	Type   string          // "tp" field
	Raw    json.RawMessage // full frame
	Fields map[string]any  // decoded frame
	At     time.Time
}

// Decode unmarshals the frame into v.
func (m Message) Decode(v any) error { return json.Unmarshal(m.Raw, v) }

// Subscription delivers messages of selected types.
type Subscription struct {
	C       <-chan Message
	c       chan Message
	types   map[string]bool // empty = all
	prefix  []string
	ws      *WS
	id      int
	Dropped int
}

// Close unsubscribes.
func (s *Subscription) Close() { s.ws.unsubscribe(s.id) }

func (s *Subscription) wants(tp string) bool {
	if len(s.types) == 0 && len(s.prefix) == 0 {
		return true
	}
	if s.types[tp] {
		return true
	}
	for _, p := range s.prefix {
		if strings.HasPrefix(tp, p) {
			return true
		}
	}
	return false
}

// WS is a WebSocket connection to the device with request/response
// correlation (rid) and event fan-out.
type WS struct {
	conn    *websocket.Conn
	wmu     sync.Mutex
	mu      sync.Mutex
	subs    map[int]*Subscription
	nextSub int
	pending map[string]chan Message
	state   map[string]any // merged evt:status
	gotCT   bool
	stateCh chan struct{} // closed+replaced on each status update
	done    chan struct{}
	err     error
	// RequestTimeout bounds Request when ctx has no deadline (default 15s).
	RequestTimeout time.Duration
}

// DialWS connects to ws://host/ws.
func (c *Client) DialWS(ctx context.Context) (*WS, error) {
	return DialWSURL(ctx, c.WSURL(), c.Timeout)
}

// DialWSURL connects to a WebSocket URL; timeout bounds the handshake.
func DialWSURL(ctx context.Context, url string, timeout time.Duration) (*WS, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, _, err := websocket.Dial(dctx, url, nil)
	if err != nil {
		return nil, fmt.Errorf("websocket dial %s: %w", url, err)
	}
	conn.SetReadLimit(16 << 20)
	w := &WS{
		conn: conn, subs: map[int]*Subscription{}, pending: map[string]chan Message{},
		state: map[string]any{}, stateCh: make(chan struct{}), done: make(chan struct{}),
		RequestTimeout: timeout + 5*time.Second,
	}
	go w.readLoop()
	return w, nil
}

// Done is closed when the connection ends.
func (w *WS) Done() <-chan struct{} { return w.done }

// Err returns the reason the connection ended.
func (w *WS) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

// Close closes the connection.
func (w *WS) Close() error {
	return w.conn.Close(websocket.StatusNormalClosure, "bye")
}

func (w *WS) readLoop() {
	var err error
	defer func() {
		w.mu.Lock()
		if w.err == nil {
			w.err = err
		}
		for _, s := range w.subs {
			close(s.c)
		}
		w.subs = map[int]*Subscription{}
		w.mu.Unlock()
		close(w.done)
	}()
	for {
		var data []byte
		_, data, err = w.conn.Read(context.Background())
		if err != nil {
			return
		}
		var f map[string]any
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		tp, _ := f["tp"].(string)
		msg := Message{Type: tp, Raw: append(json.RawMessage(nil), data...), Fields: f, At: time.Now()}
		w.dispatch(msg)
	}
}

func (w *WS) dispatch(msg Message) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if msg.Type == "evt:status" {
		for k, v := range msg.Fields {
			if k != "tp" {
				w.state[k] = v
			}
		}
		if _, ok := msg.Fields["ct"]; ok {
			w.gotCT = true
		}
		close(w.stateCh)
		w.stateCh = make(chan struct{})
	}
	if rid, ok := msg.Fields["rid"].(string); ok && strings.HasPrefix(msg.Type, "res:") {
		if ch, ok := w.pending[rid]; ok {
			delete(w.pending, rid)
			ch <- msg // buffered 1
		}
	}
	for _, s := range w.subs {
		if !s.wants(msg.Type) {
			continue
		}
		select {
		case s.c <- msg:
		default:
			s.Dropped++
		}
	}
}

// Subscribe returns a subscription for the given message types. A type ending
// in ":" or "*" is a prefix match (e.g. "evt:"). No types = everything.
func (w *WS) Subscribe(types ...string) *Subscription {
	c := make(chan Message, 1024)
	s := &Subscription{C: c, c: c, types: map[string]bool{}, ws: w}
	for _, t := range types {
		if strings.HasSuffix(t, "*") {
			s.prefix = append(s.prefix, strings.TrimSuffix(t, "*"))
		} else if strings.HasSuffix(t, ":") {
			s.prefix = append(s.prefix, t)
		} else {
			s.types[t] = true
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.done:
		close(c)
		return s
	default:
	}
	w.nextSub++
	s.id = w.nextSub
	w.subs[s.id] = s
	return s
}

func (w *WS) unsubscribe(id int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if s, ok := w.subs[id]; ok {
		delete(w.subs, id)
		close(s.c)
	}
}

// Send writes a fire-and-forget message, e.g. {"tp":"req:process:activate"}.
func (w *WS) Send(ctx context.Context, msg map[string]any) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	w.wmu.Lock()
	defer w.wmu.Unlock()
	return w.conn.Write(ctx, websocket.MessageText, b)
}

// SendType sends {"tp": tp}.
func (w *WS) SendType(ctx context.Context, tp string) error {
	return w.Send(ctx, map[string]any{"tp": tp})
}

// NewRID returns a random UUIDv4 string.
func NewRID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// ErrTimeout is wrapped by request timeouts.
var ErrTimeout = errors.New("timed out")

// RequestError is returned when a res: frame carries an error.
type RequestError struct {
	Type string
	Msg  string
}

func (e *RequestError) Error() string { return fmt.Sprintf("%s: device error: %s", e.Type, e.Msg) }

// Request sends {tp, rid, ...params} and waits for the matching res: frame.
// If out is non-nil the response is decoded into it.
func (w *WS) Request(ctx context.Context, tp string, params map[string]any, out any) (Message, error) {
	if !strings.HasPrefix(tp, "req:") {
		return Message{}, fmt.Errorf("request type %q must start with req:", tp)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, w.RequestTimeout)
		defer cancel()
	}
	rid := NewRID()
	msg := map[string]any{}
	for k, v := range params {
		msg[k] = v
	}
	msg["tp"], msg["rid"] = tp, rid
	ch := make(chan Message, 1)
	w.mu.Lock()
	w.pending[rid] = ch
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.pending, rid)
		w.mu.Unlock()
	}()
	if err := w.Send(ctx, msg); err != nil {
		return Message{}, fmt.Errorf("%s: send: %w", tp, err)
	}
	select {
	case r := <-ch:
		if e := responseError(r.Fields); e != "" {
			return r, &RequestError{Type: tp, Msg: e}
		}
		if out != nil {
			if err := r.Decode(out); err != nil {
				return r, fmt.Errorf("%s: decode response: %w", tp, err)
			}
		}
		return r, nil
	case <-w.done:
		return Message{}, fmt.Errorf("%s: connection closed: %v", tp, w.Err())
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Message{}, fmt.Errorf("%s: no response: %w", tp, ErrTimeout)
		}
		return Message{}, ctx.Err()
	}
}

func responseError(f map[string]any) string {
	switch e := f["error"].(type) {
	case string:
		return e
	case nil:
	default:
		b, _ := json.Marshal(e)
		return string(b)
	}
	if s, ok := f["success"].(bool); ok && !s {
		if m, ok := f["message"].(string); ok {
			return m
		}
		return "request failed"
	}
	return ""
}

// StatusState returns the merged evt:status state so far (copy).
func (w *WS) StatusState() (Status, map[string]any, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	m := make(map[string]any, len(w.state))
	for k, v := range w.state {
		m[k] = v
	}
	return StatusFromMap(m), m, w.gotCT
}

// WaitStatus waits until at least one evt:status with "ct" has arrived and
// returns the merged state.
func (w *WS) WaitStatus(ctx context.Context) (Status, map[string]any, error) {
	for {
		w.mu.Lock()
		ch, ok := w.stateCh, w.gotCT
		w.mu.Unlock()
		if ok {
			s, m, _ := w.StatusState()
			return s, m, nil
		}
		select {
		case <-ch:
		case <-w.done:
			return Status{}, nil, fmt.Errorf("connection closed before status: %v", w.Err())
		case <-ctx.Done():
			return Status{}, nil, fmt.Errorf("waiting for evt:status: %w", ErrTimeout)
		}
	}
}

// NextStatus waits for the next evt:status update after the call and returns the merged state.
func (w *WS) NextStatus(ctx context.Context) (Status, map[string]any, error) {
	w.mu.Lock()
	ch := w.stateCh
	w.mu.Unlock()
	select {
	case <-ch:
		s, m, _ := w.StatusState()
		return s, m, nil
	case <-w.done:
		return Status{}, nil, fmt.Errorf("connection closed: %v", w.Err())
	case <-ctx.Done():
		return Status{}, nil, fmt.Errorf("waiting for evt:status: %w", ErrTimeout)
	}
}
