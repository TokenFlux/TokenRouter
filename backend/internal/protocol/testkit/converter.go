package testkit

import (
	"fmt"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// converter.go defines the engine-neutral Converter and StreamConverter harness
// contracts shared by legacy protocol/bridge baseline tests and the new IR
// conversion engine until stage 8 retires bridge. Keeping request state and
// truncation runner logic behind one narrow test interface lets identical matrix
// laws execute against both implementations without coupling testkit to either.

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
