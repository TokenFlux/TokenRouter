package sse

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// sse.go parses bounded Server-Sent Events frames from incremental byte streams
// and formats outgoing frames. Upstream event streams can split UTF-8 sequences,
// JSON payloads, and CRLF delimiters across arbitrary network read boundaries,
// omit event headers or final blank lines, and interleave comments or multiline
// data fields. Assembling complete frames before protocol decoding keeps split
// lines and multiline payloads intact regardless of transport chunking.
//
// Each nonblank physical line in a pending frame, including comments and ignored
// fields, consumes per-frame byte budget before its contents are buffered, and
// blank frame delimiters reset that budget. Normal EOF dispatches any buffered
// nonempty data without requiring a trailing blank line, whereas a non-EOF read
// failure dispatches an unterminated final frame only when its joined data is
// valid JSON while retaining the read error in Err. Append normalizes embedded
// line breaks into canonical LF data lines and strips CR/LF from event headers.

const (
	// DefaultMaxFrameBytes bounds accumulated bytes in one SSE frame at 500 MiB
	// when callers construct a Reader without a positive limit, matching the
	// gateway's shared conversion frame budget.
	DefaultMaxFrameBytes = 500 * 1024 * 1024

	// readerBufferSize and minReaderBufferSize bound the internal bufio.Reader
	// chunk window independently of DefaultMaxFrameBytes so ordinary streams
	// allocate a compact fixed read buffer while small test limits avoid large
	// prefetches.
	readerBufferSize    = 32 * 1024
	minReaderBufferSize = 16
)

var (
	// ErrFrameTooLarge reports that one SSE frame exceeded the configured byte
	// budget, allowing stream adapters to reject truncated output even if an
	// earlier frame already carried a stop signal.
	ErrFrameTooLarge = errors.New("sse: frame exceeds size limit")

	// utf8BOM marks the optional leading byte-order mark stripped once at the
	// start of an SSE stream under the WHATWG event-stream specification.
	utf8BOM = []byte{0xEF, 0xBB, 0xBF}
)

// Frame represents one logical Server-Sent Events message and its stream
// delivery classification.
type Frame struct {
	Event string // SSE event field label, or empty for data-only frames
	Data  []byte // SSE data payload, joined with LF across multiline data fields

	// Semantic and Terminal carry conversion-layer stream observations for
	// gateway prelude buffering and OutputContext.NextEvent. Reader leaves both
	// false on decoded wire frames, and Append omits them from wire output.
	Semantic bool // whether the frame carries client-visible content or tool calls
	Terminal bool // whether the frame ends the client-facing protocol stream
}

// ReaderOptions configures optional SSE framing policies for NewReaderWithOptions.
type ReaderOptions struct {
	// MaxFrameBytes bounds accumulated bytes in one SSE frame. Nonpositive
	// values select DefaultMaxFrameBytes.
	MaxFrameBytes int

	// EmitEmptyErrorEvent dispatches a Frame whose trimmed Event is "error" even
	// when no data field was received, instead of suppressing empty-data frames.
	EmitEmptyErrorEvent bool

	// DropUnterminatedOnError discards an unterminated trailing frame when a
	// non-EOF read error interrupts the stream, even when its joined Data is valid JSON.
	DropUnterminatedOnError bool

	// RequireBlankLine suppresses an unterminated trailing frame at normal EOF
	// when no terminating blank line was received.
	RequireBlankLine bool
}

// Reader incrementally scans bounded SSE frames from an io.Reader on a single
// goroutine. Its zero value is exhausted and returns false from Scan and nil
// from Err.
type Reader struct {
	br      *bufio.Reader
	decoder Decoder

	// current, err, and finished expose the outcome of the latest Scan call.
	// Each true Scan populates current with an owned Data slice, while false
	// clears current and leaves err holding any non-EOF read or size failure.
	current  Frame // latest complete frame selected by Scan
	err      error // retained non-EOF read error or ErrFrameTooLarge
	finished bool  // whether scanning has reached EOF or a terminal failure
}

// Decoder accepts arbitrary chunks from a caller that already owns the read
// loop. Reader uses the same state machine for its pull interface. One decoder
// belongs to one stream and must be initialized with NewDecoder.
type Decoder struct {
	maxBytes                int  // maximum accumulated bytes per frame
	emitEmptyErrorEvent     bool // dispatch bare event: error frames with empty data
	dropUnterminatedOnError bool // skip unterminated frames on non-EOF read errors
	requireBlankLine        bool // ignore unterminated frames lacking a blank line at EOF

	// started, line, event, data, hasData, and frameBytes track the pending frame
	// across chunk boundaries. Blank delimiters reset event, data, hasData, and
	// frameBytes together, while overflow clears all buffered state immediately.
	started    bool   // whether the first line's optional UTF-8 BOM was checked
	line       []byte // partial physical line spanning internal buffer fills
	event      string // last declared event label in the pending frame
	data       []byte // joined data lines accumulated in the pending frame
	hasData    bool   // whether the pending frame saw at least one data field
	frameBytes int    // bytes charged to the pending frame so far

	// After overflow, an observer can resume at the next blank delimiter.
	// skipLine remembers if even an empty suffix belongs to the rejected line.
	skipFrame bool
	skipLine  bool
}

// Append formats f as a complete LF-delimited SSE frame appended to dst and
// returns the extended slice. Nonempty Event values emit an event header with
// any CR or LF bytes removed, and Data bytes split across CR, LF, or CRLF emit
// one data line per segment followed by a blank frame delimiter.
//
// Empty Data still emits an empty data field and blank delimiter, while f.Data
// is never mutated and Semantic and Terminal remain in-memory metadata excluded
// from wire bytes. When dst has sufficient spare capacity for single-line data,
// Append writes directly without intermediate allocations.
func Append(dst []byte, f Frame) []byte {
	hasEvent, cleanEvent := sanitizeEvent(f.Event)
	if len(f.Data) == 0 {
		needed := len("data: \n\n")
		if hasEvent {
			needed += len("event: ") + len(cleanEvent) + 1
		}
		dst = slices.Grow(dst, needed)
		if hasEvent {
			dst = append(dst, "event: "...)
			dst = append(dst, cleanEvent...)
			dst = append(dst, '\n')
		}
		return append(dst, "data: \n\n"...)
	}

	if bytes.IndexByte(f.Data, '\n') < 0 && bytes.IndexByte(f.Data, '\r') < 0 {
		needed := len("data: ") + len(f.Data) + len("\n\n")
		if hasEvent {
			needed += len("event: ") + len(cleanEvent) + 1
		}
		dst = slices.Grow(dst, needed)
		if hasEvent {
			dst = append(dst, "event: "...)
			dst = append(dst, cleanEvent...)
			dst = append(dst, '\n')
		}
		dst = append(dst, "data: "...)
		dst = append(dst, f.Data...)
		return append(dst, "\n\n"...)
	}

	return appendMultilineFrame(dst, hasEvent, cleanEvent, f.Data)
}

// sanitizeEvent removes CR and LF characters so an event label cannot inject
// synthetic SSE fields or premature frame delimiters. It reports false when the
// input is empty or contains only line-break characters.
func sanitizeEvent(event string) (bool, string) {
	if event == "" {
		return false, ""
	}
	if !strings.ContainsAny(event, "\r\n") {
		return true, event
	}
	buf := make([]byte, 0, len(event))
	for i := range len(event) {
		if event[i] != '\r' && event[i] != '\n' {
			buf = append(buf, event[i])
		}
	}
	if len(buf) == 0 {
		return false, ""
	}
	return true, string(buf)
}

// appendMultilineFrame encodes nonempty data containing CR or LF breaks as one
// canonical LF data field per line segment followed by a blank line. Treating
// CRLF as a single break and bare CR as its own break keeps downstream SSE
// parsers from truncating or misframing payloads.
func appendMultilineFrame(dst []byte, hasEvent bool, cleanEvent string, data []byte) []byte {
	if hasEvent {
		dst = append(dst, "event: "...)
		dst = append(dst, cleanEvent...)
		dst = append(dst, '\n')
	}
	rest := data
	for {
		idx := bytes.IndexAny(rest, "\r\n")
		if idx < 0 {
			dst = append(dst, "data: "...)
			dst = append(dst, rest...)
			return append(dst, "\n\n"...)
		}
		dst = append(dst, "data: "...)
		dst = append(dst, rest[:idx]...)
		dst = append(dst, '\n')
		if rest[idx] == '\r' && idx+1 < len(rest) && rest[idx+1] == '\n' {
			rest = rest[idx+2:]
		} else {
			rest = rest[idx+1:]
		}
	}
}

// NewDecoder creates a bounded decoder with the same framing policy as Reader.
func NewDecoder(opts ReaderOptions) *Decoder {
	limit := opts.MaxFrameBytes
	if limit <= 0 {
		limit = DefaultMaxFrameBytes
	}
	return &Decoder{
		maxBytes:                limit,
		emitEmptyErrorEvent:     opts.EmitEmptyErrorEvent,
		dropUnterminatedOnError: opts.DropUnterminatedOnError,
		requireBlankLine:        opts.RequireBlankLine,
	}
}

// NewReader constructs a Reader over r using DefaultMaxFrameBytes as the
// per-frame byte limit. A nil r yields an exhausted Reader whose Scan returns
// false and Err returns nil; callers retain responsibility for closing r.
func NewReader(r io.Reader) *Reader {
	return NewReaderLimit(r, DefaultMaxFrameBytes)
}

// NewReaderLimit constructs a Reader over r that rejects any single frame
// exceeding maxFrameBytes with ErrFrameTooLarge. Nonpositive maxFrameBytes
// values select DefaultMaxFrameBytes, and a nil r yields an exhausted Reader;
// callers serialize access and close r when done.
func NewReaderLimit(r io.Reader, maxFrameBytes int) *Reader {
	return NewReaderWithOptions(r, ReaderOptions{MaxFrameBytes: maxFrameBytes})
}

// NewReaderWithOptions constructs a Reader over r configured by opts.
// Nonpositive MaxFrameBytes values select DefaultMaxFrameBytes, and a nil r
// yields an exhausted Reader; callers serialize access and close r when done.
func NewReaderWithOptions(r io.Reader, opts ReaderOptions) *Reader {
	decoder := NewDecoder(opts)
	if r == nil {
		return &Reader{decoder: *decoder, finished: true}
	}
	// Keep prefetch small when callers choose a small frame limit.
	bufSize := readerBufferSize
	if decoder.maxBytes < readerBufferSize-2 {
		bufSize = max(decoder.maxBytes+2, minReaderBufferSize)
	}
	return &Reader{br: bufio.NewReaderSize(r, bufSize), decoder: *decoder}
}

// Scan advances to the next nonempty SSE frame and reports whether Frame holds
// a delivered message. Blank lines dispatch accumulated data lines joined with
// LF and reset both the event label and per-frame byte counter; frames with
// only comments, ignored fields, or empty data produce no Frame and still reset
// any pending event label at the blank boundary.
//
// Both LF and CRLF line endings are accepted within the same stream, and a
// single UTF-8 BOM at the start of the first line is removed. Every nonblank
// line, including comments and unrecognized fields, counts toward maxFrameBytes
// before buffering; exceeding the limit clears buffered state, sets
// ErrFrameTooLarge, and stops further reads.
//
// At normal EOF, Scan dispatches a trailing nonempty frame even without a final
// blank line. When a non-EOF read error interrupts an unterminated final frame,
// Scan dispatches that frame only if its joined Data is valid JSON while still
// recording the read error for Err, matching gateway usage recovery on dropped
// connections.
func (r *Reader) Scan() bool {
	r.current = Frame{}
	for !r.finished && r.br != nil {
		fragment, readErr := r.br.ReadSlice('\n')
		if readErr != nil && !errors.Is(readErr, bufio.ErrBufferFull) {
			r.br = nil
			r.finished = true
			frame, ok, err := r.decoder.finish(fragment, readErr)
			r.current, r.err = frame, err
			return ok
		}
		frame, ok, err := r.decoder.fragment(fragment)
		if err != nil {
			r.br = nil
			r.err, r.finished = err, true
			return false
		}
		if ok {
			r.current = frame
			return true
		}
	}
	return false
}

// Frame returns the complete frame selected by the most recent true Scan call.
// Its Data slice is an independent copy safe to retain or mutate across later
// Scan calls; before the first Scan or after Scan returns false, Frame returns
// a zero Frame.
func (r *Reader) Frame() Frame {
	return r.current
}

// Err returns the first non-EOF read error or ErrFrameTooLarge encountered by
// Scan, or nil after normal EOF. Because a complete JSON frame lacking a final
// blank delimiter can still be delivered when a read error follows it, callers
// must inspect Err after the Scan loop ends even when frames were processed.
func (r *Reader) Err() error {
	return r.err
}

// Feed consumes a chunk and delivers each complete frame synchronously. On
// overflow it discards the whole affected frame, resumes at the next blank
// line and returns ErrFrameTooLarge after processing the remaining bytes.
// Call Finish once after the last chunk, including a chunk returned with EOF.
func (r *Decoder) Feed(data []byte, emit func(Frame)) error {
	var firstErr error
	for len(data) > 0 {
		n := bytes.IndexByte(data, '\n') + 1
		if n == 0 {
			n = len(data)
		}
		frame, ok, err := r.fragment(data[:n])
		data = data[n:]
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if ok {
			emit(frame)
		}
	}
	return firstErr
}

// fragment consumes at most one physical line, possibly split between reads.
// Both reader modes charge ignored fields and normalized newlines against
// the same budget. Only a CR and the first UTF-8 BOM may exceed that budget.
func (r *Decoder) fragment(raw []byte) (Frame, bool, error) {
	terminated := len(raw) > 0 && raw[len(raw)-1] == '\n'
	if terminated {
		raw = raw[:len(raw)-1]
	}
	if r.skipFrame {
		// Only LF or a single CR followed by LF can resynchronize the stream.
		// Retain at most the possible CR while discarding a rejected frame.
		if len(raw) > 0 {
			if len(r.line) == 0 && len(raw) == 1 && raw[0] == '\r' {
				r.line = append(r.line, '\r')
			} else {
				r.skipLine = true
			}
		}
		if terminated {
			r.skipFrame, r.skipLine, r.line = r.skipLine, false, nil
		}
		return Frame{}, false, nil
	}
	if !r.fits(raw) {
		return r.overflow(terminated)
	}
	if !terminated {
		r.line = append(r.line, raw...)
		return Frame{}, false, nil
	}
	if len(r.line) > 0 {
		raw = append(r.line, raw...)
		r.line = raw[:0]
	}
	line := r.normalizeLine(raw)
	if len(line) == 0 {
		r.frameBytes = 0
		frame, ok := r.dispatch()
		return frame, ok, nil
	}
	if len(line) >= r.maxBytes-r.frameBytes {
		return r.overflow(true)
	}
	r.frameBytes += len(line) + 1
	r.consumeField(line)
	return Frame{}, false, nil
}

func (r *Decoder) fits(fragment []byte) bool {
	slack := 1
	if !r.started {
		slack += len(utf8BOM)
	}
	return len(r.line)+len(fragment)-slack <= r.maxBytes-r.frameBytes
}

func (r *Decoder) overflow(terminated bool) (Frame, bool, error) {
	r.line, r.data, r.event = nil, nil, ""
	r.frameBytes, r.hasData = 0, false
	r.started, r.skipFrame, r.skipLine = true, true, !terminated
	return Frame{}, false, ErrFrameTooLarge
}

// Finish flushes the last frame under the configured EOF and read-error policy
// and releases the pending buffers. A valid JSON tail can accompany a read error.
func (r *Decoder) Finish(readErr error) (Frame, bool, error) {
	return r.finish(nil, readErr)
}

func (r *Decoder) finish(raw []byte, readErr error) (Frame, bool, error) {
	defer func() {
		r.line, r.data, r.event = nil, nil, ""
	}()
	if errors.Is(readErr, io.EOF) {
		readErr = nil
	}
	if r.skipFrame {
		return Frame{}, false, readErr
	}
	if !r.fits(raw) {
		return Frame{}, false, ErrFrameTooLarge
	}
	if len(r.line) > 0 {
		raw = append(r.line, raw...)
	}
	if len(raw) > 0 {
		line := r.normalizeLine(raw)
		if len(line) > r.maxBytes-r.frameBytes {
			return Frame{}, false, ErrFrameTooLarge
		}
		if len(line) > 0 {
			r.consumeField(line)
		}
	}
	frame, ok := r.dispatch()
	if !ok || (readErr == nil && r.requireBlankLine) || (readErr != nil && (r.dropUnterminatedOnError || !json.Valid(frame.Data))) {
		return Frame{}, false, readErr
	}
	return frame, true, readErr
}

// normalizeLine strips one optional trailing CR from lineWithoutLF and removes
// a single leading UTF-8 BOM on the stream's first physical line. Later lines
// leave any leading BOM bytes untouched in the field content.
func (r *Decoder) normalizeLine(lineWithoutLF []byte) []byte {
	line := lineWithoutLF
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	if !r.started {
		r.started = true
		line = bytes.TrimPrefix(line, utf8BOM)
	}
	return line
}

// consumeField updates pending event or data state from one normalized nonblank
// line. Leading-colon comments, colon-free lines, and unrecognized SSE fields
// are ignored after their bytes have been counted toward the frame limit.
func (r *Decoder) consumeField(line []byte) {
	if line[0] == ':' {
		return
	}
	field, content, hasColon := bytes.Cut(line, []byte(":"))
	if !hasColon {
		return
	}
	content = bytes.TrimPrefix(content, []byte(" "))
	switch string(field) {
	case "data":
		if r.hasData {
			r.data = append(r.data, '\n')
		}
		r.data = append(r.data, content...)
		r.hasData = true
	case "event":
		r.event = string(content)
	}
}

// dispatch emits a Frame with a cloned Data slice when accumulated data is
// nonempty, and returns false otherwise. Every call resets event, data, and
// hasData so an empty or comment-only frame never leaks its event label into
// the next frame.
func (r *Decoder) dispatch() (Frame, bool) {
	var frame Frame
	ok := len(r.data) > 0 || (r.emitEmptyErrorEvent && strings.TrimSpace(r.event) == "error")
	if ok {
		frame = Frame{
			Event: r.event,
			Data:  bytes.Clone(r.data),
		}
	}
	r.event = ""
	if r.data != nil {
		r.data = r.data[:0]
	}
	r.hasData = false
	return frame, ok
}
