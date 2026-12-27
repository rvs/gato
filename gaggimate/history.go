package gaggimate

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"time"
)

// SIDX shot-history index (GET /api/history/index.bin, recent.bin).

const (
	IndexMagic     = 0x58444953 // "SIDX" little-endian
	IndexEntrySize = 128
	indexHeader    = 32
)

// Flags in an index entry.
const (
	FlagCompleted = 1 << 0
	FlagDeleted   = 1 << 1
	FlagHasNotes  = 1 << 2
)

// IndexHeader is the 32-byte SIDX header.
type IndexHeader struct {
	Magic      uint32 `json:"magic"`
	Version    uint16 `json:"version"`
	EntrySize  uint16 `json:"entrySize"`
	EntryCount uint32 `json:"entryCount"`
	NextID     uint32 `json:"nextId"`
}

// IndexEntry is one shot in the SIDX index. Optional numeric fields are nil when 0/unknown.
type IndexEntry struct {
	ID          uint32   `json:"id"`
	Timestamp   uint32   `json:"timestamp"`
	Time        string   `json:"time"`
	DurationMs  uint32   `json:"durationMs"`
	Volume      *float64 `json:"volume"` // grams, needs scale
	Rating      uint8    `json:"rating"`
	Flags       uint8    `json:"flags"`
	ProfileID   string   `json:"profileId"`
	ProfileName string   `json:"profileName"`
	AvgTemp     *float64 `json:"avgTemp"`
	MaxPressure *float64 `json:"maxPressure"`
	AvgFlow     *float64 `json:"avgFlow"`
	Completed   bool     `json:"completed"`
	Deleted     bool     `json:"deleted"`
	HasNotes    bool     `json:"hasNotes"`
}

// HistoryIndex is a decoded SIDX file.
type HistoryIndex struct {
	Header  IndexHeader  `json:"header"`
	Entries []IndexEntry `json:"entries"`
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func scaled(v uint16, div float64) *float64 {
	if v == 0 {
		return nil
	}
	f := float64(v) / div
	return &f
}

// DecodeIndex parses a SIDX blob.
func DecodeIndex(b []byte) (*HistoryIndex, error) {
	if len(b) < indexHeader {
		return nil, errors.New("history index too small")
	}
	le := binary.LittleEndian
	h := IndexHeader{
		Magic:      le.Uint32(b[0:]),
		Version:    le.Uint16(b[4:]),
		EntrySize:  le.Uint16(b[6:]),
		EntryCount: le.Uint32(b[8:]),
		NextID:     le.Uint32(b[12:]),
	}
	if h.Magic != IndexMagic {
		return nil, fmt.Errorf("bad history index magic 0x%08x", h.Magic)
	}
	if h.EntrySize != IndexEntrySize {
		return nil, fmt.Errorf("unsupported index entry size %d", h.EntrySize)
	}
	need := indexHeader + int(h.EntryCount)*IndexEntrySize
	if len(b) < need {
		return nil, fmt.Errorf("history index truncated: %d bytes, want %d", len(b), need)
	}
	idx := &HistoryIndex{Header: h, Entries: make([]IndexEntry, 0, h.EntryCount)}
	for i := 0; i < int(h.EntryCount); i++ {
		e := b[indexHeader+i*IndexEntrySize:]
		flags := e[15]
		ts := le.Uint32(e[4:])
		idx.Entries = append(idx.Entries, IndexEntry{
			ID:          le.Uint32(e[0:]),
			Timestamp:   ts,
			Time:        time.Unix(int64(ts), 0).Format(time.RFC3339),
			DurationMs:  le.Uint32(e[8:]),
			Volume:      scaled(le.Uint16(e[12:]), 10),
			Rating:      e[14],
			Flags:       flags,
			ProfileID:   cstr(e[16:48]),
			ProfileName: cstr(e[48:96]),
			AvgTemp:     scaled(le.Uint16(e[96:]), 10),
			MaxPressure: scaled(le.Uint16(e[98:]), 10),
			AvgFlow:     scaled(le.Uint16(e[100:]), 100),
			Completed:   flags&FlagCompleted != 0,
			Deleted:     flags&FlagDeleted != 0,
			HasNotes:    flags&FlagHasNotes != 0,
		})
	}
	return idx, nil
}

// EncodeIndex builds a SIDX blob (used by tests and fakes).
func EncodeIndex(nextID uint32, entries []IndexEntry) []byte {
	le := binary.LittleEndian
	b := make([]byte, indexHeader+len(entries)*IndexEntrySize)
	le.PutUint32(b[0:], IndexMagic)
	le.PutUint16(b[4:], 1)
	le.PutUint16(b[6:], IndexEntrySize)
	le.PutUint32(b[8:], uint32(len(entries)))
	le.PutUint32(b[12:], nextID)
	u16 := func(p *float64, mul float64) uint16 {
		if p == nil {
			return 0
		}
		return uint16(*p*mul + 0.5)
	}
	for i, en := range entries {
		e := b[indexHeader+i*IndexEntrySize:]
		le.PutUint32(e[0:], en.ID)
		le.PutUint32(e[4:], en.Timestamp)
		le.PutUint32(e[8:], en.DurationMs)
		le.PutUint16(e[12:], u16(en.Volume, 10))
		e[14] = en.Rating
		e[15] = en.Flags
		copy(e[16:47], en.ProfileID)
		copy(e[48:95], en.ProfileName)
		le.PutUint16(e[96:], u16(en.AvgTemp, 10))
		le.PutUint16(e[98:], u16(en.MaxPressure, 10))
		le.PutUint16(e[100:], u16(en.AvgFlow, 100))
	}
	return b
}

// ---- .slog shot sample logs (format from the web UI bundle) ----

const ShotLogMagic = 1414482003 // 0x544F4853 "SHOT" little-endian

type slogField struct {
	name   string
	signed bool
	scale  float64 // 0 = raw
}

// Bit positions in fieldsMask. Names match the web UI's parser.
var slogFields = map[int]slogField{
	0:  {"t", false, 0},    // time (ms; legacy: ticks * sampleInterval)
	1:  {"tt", false, 10},  // target temp C
	2:  {"ct", false, 10},  // current temp C
	3:  {"tp", false, 10},  // target pressure bar
	4:  {"cp", false, 10},  // current pressure bar
	5:  {"fl", true, 100},  // pump flow ml/s
	6:  {"tf", true, 100},  // target flow ml/s
	7:  {"pf", true, 100},  // puck flow ml/s
	8:  {"vf", true, 100},  // volumetric (scale) flow g/s
	9:  {"v", false, 10},   // weight g
	10: {"ev", false, 10},  // estimated volume ml
	11: {"pr", false, 100}, // puck resistance
	12: {"si", false, 0},   // systemInfo bitfield
	13: {"wp", false, 10},  // water pumped
}

// ExitReasons maps phase transition / final exit reason codes to labels.
var ExitReasons = map[int]string{0: "Unknown", 1: "Volumetric target", 2: "Pressure target", 3: "Flow target",
	4: "Pumped target", 5: "Duration", 6: "Safety timeout", 7: "Aborted", 8: "Hold released", 9: "Ratio target"}

func exitLabel(c int) string {
	if s, ok := ExitReasons[c]; ok {
		return s
	}
	return "Unknown"
}

// PhaseTransition records when a phase started.
type PhaseTransition struct {
	SampleIndex int    `json:"sampleIndex"`
	Phase       int    `json:"phase"`
	Name        string `json:"name"`
	Reason      int    `json:"reason"`
	ReasonLabel string `json:"reasonLabel"`
}

// Sample is one row of a shot log. Values holds the fields present in the log
// (t in ms, temps C, pressures bar, flows ml/s, v grams...).
type Sample struct {
	Values    map[string]float64 `json:"values"`
	Phase     int                `json:"phase"`
	PhaseName string             `json:"phaseName,omitempty"`
}

// ShotLog is a decoded .slog file.
type ShotLog struct {
	Version          int               `json:"version"`
	SampleSize       int               `json:"sampleSize"`
	HeaderSize       int               `json:"headerSize"`
	SampleIntervalMs int               `json:"sampleIntervalMs"`
	FieldsMask       uint32            `json:"fieldsMask"`
	Fields           []string          `json:"fields"`
	SamplesExpected  int               `json:"samplesExpected"`
	DurationMs       int               `json:"durationMs"`
	Timestamp        uint32            `json:"timestamp"`
	ProfileID        string            `json:"profileId"`
	ProfileName      string            `json:"profileName"`
	Volume           *float64          `json:"volume"`
	Incomplete       bool              `json:"incomplete"`
	TrailingBytes    int               `json:"trailingBytes"`
	Phases           []PhaseTransition `json:"phases"`
	FinalExitReason  int               `json:"finalExitReason"`
	FinalExitLabel   string            `json:"finalExitLabel"`
	BrewDelayMs      int               `json:"brewDelayMs"`
	Samples          []Sample          `json:"samples"`
}

// DecodeShotLog parses a .slog blob following the web UI's parser.
func DecodeShotLog(b []byte) (*ShotLog, error) {
	le := binary.LittleEndian
	if len(b) < 16 {
		return nil, errors.New("shot log too small")
	}
	if m := le.Uint32(b); m != ShotLogMagic {
		return nil, fmt.Errorf("bad shot log magic 0x%08x", m)
	}
	l := &ShotLog{Version: int(b[4]), SampleSize: int(b[5]), HeaderSize: int(le.Uint16(b[6:]))}
	wantHdr := 512
	if l.Version <= 4 {
		wantHdr = 128
	}
	if len(b) < wantHdr {
		return nil, fmt.Errorf("shot log too small for v%d header", l.Version)
	}
	if l.HeaderSize != wantHdr {
		return nil, fmt.Errorf("shot log header size %d, want %d", l.HeaderSize, wantHdr)
	}
	l.SampleIntervalMs = int(le.Uint16(b[8:]))
	l.FieldsMask = le.Uint32(b[12:])
	l.SamplesExpected = int(le.Uint32(b[16:]))
	hdrDuration := int(le.Uint32(b[20:]))
	l.Timestamp = le.Uint32(b[24:])
	l.ProfileID = cstr(b[28:60])
	l.ProfileName = cstr(b[60:108])
	finalWeight := le.Uint16(b[108:])
	if l.Version >= 5 {
		n := int(b[458])
		for r := 0; r < n && r < 12; r++ {
			o := 110 + r*29
			reason := int(b[o+3])
			l.Phases = append(l.Phases, PhaseTransition{
				SampleIndex: int(le.Uint16(b[o:])), Phase: int(b[o+2]), Reason: reason,
				ReasonLabel: exitLabel(reason), Name: cstr(b[o+4 : o+29]),
			})
		}
		l.FinalExitReason = int(b[459])
		l.BrewDelayMs = int(le.Uint16(b[460:]))
	}
	l.FinalExitLabel = exitLabel(l.FinalExitReason)
	legacy := l.Version == 6 && l.SampleSize == 26 && l.FieldsMask == 8191
	wideT := l.Version >= 6 && !legacy
	nf := bits.OnesCount32(l.FieldsMask)
	wantSize := nf * 2
	if wideT {
		wantSize += 2
	}
	if l.SampleSize != wantSize {
		return nil, fmt.Errorf("field mask has %d fields (%d bytes) but sample size is %d", nf, wantSize, l.SampleSize)
	}
	type fld struct {
		slogField
		bit int
	}
	var fields []fld
	for i := 0; i < 32; i++ {
		if l.FieldsMask&(1<<i) == 0 {
			continue
		}
		f, ok := slogFields[i]
		if !ok {
			f = slogField{name: fmt.Sprintf("unknown_%d", i)}
		}
		fields = append(fields, fld{f, i})
		l.Fields = append(l.Fields, f.name)
	}
	data := len(b) - l.HeaderSize
	avail := 0
	if l.SampleSize > 0 {
		avail = data / l.SampleSize
		l.TrailingBytes = data - avail*l.SampleSize
	}
	count := avail
	if l.SamplesExpected > 0 && l.SamplesExpected < avail {
		count = l.SamplesExpected
	}
	for s := 0; s < count; s++ {
		o := l.HeaderSize + s*l.SampleSize
		vals := make(map[string]float64, len(fields))
		for _, f := range fields {
			var v float64
			if f.bit == 0 && wideT {
				v = float64(le.Uint32(b[o:]))
				o += 4
			} else {
				raw := le.Uint16(b[o:])
				o += 2
				switch {
				case f.bit == 0:
					v = float64(raw) * float64(l.SampleIntervalMs)
				case f.signed:
					v = float64(int16(raw))
				default:
					v = float64(raw)
				}
				if f.bit != 0 && f.scale > 0 {
					v /= f.scale
				}
			}
			vals[f.name] = v
		}
		sm := Sample{Values: vals}
		if l.Version >= 5 {
			sm.PhaseName = "Phase 1"
			for _, p := range l.Phases {
				if s < p.SampleIndex {
					break
				}
				sm.Phase, sm.PhaseName = p.Phase, p.Name
			}
		}
		l.Samples = append(l.Samples, sm)
	}
	lastT := 0
	if n := len(l.Samples); n > 0 {
		lastT = int(l.Samples[n-1].Values["t"])
	}
	l.Incomplete = l.SamplesExpected == 0 || l.TrailingBytes != 0 || l.SamplesExpected > avail
	if !l.Incomplete && hdrDuration > 0 {
		l.DurationMs = hdrDuration
	} else {
		l.DurationMs = lastT
	}
	if finalWeight > 0 {
		l.Volume = scaled(finalWeight, 10)
	} else if n := len(l.Samples); n > 0 && l.Samples[n-1].Values["v"] > 0 {
		v := l.Samples[n-1].Values["v"]
		l.Volume = &v
	}
	return l, nil
}

// IsShotLog reports whether b starts with the .slog magic.
func IsShotLog(b []byte) bool {
	return len(b) >= 16 && binary.LittleEndian.Uint32(b) == ShotLogMagic
}

// ShotSummary is derived from a ShotLog.
type ShotSummary struct {
	DurationS          float64 `json:"durationS"`
	Samples            int     `json:"samples"`
	MaxPressure        float64 `json:"maxPressure"`
	MaxPressureAfter3s float64 `json:"maxPressureAfter3s"` // ignores the start-of-shot sensor spike
	StartSpike         bool    `json:"startSpike"`         // pressure >= 12 bar in the first 3 s
	AvgFlow            float64 `json:"avgPumpFlow"`        // mean of non-zero pump flow samples, ml/s
	AvgTemp            float64 `json:"avgTemp"`
	PumpedMl           float64 `json:"pumpedMl"`    // water pumped (wp), ml, estimated
	FinalWeight        float64 `json:"finalWeight"` // grams, 0 without scale
	// SkippedLeadingPhases > 0 means the log starts after phase 0, i.e. the first
	// phase(s) ended at sample 0 - typically a pressure target tripped by the spike.
	SkippedLeadingPhases int `json:"skippedLeadingPhases"`
}

// Summarize computes summary statistics for a shot log.
func Summarize(l *ShotLog) ShotSummary {
	s := ShotSummary{DurationS: float64(l.DurationMs) / 1000, Samples: len(l.Samples)}
	var fsum, tsum float64
	var fn, tn int
	for _, sm := range l.Samples {
		v := sm.Values
		s.MaxPressure = math.Max(s.MaxPressure, v["cp"])
		if v["t"] >= 3000 {
			s.MaxPressureAfter3s = math.Max(s.MaxPressureAfter3s, v["cp"])
		} else if v["cp"] >= 12 {
			s.StartSpike = true
		}
		if f := v["fl"]; f > 0 {
			fsum += f
			fn++
		}
		if t := v["ct"]; t > 0 {
			tsum += t
			tn++
		}
		s.PumpedMl = math.Max(s.PumpedMl, math.Max(v["wp"], v["ev"]))
	}
	if fn > 0 {
		s.AvgFlow = math.Round(fsum/float64(fn)*100) / 100
	}
	if tn > 0 {
		s.AvgTemp = math.Round(tsum/float64(tn)*10) / 10
	}
	if l.Volume != nil {
		s.FinalWeight = *l.Volume
	}
	if len(l.Phases) > 0 && l.Phases[0].SampleIndex == 0 {
		s.SkippedLeadingPhases = l.Phases[0].Phase
	}
	return s
}
