package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"gaggictl/internal/fakedev"
)

type result struct {
	code        int
	out, errOut string
}

func (r result) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.out), &m); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, r.out)
	}
	return m
}

func newDev(t *testing.T) *fakedev.Device {
	t.Helper()
	d := fakedev.New()
	t.Cleanup(d.Close)
	return d
}

// runCLI runs gaggictl against the fake device with a hard deadline so a hung
// command fails the test instead of the suite.
func runCLI(t *testing.T, d *fakedev.Device, stdin string, tty bool, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out, errOut bytes.Buffer
	full := args
	if d != nil {
		full = append([]string{"--host", d.Host(), "--timeout", "3s"}, args...)
	}
	start := time.Now()
	defer func() {
		if el := time.Since(start); el > time.Second {
			t.Logf("slow: gaggictl %v took %v", args, el.Round(time.Millisecond))
		}
	}()
	done := make(chan int, 1)
	go func() { done <- run(ctx, full, &out, &errOut, strings.NewReader(stdin), tty, 20*time.Millisecond) }()
	select {
	case code := <-done:
		return result{code, out.String(), errOut.String()}
	case <-time.After(25 * time.Second):
		t.Fatalf("gaggictl %v did not terminate", args)
		return result{}
	}
}

func cli(t *testing.T, d *fakedev.Device, args ...string) result {
	t.Helper()
	return runCLI(t, d, "", false, args...)
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../gaggimate/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func expectCode(t *testing.T, r result, want int) {
	t.Helper()
	if r.code != want {
		t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", r.code, want, r.out, r.errOut)
	}
}

func contains(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("missing %q in:\n%s", sub, s)
		}
	}
}

func notContains(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			t.Errorf("unexpected %q in:\n%s", sub, s)
		}
	}
}
