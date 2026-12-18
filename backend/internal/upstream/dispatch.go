package upstream

import (
	"errors"
	"net"
	"strings"
	"syscall"
)

// DispatchError carries evidence from the request builder or transport.
// It deliberately never interpolates the private cause into client text.
type DispatchError struct {
	Cause       error
	Preparation bool
}

func (e *DispatchError) Error() string {
	if e.Preparation {
		return "upstream request preparation failed"
	}
	return "upstream transport failed"
}
func (e *DispatchError) Unwrap() error { return e.Cause }

// BeforeSend requires positive evidence that the connection could not be
// established. A timeout while reading a response is not such evidence.
func (e *DispatchError) BeforeSend() bool {
	if e.Preparation || e.Cause == nil {
		return false
	}
	if op, ok := errors.AsType[*net.OpError](e.Cause); ok {
		return op.Op == "dial"
	}
	if _, ok := errors.AsType[*net.DNSError](e.Cause); ok {
		return true
	}
	if errors.Is(e.Cause, syscall.ECONNREFUSED) {
		return true
	}
	// A relay may retain the dial failure text but not the net.OpError.
	msg := strings.ToLower(strings.TrimSpace(e.Cause.Error()))
	return strings.HasPrefix(msg, "dial tcp") && strings.HasSuffix(msg, ": connection refused")
}
