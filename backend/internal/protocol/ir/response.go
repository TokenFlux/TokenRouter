package ir

// response.go defines the buffered response intermediate representation and
// normalized completion finish reasons.
// Buffered upstream decoders and stream accumulators both produce Response
// values so non-streaming client encoders share one output representation
// regardless of whether the upstream answered in JSON or SSE.

const (
	// FinishReason values normalize protocol-specific stop indicators into a
	// closed set shared by Response and terminal stream Events.
	FinishStop          FinishReason = "stop"           // natural end of assistant turn
	FinishLength        FinishReason = "length"         // token or context window limit reached
	FinishToolCalls     FinishReason = "tool_calls"     // turn paused to execute tool calls
	FinishContentFilter FinishReason = "content_filter" // safety or refusal filter stopped output
	FinishStopSequence  FinishReason = "stop_sequence"  // custom stop sequence matched
	FinishPause         FinishReason = "pause"          // server-side pause_turn boundary
	FinishError         FinishReason = "error"          // abnormal error termination
	FinishOther         FinishReason = "other"          // unrecognized upstream finish reason
)

// FinishReason classifies why generation ended for a Response or stream.
type FinishReason string

// Response represents a complete normalized model reply assembled either from
// a non-streaming upstream payload or by folding a canonical Event stream.
type Response struct {
	ID          string `json:"id,omitzero"`           // upstream or synthesized response identifier
	Model       string `json:"model,omitzero"`        // upstream reported model identifier
	CreatedAt   int64  `json:"created_at,omitzero"`   // Unix creation timestamp in seconds
	Parts       []Part `json:"parts"`                 // ordered assistant output parts
	Finish      Finish `json:"finish"`                // normalized completion reason
	Usage       *Usage `json:"usage,omitzero"`        // observed token usage snapshot
	ServiceTier string `json:"service_tier,omitzero"` // upstream reported service tier
	Extra       Extra  `json:"extra,omitzero"`        // unmodeled response-level members
}

// Finish pairs a normalized FinishReason with any matched stop sequence text.
type Finish struct {
	Reason       FinishReason `json:"reason"`                 // normalized stop category
	StopSequence string       `json:"stop_sequence,omitzero"` // matched stop string when Reason is stop_sequence
}

// IsValid reports whether r belongs to the closed set of canonical FinishReason values.
func (r FinishReason) IsValid() bool {
	switch r {
	case FinishStop, FinishLength, FinishToolCalls, FinishContentFilter,
		FinishStopSequence, FinishPause, FinishError, FinishOther:
		return true
	default:
		return false
	}
}

// Events converts a buffered Response into a canonical
// sequential Event slice suitable for StreamEncoder synthesis.
func (resp *Response) Events() []Event {
	events := []Event{{
		Kind: EventResponseStart,
		Response: &ResponseMeta{
			ID:          resp.ID,
			Model:       resp.Model,
			CreatedAt:   resp.CreatedAt,
			ServiceTier: resp.ServiceTier,
		},
	}}
	for i, part := range resp.Parts {
		skel := partSkeletonForStream(part)
		events = append(events, Event{
			Kind:  EventPartStart,
			Index: i,
			Part:  &skel,
		})
		switch part.Kind {
		case PartText, PartRefusal:
			if part.Text != "" {
				events = append(events, Event{
					Kind:  EventPartDelta,
					Index: i,
					Delta: &Delta{Text: part.Text},
				})
			}
		case PartReasoning:
			if part.Reasoning != nil && !part.Reasoning.Redacted {
				for _, seg := range part.Reasoning.Segments {
					if seg != "" {
						events = append(events, Event{
							Kind:  EventPartDelta,
							Index: i,
							Delta: &Delta{Text: seg},
						})
					}
				}
			}
		case PartToolCall:
			if part.Call != nil && part.Call.Arguments != "" && part.Call.Tool.Kind != ToolClientSearch {
				events = append(events, Event{
					Kind:  EventPartDelta,
					Index: i,
					Delta: &Delta{Arguments: part.Call.Arguments},
				})
			}
		}
		endCopy := part.Clone()
		events = append(events, Event{
			Kind:  EventPartEnd,
			Index: i,
			Part:  &endCopy,
		})
	}
	if resp.Usage != nil {
		events = append(events, Event{
			Kind:  EventUsage,
			Usage: resp.Usage.Clone(),
		})
	}
	fin := resp.Finish
	if fin.Reason == "" {
		fin.Reason = FinishStop
	}
	events = append(events, Event{
		Kind:        EventResponseEnd,
		Finish:      &fin,
		ServiceTier: resp.ServiceTier,
	})
	return events
}

// partSkeletonForStream builds an EventPartStart skeleton from a completed Part.
func partSkeletonForStream(part Part) Part {
	skel := part.Clone()
	switch skel.Kind {
	case PartText, PartRefusal:
		skel.Text = ""
	case PartReasoning:
		if skel.Reasoning != nil {
			skel.Reasoning.Segments = nil
			if !skel.Reasoning.Redacted {
				skel.Reasoning.Token = nil
			}
		}
	case PartToolCall:
		if skel.Call != nil {
			skel.Call.Arguments = ""
			skel.Call.Token = nil
		}
	}
	return skel
}
