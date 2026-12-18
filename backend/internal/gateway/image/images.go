package image

import (
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// images.go retains generation evidence across partial delivery failures.

// ImageOutcome selects retained image count from observed output, requested
// count, transport format and failure state. API-key failures retain positive
// completed-image observations in either client mode; OAuth failures retain
// them for streaming clients and validated but incomplete buffered sets.
//
// Successful OAuth, nonstream or non-SSE handling can use requested count
// when observation is nonpositive. Successful API-key SSE keeps its
// observed count, including zero, and still returns true. Callers therefore
// distinguish retention from a positive count before deciding whether image
// completion observations are available.
func ImageOutcome(stream, oauth, eventStream bool, requested, observed int, failure error) (int, bool) {
	// Native streams can feed buffered clients, and URL conversion can fail
	// after generation. Retain their observed completions while keeping OAuth's
	// existing buffered failure policy and never substituting requested counts.
	if failure != nil && (observed <= 0 || (oauth && !stream && !errors.Is(failure, upstream.ErrIncompleteImageCount))) {
		return 0, false
	}
	count := observed
	// Use requested count only for successful eligible transports with no
	// positive observation, while API-key SSE must keep the image count
	// actually observed.
	if failure == nil && count <= 0 && (oauth || !stream || !eventStream) {
		count = requested
	}
	return count, true
}
