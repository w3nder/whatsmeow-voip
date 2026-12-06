package mlow

import (
	"context"
	"encoding/binary"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
)

func pcmRef(t testing.TB, name string) []float32 {
	t.Helper()
	b := fixtureBytes(t, name)
	out := make([]float32, len(b)/2)
	for i := range out {
		out[i] = float32(int16(binary.LittleEndian.Uint16(b[2*i:]))) / 32768.0
	}
	return out
}

func corrLevel(r, o []float32) (float64, float64) {
	n := float64(len(r))
	var mr, mo float64
	for i := range r {
		mr += float64(r[i])
		mo += float64(o[i])
	}
	mr /= n
	mo /= n
	var sxy, sxx, syy float64
	for i := range r {
		dr := float64(r[i]) - mr
		dz := float64(o[i]) - mo
		sxy += dr * dz
		sxx += dr * dr
		syy += dz * dz
	}
	return sxy / math.Sqrt(sxx*syy), math.Sqrt(syy / sxx)
}

func allZero(v []float32) bool {
	for _, s := range v {
		if s != 0 {
			return false
		}
	}
	return true
}

func rms(v []float32) float64 {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	return math.Sqrt(s / float64(len(v)))
}

func decodeAll(t *testing.T, d *Decoder, frames [][]byte) []float32 {
	t.Helper()
	var out []float32
	for _, f := range frames {
		out = append(out, d.Decode(f)...)
	}
	return out
}

func TestInternalFrameCountMatchesTheReferenceGeometry(t *testing.T) {
	for _, c := range []struct {
		ms, want int
		ok       bool
	}{{20, 1, true}, {60, 3, true}, {120, 6, true}, {10, 0, false}} {
		got, ok := internalFrames(c.ms)
		if got != c.want || ok != c.ok {
			t.Fatalf("internalFrames(%d) = %d,%v", c.ms, got, ok)
		}
	}
}

func TestMultiFramePacketDecodesToItsFullDuration(t *testing.T) {
	toc := ParseToc(0x58)
	if toc.FrameMs != 120 || !toc.Active || toc.Sid || toc.StdOpus || toc.SampleRate != 16000 || toc.LowRate {
		t.Fatalf("unexpected toc %+v", toc)
	}
	d := NewDecoder()
	out := d.Decode([]byte{0x58, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x11, 0x22})
	if len(out) != 6*smplIntfLen {
		t.Fatalf("a 120 ms packet must yield 120 ms of PCM, got %d", len(out))
	}
}

func TestSingleFramePacketDecodesToOneInternalFrame(t *testing.T) {
	d := NewDecoder()
	if out := d.Decode([]byte{0x48, 0xAA, 0xBB, 0xCC}); len(out) != smplIntfLen {
		t.Fatalf("a 20 ms packet is one 20 ms frame, got %d", len(out))
	}
}

func TestTenMsActivePacketIsStillDropped(t *testing.T) {
	toc := ParseToc(0x40)
	if toc.FrameMs != 10 || !toc.Active {
		t.Fatalf("unexpected toc %+v", toc)
	}
	d := NewDecoder()
	out := d.Decode([]byte{0x40, 0xAA, 0xBB, 0xCC})
	if len(out) != 160 || !allZero(out) {
		t.Fatalf("10 ms must drop to its declared 10 ms of silence, got %d", len(out))
	}
	if d.hadError {
		t.Fatal("the drop must not open the range decoder")
	}
}

func TestDeclaredDurationSurvivesADtxTransition(t *testing.T) {
	d := NewDecoder()
	d.Decode([]byte{0x58, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x11, 0x22})
	if d.LastPacketSamps() != 6*smplIntfLen {
		t.Fatalf("last packet samps %d", d.LastPacketSamps())
	}
	sid := d.Decode([]byte{0x98, 0xAA, 0xBB, 0xCC})
	if len(sid) != 6*smplIntfLen {
		t.Fatalf("silence occupies the duration the packet declares, got %d", len(sid))
	}
	if d.LastPacketSamps() != 6*smplIntfLen {
		t.Fatal("the cushion must not shrink")
	}
	d.Decode([]byte{0x50, 0xAA, 0xBB, 0xCC})
	if d.LastPacketSamps() != 3*smplIntfLen {
		t.Fatalf("a move to 60 ms must be learned, got %d", d.LastPacketSamps())
	}
}

func envelopeFromRealFrames(t *testing.T) ([]byte, [][]byte) {
	t.Helper()
	frames := fixtureFrames(t, "wasm_derived_frames.json")
	for k := 0; k+1 < len(frames); k++ {
		a, b := frames[k], frames[k+1]
		if len(a) < 2 || len(b) < 2 || len(a) >= 252 {
			continue
		}
		if a[0]&0x80 != 0 || b[0]&0x80 != 0 || !ParseToc(a[0]).Active || !ParseToc(b[0]).Active {
			continue
		}
		env := []byte{0x82 | (a[0] & 0x39), 0x02, byte(len(a))}
		env = append(env, a...)
		env = append(env, b...)
		return env, [][]byte{a, b}
	}
	t.Fatal("no pair of active frames to wrap")
	return nil, nil
}

func TestAMultiframeEnvelopeDecodesInsteadOfBecomingComfortNoise(t *testing.T) {
	envelope, parts := envelopeFromRealFrames(t)
	if !ParseToc(envelope[0]).Sid {
		t.Fatal("the indicator must read as a SID under the TOC grammar")
	}
	d := NewDecoder()
	pcm := d.Decode(envelope)
	report := d.TakeFrameReport()
	if report.Decoded != 6 {
		t.Fatalf("two 60 ms blocks are six internal frames, got %d", report.Decoded)
	}
	if report.InactiveOrSid != 0 {
		t.Fatal("the envelope is not a SID")
	}
	if len(pcm) != 2*opusFrameSamps || d.LastPacketSamps() != 2*opusFrameSamps {
		t.Fatalf("pcm %d cushion %d", len(pcm), d.LastPacketSamps())
	}
	if allZero(pcm) {
		t.Fatal("a decoded envelope must not be silence")
	}
	ref := NewDecoder()
	want := append(ref.Decode(parts[0]), ref.Decode(parts[1])...)
	if !slices.Equal(pcm, want) {
		t.Fatal("the envelope must decode exactly like its sub-frames in order")
	}
}

func TestAMalformedMultiframeEnvelopeIsConcealedAndReported(t *testing.T) {
	d := NewDecoder()
	envelope := append([]byte{0x92, 0x02, 10}, seqBytes(0, 10)...)
	pcm := d.Decode(envelope)
	report := d.TakeFrameReport()
	if report.Concealed != 1 || report.InactiveOrSid != 0 || !allZero(pcm) {
		t.Fatalf("report %+v", report)
	}
}

func TestDtxOffFramesDecodeToAudio(t *testing.T) {
	frames := fixtureFrames(t, "mlow_dtx_off_frames.json")
	refp := pcmRef(t, "ref_dtx_off_expected.raw")
	d := NewDecoder()
	var out []float32
	var spans [][2]int
	for _, f := range frames {
		start := len(out)
		out = append(out, d.Decode(f)...)
		if f[0]&0xC2 == 0 {
			spans = append(spans, [2]int{start, len(out)})
		}
	}
	if len(spans) == 0 {
		t.Fatal("fixture lost its DTX-off frames")
	}
	if len(out) != len(refp) {
		t.Fatalf("length %d vs %d", len(out), len(refp))
	}
	var eRef, eOurs float64
	n := 0
	for _, s := range spans {
		for i := s[0]; i < s[1]; i++ {
			eRef += float64(refp[i]) * float64(refp[i])
			eOurs += float64(out[i]) * float64(out[i])
		}
		n += s[1] - s[0]
	}
	rmsRef := math.Sqrt(eRef / float64(n))
	rmsOurs := math.Sqrt(eOurs / float64(n))
	if rmsRef <= 0.01 {
		t.Fatal("the reference itself has no audio here")
	}
	if rmsOurs <= rmsRef*0.5 {
		t.Fatalf("DTX-off frames decoded to %.5f rms against %.5f", rmsOurs, rmsRef)
	}
}

func TestWasmDerivedDtxFramesDecodeToAudio(t *testing.T) {
	frames := fixtureFrames(t, "wasm_derived_frames.json")
	refp := pcmRef(t, "wasm_derived_ref.raw")
	d := NewDecoder()
	nDtx, nAudible := 0, 0
	for k, f := range frames {
		out := d.Decode(f)
		if f[0]&0xC2 != 0 {
			continue
		}
		nDtx++
		if len(out) == 0 {
			t.Fatalf("frame %d decoded empty", k)
		}
		eOut, eRef := rms(out), rms(refp[k*960:(k+1)*960])
		if eRef < 0.005 {
			if eOut >= 0.02 {
				t.Fatalf("frame %d: silent ref decoded loud at %.4f", k, eOut)
			}
			continue
		}
		nAudible++
		if eOut <= eRef*0.5 {
			t.Fatalf("frame %d: %.5f rms against ref %.5f", k, eOut, eRef)
		}
	}
	if nDtx == 0 || nAudible == 0 {
		t.Fatalf("dtx=%d audible=%d", nDtx, nAudible)
	}
}

func TestEndpointCheckAcceptsAWellFormedPacket(t *testing.T) {
	d := NewDecoder()
	for _, f := range fixtureFrames(t, "mlow_120ms_frames.json") {
		if allZero(d.Decode(f)) {
			t.Fatal("a valid packet must not be rejected as malformed")
		}
	}
}

func TestEndpointWindowMatchesTheShippedDecoder(t *testing.T) {
	if !endpointIsValid(40, 40) || !endpointIsValid(40, 42) || !endpointIsValid(40, 44) {
		t.Fatal("valid endpoints rejected")
	}
	if endpointIsValid(40, 45) || endpointIsValid(40, 39) {
		t.Fatal("invalid endpoints accepted")
	}
}

func TestEndpointCheckRejectsAnOverrunningBody(t *testing.T) {
	d := NewDecoder()
	out := d.Decode([]byte{0x58, 0x03, 0x1a, 0xfb, 0x0a})
	if len(out) != 6*smplIntfLen || !allZero(out) {
		t.Fatal("an over-running body must be concealed as a full 120 ms slot")
	}
}

func TestAConcealedFrameDoesNotContaminateTheNext(t *testing.T) {
	real := fixtureFrames(t, "inbound_capture_frames.json")[0]
	want := NewDecoder().Decode(real)
	d := NewDecoder()
	if bad := d.Decode([]byte{0x58, 0x03, 0x1a, 0xfb, 0x0a}); !allZero(bad) {
		t.Fatal("the bad frame is concealed")
	}
	got := d.Decode(real)
	if !slices.Equal(got, want) {
		t.Fatal("state from the malformed body leaked into the next frame")
	}
}

func TestMultiFrameFixtureHalvesStayInStep(t *testing.T) {
	frames := fixtureFrames(t, "mlow_120ms_frames.json")
	if len(frames) != 8 {
		t.Fatalf("fixture holds %d packets, want 8", len(frames))
	}
	for i, f := range frames {
		if f[0] != 0x58 {
			t.Fatalf("frame %d is TOC %#02x", i, f[0])
		}
	}
	if n := len(fixtureBytes(t, "ref_120ms_expected.raw")); n != len(frames)*6*smplIntfLen*2 {
		t.Fatalf("reference PCM is %d bytes", n)
	}
}

func TestMultiFrameDecodeMatchesTheReference(t *testing.T) {
	frames := fixtureFrames(t, "mlow_120ms_frames.json")
	refp := pcmRef(t, "ref_120ms_expected.raw")
	out := decodeAll(t, NewDecoder(), frames)
	if len(out) != len(refp) {
		t.Fatalf("length %d vs %d", len(out), len(refp))
	}
	if c, _ := corrLevel(refp, out); c <= 0.999 {
		t.Fatalf("lag-0 corr %.6f vs reference", c)
	}
}

func TestWasmDerived120msDecodeMatchesWasmReference(t *testing.T) {
	frames := fixtureFrames(t, "wasm_derived_120ms_frames.json")
	refp := pcmRef(t, "wasm_derived_120ms_ref.raw")
	for _, f := range frames {
		if f[0] != 0x58 {
			t.Fatal("the fixture must stay 120 ms packets")
		}
	}
	out := decodeAll(t, NewDecoder(), frames)
	if len(out) != len(refp) {
		t.Fatalf("length %d vs %d", len(out), len(refp))
	}
	if c, _ := corrLevel(refp, out); c <= 0.95 {
		t.Fatalf("lag-0 corr %.6f vs shipped reference", c)
	}
}

func TestWasmDerivedLowRateDecodeMatchesWasmReference(t *testing.T) {
	frames := fixtureFrames(t, "wasm_derived_low_rate_frames.json")
	refp := pcmRef(t, "wasm_derived_low_rate_ref.raw")
	d := NewDecoder()
	var out []float32
	for _, f := range frames {
		if f[0]&0x04 == 0 {
			t.Fatal("the fixture must stay low-rate packets")
		}
		out = append(out, d.Decode(f)...)
		r := d.TakeFrameReport()
		if r.OffPoint != 0 || r.Concealed != 0 {
			t.Fatalf("a low-rate packet was not decoded: %+v", r)
		}
	}
	if len(out) != len(refp) {
		t.Fatalf("length %d vs %d", len(out), len(refp))
	}
	c, level := corrLevel(refp, out)
	if c <= 0.999 {
		t.Fatalf("lag-0 corr %.6f vs shipped reference", c)
	}
	if level < 0.97 || level >= 1.03 {
		t.Fatalf("level %.4f vs shipped reference", level)
	}
}

func TestWasmDerivedRateSwitchDecodeMatchesWasmReference(t *testing.T) {
	frames := fixtureFrames(t, "wasm_derived_rate_switch_frames.json")
	refp := pcmRef(t, "wasm_derived_rate_switch_ref.raw")
	d := NewDecoder()
	var out []float32
	for k, f := range frames {
		lowRate := f[0]&0x04 != 0
		if lowRate != (k >= 30 && k < 80) {
			t.Fatalf("packet %d: the switches moved", k)
		}
		out = append(out, d.Decode(f)...)
		r := d.TakeFrameReport()
		if r.OffPoint+r.Concealed != 0 {
			t.Fatalf("packet %d was not decoded", k)
		}
	}
	if len(out) != len(refp) {
		t.Fatalf("length %d vs %d", len(out), len(refp))
	}
	for _, w := range []struct {
		name     string
		from, to int
	}{{"high to low", 27, 34}, {"low to high", 77, 84}, {"whole stream", 0, 110}} {
		c, level := corrLevel(refp[w.from*960:w.to*960], out[w.from*960:w.to*960])
		t.Logf("%s: corr %.6f level %.4f", w.name, c, level)
		if c <= 0.999 {
			t.Fatalf("%s: lag-0 corr %.6f", w.name, c)
		}
		if level < 0.97 || level >= 1.03 {
			t.Fatalf("%s: level %.4f", w.name, level)
		}
	}
}

func TestMultiFramePacketDoesNotPoisonLaterFrames(t *testing.T) {
	real := fixtureFrames(t, "inbound_capture_frames.json")[0]
	d := NewDecoder()
	d.Decode([]byte{0x58, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x11, 0x22})
	after := d.Decode(real)
	if len(after) != 960 || allZero(after) {
		t.Fatal("a real 60 ms frame after a 120 ms packet must still decode")
	}
}

func TestE2EDecodeMatchesUsesmpl(t *testing.T) {
	frames := fixtureFrames(t, "inbound_capture_frames.json")
	refp := pcmRef(t, "ref_usesmpl_expected.raw")
	out := decodeAll(t, NewDecoder(), frames)
	if len(out) != len(refp) {
		t.Fatalf("length %d vs %d", len(out), len(refp))
	}
	if c, _ := corrLevel(refp, out); c <= 0.95 {
		t.Fatalf("lag-0 corr %.4f vs reference", c)
	}
}

const (
	fuzzCorpusLen = 149104
	fuzzShards    = 4
)

func fuzzDecodeShard(t *testing.T, shard int) {
	const maxSamps = 32 * 120
	lo := fuzzCorpusLen * shard / fuzzShards
	hi := fuzzCorpusLen * (shard + 1) / fuzzShards
	index, decoded := 0, 0
	d := NewDecoder()
	check := func(input []byte) {
		mine := index >= lo && index < hi
		index++
		if !mine {
			return
		}
		decoded++
		if out := d.Decode(input); len(out) > maxSamps {
			t.Fatalf("decode emitted %d > %d samples for input len %d", len(out), maxSamps, len(input))
		}
	}
	seed := uint32(0x12345678)
	next := func() uint32 {
		seed = seed*1664525 + 1013904223
		return seed
	}
	for range 8000 {
		n := int(next() % 400)
		buf := make([]byte, 0, n)
		for range n {
			buf = append(buf, byte(next()>>24))
		}
		check(buf)
	}
	for _, frame := range fixtureFrames(t, "inbound_capture_frames.json") {
		for i := range frame {
			for bit := range 8 {
				m := slices.Clone(frame)
				m[i] ^= 1 << bit
				check(m)
			}
			check(frame[:i])
		}
		check(frame)
	}
	if index != fuzzCorpusLen {
		t.Fatalf("corpus is %d inputs, not %d", index, fuzzCorpusLen)
	}
	if decoded != hi-lo {
		t.Fatalf("shard %d covered %d of %d", shard, decoded, hi-lo)
	}
}

func TestFuzzDecodeNoPanicBoundedOutput(t *testing.T) {
	if testing.Short() {
		t.Skip("long fuzz corpus")
	}
	for shard := range fuzzShards {
		t.Run("shard", func(t *testing.T) {
			t.Parallel()
			fuzzDecodeShard(t, shard)
		})
	}
}

func TestUnsupportedFramesDropCleanWithoutDesync(t *testing.T) {
	real := fixtureFrames(t, "inbound_capture_frames.json")[0]
	d := NewDecoder()
	normal := d.Decode(real)
	if len(normal) != 960 || allZero(normal) {
		t.Fatal("a real low_rate=0 frame must decode to audio")
	}
	out32k := d.Decode([]byte{0x70, 0xAA, 0xBB, 0xCC})
	if len(out32k) != 960 || !allZero(out32k) {
		t.Fatal("32kHz frame must drop to 60 ms of silence")
	}
	out10 := d.Decode([]byte{0x40, 0xAA, 0xBB, 0xCC})
	if len(out10) != 160 || !allZero(out10) {
		t.Fatal("a 10ms active frame must drop to its declared 10 ms")
	}
	if d.hadError {
		t.Fatal("dropped frames must not touch the range decoder")
	}
	if allZero(d.Decode(real)) {
		t.Fatal("a real frame after the drops must still decode")
	}
}

func TestSidFrameIsSilencedNotDropped(t *testing.T) {
	real := fixtureFrames(t, "inbound_capture_frames.json")[0]
	d := NewDecoder()
	if allZero(d.Decode(real)) {
		t.Fatal("a real frame must decode to audio")
	}
	inactive := d.Decode([]byte{0x80, 0xAA, 0xBB, 0xCC})
	if len(inactive) != 160 || !allZero(inactive) {
		t.Fatal("a SID occupies the duration it declares, as silence")
	}
	if d.droppedUnsupported != 0 {
		t.Fatal("a SID frame is not an operating-point drop")
	}
	if d.hadError {
		t.Fatal("the SID path must not open the range decoder")
	}
	d.Decode([]byte{0x60, 0xAA, 0xBB, 0xCC})
	if d.droppedUnsupported != 1 {
		t.Fatal("an active off-point frame must count as a drop")
	}
	if allZero(d.Decode(real)) {
		t.Fatal("a real frame must still decode after an inactive frame and a drop")
	}
}

func TestRedEnvelopeDecodesToBareMain(t *testing.T) {
	bare := fixtureFrames(t, "inbound_capture_frames.json")[0]
	bareOut := NewDecoder().Decode(bare)
	env := []byte{0x80, 2, 0x00, 0xAA, 0xBB}
	env = append(env, bare...)
	d := NewDecoder()
	d.SetRedundancy(1)
	redOut := d.Decode(env)
	if !slices.Equal(redOut, bareOut) {
		t.Fatal("RED-wrapped main differs from bare decode")
	}
	if d.hadError {
		t.Fatal("RED decode raised the range decoder error flag")
	}
}

type captureHandler struct {
	mu      *sync.Mutex
	level   slog.Level
	records *[]slog.Record
}

func (h captureHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.level }

func (h captureHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	*h.records = append(*h.records, r)
	return nil
}

func (h captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h captureHandler) WithGroup(string) slog.Handler { return h }

func TestSuccessLogsRequireTraceWithoutChangingDecodeOutput(t *testing.T) {
	_, parts := envelopeFromRealFrames(t)
	packets := [][]byte{parts[0], {0x90}, parts[1]}
	var outputs [][][]float32
	for _, level := range []slog.Level{slog.LevelDebug, LevelTrace} {
		var records []slog.Record
		h := captureHandler{mu: &sync.Mutex{}, level: level, records: &records}
		d := NewDecoder()
		d.SetLogger(slog.New(h))
		var decoded [][]float32
		var reports []FrameReport
		for _, p := range packets {
			decoded = append(decoded, d.Decode(p))
			reports = append(reports, d.TakeFrameReport())
		}
		if reports[0].Decoded != 3 || reports[1].InactiveOrSid != 1 || reports[2].Decoded != 3 {
			t.Fatalf("reports %+v", reports)
		}
		if level == slog.LevelDebug {
			if len(records) != 0 {
				t.Fatalf("success logs at debug: %d", len(records))
			}
		} else {
			if len(records) != 3 {
				t.Fatalf("trace logs %d", len(records))
			}
			for _, r := range records {
				if r.Level != LevelTrace {
					t.Fatalf("level %v", r.Level)
				}
			}
			if !strings.HasPrefix(records[0].Message, "mlow: active frame decoded") || !strings.HasPrefix(records[1].Message, "mlow: SID TOC") || !strings.HasPrefix(records[2].Message, "mlow: active frame decoded") {
				t.Fatal("unexpected trace messages")
			}
		}
		outputs = append(outputs, decoded)
	}
	for i := range outputs[0] {
		if !slices.Equal(outputs[0][i], outputs[1][i]) {
			t.Fatal("logging changed decode output")
		}
	}

	var records []slog.Record
	d := NewDecoder()
	d.SetLogger(slog.New(captureHandler{mu: &sync.Mutex{}, level: slog.LevelDebug, records: &records}))
	for _, p := range [][]byte{{0xc0}, {0x70}} {
		d.Decode(p)
		if d.TakeFrameReport().OffPoint != 1 {
			t.Fatal("expected an off-point report")
		}
	}
	if len(records) != 2 {
		t.Fatalf("logs %d", len(records))
	}
	if records[0].Level != slog.LevelDebug || !strings.HasPrefix(records[0].Message, "mlow: standard-opus TOC") {
		t.Fatal("expected the standard-opus debug log")
	}
	if records[1].Level != slog.LevelWarn || !strings.HasPrefix(records[1].Message, "mlow: dropping out-of-operating-point") {
		t.Fatal("expected the operating-point warning")
	}
}
