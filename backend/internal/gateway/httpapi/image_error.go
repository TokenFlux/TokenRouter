package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
)

// image_error.go handles JSON and SSE failures after image heartbeat commitment.

// ImageErrorResponse carries sanitized image error fields for HTTP JSON before
// stream commitment or an SSE error event afterward.
type ImageErrorResponse struct {
	// Status is requested when writing the error; a heartbeat may already have
	// committed status 200, which the underlying writer retains.
	Status int // requested HTTP status
	// Code and Param are included when their trimmed values are nonempty. Type
	// and Message are supplied by the caller and are written as provided.
	// Type: supplied error category. Message: supplied client message.
	// Code: optional error code. Param: optional parameter name.
	Type, Message, Code, Param string
}

// WriteImageError attempts a final image error in JSON or SSE when actual
// response content has not been written. Missing context, writer or value
// returns false.
// A true result denotes attempted presentation. Gin handles transport errors.
//
// Heartbeats can commit HTTP status while leaving adjusted output negative.
// That case stops further activity and writes the error in the selected JSON
// or SSE format. A response with nonnegative adjusted output is left intact.
// Code and Param are trimmed and included only when populated; Type and Message
// retain their supplied values.
func WriteImageError(c *gin.Context, value *ImageErrorResponse) bool {
	if c == nil || c.Writer == nil || value == nil {
		return false
	}
	// Stop the shared SSE controller before inspecting bytes or writing errors;
	// a pending beat must not race the decision between HTTP JSON and SSE framing.
	StopOpenAICompactSSEKeepaliveCommitted(c)
	jsonCommitted := StopOpenAIImagesJSONKeepaliveCommitted(c)
	streamCommitted := c.Writer.Written() && strings.Contains(strings.ToLower(c.Writer.Header().Get("Content-Type")), "text/event-stream")
	// Heartbeat-only commitment still permits one final error. The adjusted count
	// prevents appending another terminal response after actual media output.
	if c.Writer.Written() && HeartbeatAdjustedWrittenSize(c) >= 0 {
		return false
	}
	object := gin.H{"type": value.Type, "message": value.Message}
	if code := strings.TrimSpace(value.Code); code != "" {
		object["code"] = code
	}
	if param := strings.TrimSpace(value.Param); param != "" {
		object["param"] = param
	}
	if streamCommitted {
		payload, err := json.Marshal(gin.H{"error": object})
		if err != nil {
			_ = c.Error(err)
			return false
		}
		// The wire status is already 200. Keep the intended upstream failure in
		// observations and mark terminal presentation before attempting its only frame.
		if c.Request != nil && c.Request.Context().Err() != nil {
			// Upstream work can finish after client departure. Retain its error
			// evidence while letting request finalization keep the canceled lifecycle.
			RecordOpsStreamError(c, OpsStreamError{ErrType: value.Type, Code: value.Code, Message: value.Message, IntendedStatus: value.Status})
		} else {
			MarkOpsStreamFailure(c, value.Type, value.Code, value.Message, value.Status)
		}
		MarkResponseCommitted(c)
		if _, err := fmt.Fprintf(c.Writer, "event: error\ndata: %s\n\n", payload); err != nil {
			_ = c.Error(err)
		}
		c.Writer.Flush()
		return true
	}
	if jsonCommitted {
		RecordOpsStreamError(c, OpsStreamError{ErrType: value.Type, Code: value.Code, Message: value.Message, IntendedStatus: value.Status})
	}
	MarkResponseCommitted(c)
	c.JSON(value.Status, gin.H{"error": object})
	return true
}
