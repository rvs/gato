package gaggimate

import (
	"encoding/binary"
	"math"
	"os"
	"strings"
	"testing"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// Golden values cross-checked with an independent Python port of the web UI parser.
func TestDecodeIndexRealDevice(t *testing.T) {
	idx, err := DecodeIndex(readFixture(t, "index.bin"))
	if err != nil {
		t.Fatal(err)
	}
	h := idx.Header
	if h.Magic != IndexMagic || h.Version != 1 || h.EntrySize != 128 || h.EntryCount != 9 || h.NextID != 9 {
		t.Fatalf("header = %+v", h)
	}
	if len(idx.Entries) != 9 {
		t.Fatalf("entries = %d", len(idx.Entries))
	}
	byID := map[uint32]IndexEntry{}
	for _, e := range idx.Entries {
		byID[e.ID] = e
	}
	e := byID[7]
	if e.DurationMs != 40496 || e.ProfileName != "Merry & Bright Bloom" || e.ProfileID != "VniIfxmQUT" {
		t.Errorf("entry 7 = %+v", e)
	}
	if e.MaxPressure == nil || !approx(*e.MaxPressure, 16) || e.AvgFlow == nil || !approx(*e.AvgFlow, 1.92) || e.AvgTemp == nil || !approx(*e.AvgTemp, 94.1) {
		t.Errorf("entry 7 stats = %v %v %v", e.MaxPressure, e.AvgFlow, e.AvgTemp)
	}
	if e.Volume != nil {
		t.Errorf("no scale: volume should be nil, got %v", *e.Volume)
	}
	if !e.Completed || e.Deleted || !e.HasNotes || e.Flags != 5 {
		t.Errorf("entry 7 flags = %d %v %v %v", e.Flags, e.Completed, e.Deleted, e.HasNotes)
	}
	if byID[0].Flags != 1 || byID[0].HasNotes {
		t.Errorf("entry 0 flags = %d", byID[0].Flags)
	}
	if e.Time == "" {
		t.Error("Time not set")
	}
}

func TestIndexRoundTrip(t *testing.T) {
	v, p, f, tm := 36.5, 9.1, 2.25, 93.4
	in := []IndexEntry{
		{ID: 3, Timestamp: 1700000000, DurationMs: 30000, Volume: &v, Rating: 4, Flags: FlagCompleted | FlagHasNotes,
			ProfileID: "abc", ProfileName: "Name", AvgTemp: &tm, MaxPressure: &p, AvgFlow: &f},
		{ID: 4, Timestamp: 1700000100, DurationMs: 1, Flags: FlagDeleted, ProfileID: strings.Repeat("x", 40), ProfileName: strings.Repeat("y", 60)},
	}
	idx, err := DecodeIndex(EncodeIndex(5, in))
	if err != nil {
		t.Fatal(err)
	}
	if idx.Header.NextID != 5 || len(idx.Entries) != 2 {
		t.Fatalf("header %+v", idx.Header)
	}
	g := idx.Entries[0]
	if g.ID != 3 || g.Rating != 4 || !g.Completed || !g.HasNotes || g.Deleted || *g.Volume != 36.5 || *g.MaxPressure != 9.1 || *g.AvgFlow != 2.25 || *g.AvgTemp != 93.4 {
		t.Errorf("entry0 = %+v", g)
	}
	g = idx.Entries[1]
	if !g.Deleted || g.Completed || g.Volume != nil || g.MaxPressure != nil {
		t.Errorf("entry1 = %+v", g)
	}
	// over-long strings are truncated to their fixed fields, still NUL-terminated
	if len(g.ProfileID) != 31 || len(g.ProfileName) != 47 {
		t.Errorf("truncation: id %d name %d", len(g.ProfileID), len(g.ProfileName))
	}
}

func TestDecodeIndexErrors(t *testing.T) {
	good := EncodeIndex(1, []IndexEntry{{ID: 1}})
	cases := map[string][]byte{
		"short":     good[:10],
		"truncated": good[:len(good)-1],
		"html":      readFixture(t, "spa-fallback.html"),
	}
	badMagic := append([]byte(nil), good...)
	badMagic[0] = 'X'
	cases["magic"] = badMagic
	badSize := append([]byte(nil), good...)
	binary.LittleEndian.PutUint16(badSize[6:], 64)
	cases["entrysize"] = badSize
	for name, b := range cases {
		if _, err := DecodeIndex(b); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if idx, err := DecodeIndex(EncodeIndex(0, nil)); err != nil || len(idx.Entries) != 0 {
		t.Errorf("empty index: %v %v", idx, err)
	}
}

func TestDecodeShotLogRealDevice(t *testing.T) {
	l, err := DecodeShotLog(readFixture(t, "000007.slog"))
	if err != nil {
		t.Fatal(err)
	}
	if l.Version != 8 || l.SampleSize != 30 || l.HeaderSize != 512 || l.SampleIntervalMs != 250 || l.FieldsMask != 16383 {
		t.Fatalf("header = %+v", l)
	}
	if len(l.Samples) != 162 || l.SamplesExpected != 162 || l.DurationMs != 40496 || l.Incomplete || l.TrailingBytes != 0 {
		t.Fatalf("samples=%d expected=%d dur=%d incomplete=%v", len(l.Samples), l.SamplesExpected, l.DurationMs, l.Incomplete)
	}
	if l.Timestamp != 1798400564 || l.ProfileName != "Merry & Bright Bloom" || l.ProfileID != "VniIfxmQUT" {
		t.Errorf("meta = %d %q %q", l.Timestamp, l.ProfileName, l.ProfileID)
	}
	wantPh := []PhaseTransition{{0, 1, "Soak", 2, "Pressure target"}, {33, 2, "Ramp", 5, "Duration"}, {49, 3, "Peak", 5, "Duration"}, {82, 4, "Decline", 5, "Duration"}}
	if len(l.Phases) != len(wantPh) {
		t.Fatalf("phases = %+v", l.Phases)
	}
	for i := range wantPh {
		if l.Phases[i] != wantPh[i] {
			t.Errorf("phase %d = %+v want %+v", i, l.Phases[i], wantPh[i])
		}
	}
	if l.FinalExitReason != 5 || l.FinalExitLabel != "Duration" {
		t.Errorf("exit = %d %s", l.FinalExitReason, l.FinalExitLabel)
	}
	first := map[string]float64{"t": 45, "tt": 92, "ct": 92.2, "tp": 3, "cp": 16, "fl": 0, "si": 32, "wp": 0}
	last := map[string]float64{"t": 40246, "ct": 90.4, "tp": 6, "cp": 6.1, "fl": 1.81, "pf": 1.9, "pr": 1.3, "wp": 77.1}
	for k, v := range first {
		if !approx(l.Samples[0].Values[k], v) {
			t.Errorf("first[%s] = %v want %v", k, l.Samples[0].Values[k], v)
		}
	}
	for k, v := range last {
		if !approx(l.Samples[161].Values[k], v) {
			t.Errorf("last[%s] = %v want %v", k, l.Samples[161].Values[k], v)
		}
	}
	if l.Samples[0].PhaseName != "Soak" || l.Samples[33].PhaseName != "Ramp" || l.Samples[32].PhaseName != "Soak" || l.Samples[161].Phase != 4 {
		t.Errorf("phase assignment: %q %q %q %d", l.Samples[0].PhaseName, l.Samples[32].PhaseName, l.Samples[33].PhaseName, l.Samples[161].Phase)
	}
	if l.Volume != nil {
		t.Errorf("volume should be nil without scale")
	}
}

func TestDecodeShotLogAbortedShot(t *testing.T) {
	l, err := DecodeShotLog(readFixture(t, "000008.slog"))
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Samples) != 41 || l.DurationMs != 10483 || l.FinalExitReason != 7 || l.FinalExitLabel != "Aborted" {
		t.Errorf("got %d samples, %dms, exit %d %s", len(l.Samples), l.DurationMs, l.FinalExitReason, l.FinalExitLabel)
	}
	if !approx(l.Samples[40].Values["fl"], 9.41) || !approx(l.Samples[40].Values["wp"], 42) {
		t.Errorf("last sample = %v", l.Samples[40].Values)
	}
}

// buildSlog makes a synthetic log for edge cases.
func buildSlog(version, sampleSize int, mask uint32, interval uint16, expected uint32, durMs uint32, rows [][]uint16) []byte {
	hdr := 512
	if version <= 4 {
		hdr = 128
	}
	b := make([]byte, hdr)
	le := binary.LittleEndian
	le.PutUint32(b, ShotLogMagic)
	b[4], b[5] = byte(version), byte(sampleSize)
	le.PutUint16(b[6:], uint16(hdr))
	le.PutUint16(b[8:], interval)
	le.PutUint32(b[12:], mask)
	le.PutUint32(b[16:], expected)
	le.PutUint32(b[20:], durMs)
	copy(b[60:], "Legacy")
	for _, r := range rows {
		for _, v := range r {
			b = le.AppendUint16(b, v)
		}
	}
	return b
}

func TestDecodeShotLogLegacyV4TicksAndSigned(t *testing.T) {
	// fields t, ct, fl (bits 0, 2, 5); 16-bit t in ticks of sampleInterval
	mask := uint32(1<<0 | 1<<2 | 1<<5)
	neg := int16(-150)
	rows := [][]uint16{{0, 930, 0}, {1, 925, uint16(neg)}, {2, 920, 250}}
	l, err := DecodeShotLog(buildSlog(4, 6, mask, 250, 3, 600, rows))
	if err != nil {
		t.Fatal(err)
	}
	if l.HeaderSize != 128 || len(l.Samples) != 3 || l.Phases != nil {
		t.Fatalf("%+v", l)
	}
	if l.Samples[2].Values["t"] != 500 || l.Samples[1].Values["fl"] != -1.5 || l.Samples[2].Values["ct"] != 92 {
		t.Errorf("values = %v %v", l.Samples[1].Values, l.Samples[2].Values)
	}
	if l.DurationMs != 600 || l.Incomplete {
		t.Errorf("duration %d incomplete %v", l.DurationMs, l.Incomplete)
	}
}

func TestDecodeShotLogIncompleteUsesLastSampleTime(t *testing.T) {
	mask := uint32(1<<0 | 1<<9) // t, v (weight)
	// v6+ non-legacy: t is u32 (two u16 words little-endian)
	rows := [][]uint16{{100, 0, 0}, {350, 0, 365}}
	b := buildSlog(7, 6, mask, 250, 0, 9999, rows) // expected=0 -> still recording
	b = append(b, 1)                               // trailing partial sample
	l, err := DecodeShotLog(b)
	if err != nil {
		t.Fatal(err)
	}
	if !l.Incomplete || l.TrailingBytes != 1 || l.DurationMs != 350 {
		t.Errorf("incomplete=%v trailing=%d dur=%d", l.Incomplete, l.TrailingBytes, l.DurationMs)
	}
	if l.Volume == nil || *l.Volume != 36.5 {
		t.Errorf("volume from last sample = %v", l.Volume)
	}
}

func TestDecodeShotLogErrors(t *testing.T) {
	good := buildSlog(4, 2, 1, 250, 1, 0, [][]uint16{{1}})
	if _, err := DecodeShotLog(good); err != nil {
		t.Fatalf("good: %v", err)
	}
	badSize := buildSlog(4, 4, 1, 250, 1, 0, nil) // mask says 1 field = 2 bytes
	badHdr := append([]byte(nil), good...)
	binary.LittleEndian.PutUint16(badHdr[6:], 512)
	for name, b := range map[string][]byte{"short": good[:8], "magic": readFixture(t, "spa-fallback.html"), "sampleSize": badSize, "headerSize": badHdr, "v5 too small": buildSlog(4, 2, 1, 250, 0, 0, nil)[:128]} {
		if name == "v5 too small" {
			b[4] = 5
		}
		if _, err := DecodeShotLog(b); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if IsShotLog(readFixture(t, "spa-fallback.html")) || !IsShotLog(good) {
		t.Error("IsShotLog")
	}
}

func TestSummarizeUsesWaterPumped(t *testing.T) {
	l, err := DecodeShotLog(readFixture(t, "000007.slog"))
	if err != nil {
		t.Fatal(err)
	}
	s := Summarize(l)
	if !approx(s.PumpedMl, 77.1) {
		t.Errorf("PumpedMl = %v, want 77.1 (from wp; ev is always 0 without a scale)", s.PumpedMl)
	}
	if s.MaxPressure != 16 || s.MaxPressureAfter3s != 9.1 {
		t.Errorf("pressure = %v / %v", s.MaxPressure, s.MaxPressureAfter3s)
	}
	if s.Samples != 162 || !approx(s.DurationS, 40.496) {
		t.Errorf("summary = %+v", s)
	}
	if s.AvgTemp < 90 || s.AvgTemp > 97 || s.AvgFlow <= 0 {
		t.Errorf("averages = %+v", s)
	}
	if !s.StartSpike {
		t.Error("expected StartSpike (16 bar at t<3s)")
	}
	// The 16 bar spike tripped Fill's pressure>=2.8 target at sample 0: the log
	// starts in phase index 1, so one leading phase was skipped.
	if s.SkippedLeadingPhases != 1 {
		t.Errorf("SkippedLeadingPhases = %d, want 1", s.SkippedLeadingPhases)
	}
}
