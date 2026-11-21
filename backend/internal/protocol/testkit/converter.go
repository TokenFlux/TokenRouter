package testkit

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// converter.go defines the engine-neutral Converter and StreamConverter harness
// contracts plus the LegacyBaseline snapshot schema shared by legacy
// protocol/bridge baseline tests, gateway route suites, and the new IR
// conversion engine until stage 8 retires bridge. Keeping per-exchange state,
// prefix truncation execution, and baseline validation behind one narrow
// testkit contract lets identical matrix laws execute against both engines.

const (
	// BaselineStatusPass, BaselineStatusFail, and BaselineStatusSkip classify each
	// evaluated cell inside legacy_baseline.json and govern whether
	// ValidateLegacyBaseline requires failure rules and a single-line reason.
	BaselineStatusPass = "pass" // law passed with zero violations
	BaselineStatusFail = "fail" // known legacy defect with a single-line reason
	BaselineStatusSkip = "skip" // scenario lacks wire fixtures for this direction

	// LegacyBaselineFile names the golden baseline file beneath testkit/testdata/
	// that tracks legacy conversion pass/fail outcomes through stage 7.
	LegacyBaselineFile = "legacy_baseline.json"
)

// SSEFrame aliases sse.Frame so legacy protocol/bridge test adapters can
// implement StreamConverter through testkit without importing protocol/sse directly.
type SSEFrame = sse.Frame

// ConversionLoss aliases ir.Loss so legacy protocol/bridge test adapters can
// implement Converter through testkit without importing protocol/ir directly.
type ConversionLoss = ir.Loss

// ConvertRoute describes one client-to-upstream conversion attempt in matrix tests.
type ConvertRoute struct {
	Client        protocol.ProtocolID // client-facing wire protocol
	Upstream      protocol.ProtocolID // upstream-facing wire protocol
	ClientModel   string              // model identifier echoed back to the client
	UpstreamModel string              // model identifier sent to the upstream
	Dialect       string              // optional dialect name such as "deepseek" or "gemini"
	DialectRules  []string            // optional strict request validator dialect rules
	IncludeUsage  *bool               // optional Chat stream_options.include_usage override
}

// ConvertedRequest holds the encoded upstream request bytes, reported Loss
// entries, and any opaque per-exchange state needed when converting the reply.
type ConvertedRequest struct {
	Body   []byte    // upstream wire request JSON bytes
	Losses []ir.Loss // encoder losses reported during request conversion
	State  any       // adapter-private per-request state such as tool mappings
}

// ConvertedResponse holds converted buffered response bytes and reported Losses.
type ConvertedResponse struct {
	Body   []byte    // client wire response JSON bytes
	Losses []ir.Loss // encoder losses reported during response conversion
}

// StreamConverter incrementally converts upstream SSE frames into client SSE frames.
type StreamConverter interface {
	// Write converts one upstream SSE frame into zero or more client SSE frames
	// and reports any conversion losses emitted for that step. A non-nil error
	// aborts further frame writes on this stream session.
	Write(frame sse.Frame) ([]sse.Frame, []ir.Loss, error)
	// Close flushes remaining client SSE frames at normal upstream EOF when
	// cause is nil. When cause is non-nil, Close closes open blocks and emits a
	// protocol-appropriate terminal error event.
	Close(cause error) ([]sse.Frame, []ir.Loss, error)
}

// Converter abstracts a request/response/stream conversion engine so matrix law
// suites can drive both legacy bridge adapters and convert.Exchange identically.
type Converter interface {
	// ConvertRequest converts clientBody from the client wire protocol into the
	// upstream wire protocol for route.
	ConvertRequest(route ConvertRoute, clientBody []byte) (ConvertedRequest, error)
	// ConvertResponse converts a buffered upstream response body back into the
	// client wire protocol for route.
	ConvertResponse(route ConvertRoute, req ConvertedRequest, upstreamBody []byte) (ConvertedResponse, error)
	// NewStream opens a stateful streaming converter for one converted request.
	NewStream(route ConvertRoute, req ConvertedRequest) (StreamConverter, error)
}

// StreamRunResult records all client frames and losses produced across a stream run.
type StreamRunResult struct {
	Frames []sse.Frame // emitted client SSE frames in emission order
	Losses []ir.Loss   // cumulative conversion losses
}

// TruncationStep records the outcome of cutting an upstream stream after CutAt
// frames, invoking Close(truncErr), and validating abnormal termination grammar.
type TruncationStep struct {
	CutAt             int         // number of upstream frames fed before Close(truncErr)
	Frames            []sse.Frame // emitted client frames across Write and Close
	Err               error       // error returned by NewStream, Write, or Close
	Panicked          bool        // whether Write or Close panicked
	PanicDetail       string      // formatted panic value when Panicked is true
	GrammarViolations []Violation // stream grammar violations under AllowAbnormal mode
}

// LegacyBaselineSummary aggregates total, pass, fail, and skip cell counts across
// Entries inside a LegacyBaseline document.
type LegacyBaselineSummary struct {
	Total   int `json:"total"`   // total evaluated scenario-route-law cells
	Passed  int `json:"passed"`  // cells with status "pass"
	Failed  int `json:"failed"`  // cells with status "fail"
	Skipped int `json:"skipped"` // cells with status "skip"
}

// LegacyBaselineEntry records the outcome of one (Route, Scenario, Law) cell in
// legacy_baseline.json.
type LegacyBaselineEntry struct {
	Route      string              `json:"route"`                // stable route slug such as "messages_to_responses"
	Client     protocol.ProtocolID `json:"client"`               // client-facing wire protocol
	Upstream   protocol.ProtocolID `json:"upstream"`             // upstream-facing wire protocol
	Scenario   string              `json:"scenario"`             // section 5.5 scenario slug
	Law        string              `json:"law"`                  // "Q3", "S3", or "S7"
	Status     string              `json:"status"`               // "pass", "fail", or "skip"
	Rules      []string            `json:"rules,omitzero"`       // deduplicated violated rule IDs when status is "fail"
	FailedCuts []int               `json:"failed_cuts,omitzero"` // failing S7 truncation prefix lengths when status is "fail"
	// Reason states the verified single-line root cause when Status is "fail".
	// Passing and skipped entries must leave Reason empty.
	Reason string `json:"reason,omitzero"`
}

// LegacyBaseline represents the serialized testdata/legacy_baseline.json snapshot
// consumed by legacy bridge matrix tests and gateway route suites until stage 8.
type LegacyBaseline struct {
	Version int                   `json:"version"` // schema version (currently 1)
	Summary LegacyBaselineSummary `json:"summary"` // aggregate pass, fail, and skip counts
	Entries []LegacyBaselineEntry `json:"entries"` // ordered scenario-route-law records
}

// AssertLegacyBaseline validates got for structural invariants and required
// single-line failure reasons, then compares or writes <baselineDir>/legacy_baseline.json
// through GoldenInDir. When TOKENROUTER_UPDATE_GOLDEN=1 is set, the formatted
// snapshot is written to disk; otherwise any divergence from the recorded
// baseline fails t immediately.
func AssertLegacyBaseline(t testing.TB, baselineDir string, got LegacyBaseline) {
	t.Helper()
	if err := ValidateLegacyBaseline(got); err != nil {
		t.Fatalf("invalid legacy baseline: %v", err)
	}
	raw, err := MarshalDeterministicIndent(got)
	if err != nil {
		t.Fatalf("marshal legacy baseline: %v", err)
	}
	GoldenInDir(t, baselineDir, LegacyBaselineFile, raw)
}

// ReadEmbeddedLegacyBaseline loads and validates testdata/legacy_baseline.json
// from DefaultCorpus so downstream suites can inspect recorded legacy outcomes
// without relative filesystem paths. It returns an error when the embedded file
// is missing, malformed JSON, or violates ValidateLegacyBaseline invariants.
func ReadEmbeddedLegacyBaseline() (LegacyBaseline, error) {
	raw, err := ReadTestdataFile(LegacyBaselineFile)
	if err != nil {
		return LegacyBaseline{}, err
	}
	var out LegacyBaseline
	if err := json.Unmarshal(raw, &out); err != nil {
		return LegacyBaseline{}, fmt.Errorf("parse %s: %w", LegacyBaselineFile, err)
	}
	if err := ValidateLegacyBaseline(out); err != nil {
		return LegacyBaseline{}, err
	}
	return out, nil
}

// ValidateLegacyBaseline checks version, summary arithmetic, cell uniqueness,
// and mandatory single-line failure explanations across b. Every "fail" entry
// must supply a non-empty single-line Reason and at least one violated rule or
// conversion error code, while "pass" and "skip" entries must omit failure fields.
func ValidateLegacyBaseline(b LegacyBaseline) error {
	if b.Version != 1 {
		return fmt.Errorf("unsupported legacy baseline version %d, want 1", b.Version)
	}
	var passed, failed, skipped int
	seen := make(map[string]bool, len(b.Entries))
	for i, e := range b.Entries {
		if e.Route == "" || e.Client == "" || e.Upstream == "" || e.Scenario == "" || e.Law == "" {
			return fmt.Errorf("entries[%d] has empty key field: %+v", i, e)
		}
		key := e.Route + "|" + e.Scenario + "|" + e.Law
		if seen[key] {
			return fmt.Errorf("duplicate baseline cell %q at entries[%d]", key, i)
		}
		seen[key] = true

		switch e.Status {
		case BaselineStatusPass:
			passed++
			if e.Reason != "" || len(e.Rules) > 0 || len(e.FailedCuts) > 0 {
				return fmt.Errorf("pass cell %s must omit reason, rules, and failed_cuts", key)
			}
		case BaselineStatusSkip:
			skipped++
			if e.Reason != "" || len(e.Rules) > 0 || len(e.FailedCuts) > 0 {
				return fmt.Errorf("skip cell %s must omit reason, rules, and failed_cuts", key)
			}
		case BaselineStatusFail:
			failed++
			trimmed := strings.TrimSpace(e.Reason)
			if trimmed == "" {
				return fmt.Errorf("fail cell %s (rules=%v) is missing a required reason", key, e.Rules)
			}
			if strings.ContainsAny(e.Reason, "\r\n") {
				return fmt.Errorf("fail cell %s reason must be a single line", key)
			}
			if len(e.Rules) == 0 {
				return fmt.Errorf("fail cell %s must record at least one violated rule or error code", key)
			}
		default:
			return fmt.Errorf("entries[%d] (%s) has unrecognized status %q", i, key, e.Status)
		}
	}
	if b.Summary.Total != len(b.Entries) || b.Summary.Passed != passed || b.Summary.Failed != failed || b.Summary.Skipped != skipped {
		return fmt.Errorf(
			"summary %+v disagrees with entries (total=%d passed=%d failed=%d skipped=%d)",
			b.Summary, len(b.Entries), passed, failed, skipped,
		)
	}
	return nil
}

// RunStream feeds all upstreamFrames into sc followed by Close(cause) and
// returns the combined client frames and losses. If Write or Close fails,
// RunStream returns the partial frames emitted so far alongside the error.
func RunStream(sc StreamConverter, upstreamFrames []sse.Frame, cause error) (StreamRunResult, error) {
	var out StreamRunResult
	for i, f := range upstreamFrames {
		emitted, losses, err := sc.Write(f)
		out.Frames = append(out.Frames, emitted...)
		out.Losses = append(out.Losses, losses...)
		if err != nil {
			return out, fmt.Errorf("write upstream frame %d: %w", i, err)
		}
	}
	tail, losses, err := sc.Close(cause)
	out.Frames = append(out.Frames, tail...)
	out.Losses = append(out.Losses, losses...)
	if err != nil {
		return out, fmt.Errorf("close stream: %w", err)
	}
	return out, nil
}

// RunTruncatedStreams executes law S7 across every prefix length from zero up
// to len(upstreamFrames)-1 and validates abnormal-termination stream grammar.
// Adapter panics are recovered into TruncationStep.Panicked so legacy baseline
// suites can catalog crashes without aborting the test binary, and a nil
// truncErr defaults to a synthetic truncation error.
func RunTruncatedStreams(conv Converter, route ConvertRoute, req ConvertedRequest, upstreamFrames []sse.Frame, truncErr error) []TruncationStep {
	if truncErr == nil {
		truncErr = fmt.Errorf("simulated upstream stream truncation")
	}
	steps := make([]TruncationStep, 0, max(len(upstreamFrames), 1))
	limit := len(upstreamFrames)
	if limit == 0 {
		limit = 1
	}
	for cut := range limit {
		var prefix []sse.Frame
		if cut <= len(upstreamFrames) {
			prefix = upstreamFrames[:cut]
		}
		step := executeSingleTruncation(conv, route, req, prefix, cut, truncErr)
		steps = append(steps, step)
	}
	return steps
}

// executeSingleTruncation runs one prefix cut with panic recovery and validates
// emitted frames against the client protocol's abnormal-termination grammar.
// Any panic raised inside NewStream, Write, or Close is captured on step
// instead of aborting the caller's test run.
func executeSingleTruncation(conv Converter, route ConvertRoute, req ConvertedRequest, prefix []sse.Frame, cut int, truncErr error) (step TruncationStep) {
	step.CutAt = cut
	defer func() {
		// Recover adapter panics into TruncationStep.Panicked so legacy baseline
		// recording can catalog S7 failures instead of crashing go test.
		if r := recover(); r != nil {
			step.Panicked = true
			step.PanicDetail = fmt.Sprint(r)
		}
	}()

	sc, err := conv.NewStream(route, req)
	if err != nil {
		step.Err = err
		return step
	}
	res, runErr := RunStream(sc, prefix, truncErr)
	step.Frames = res.Frames
	step.Err = runErr
	step.GrammarViolations = ValidateStreamGrammar(route.Client, step.Frames, GrammarOptions{
		AllowAbnormal: true,
	})
	return step
}
