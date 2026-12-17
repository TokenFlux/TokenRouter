package text

import (
	"context"
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// executor.go opens one request-local session for all HTTP text protocols.
// Entry actions select the configured switch limit before any provider is chosen.

var ErrExecutionRejected = errors.New("text execution rejected by request operation")

// Runtime binds synchronous HTTP output and admitted request snapshots.
type Runtime interface {
	Open(context.Context, execution.Request, upstream.OutputSink) (Ports, error)
}

// Options separates configured ceilings from per-provider retry policy.
type Options struct {
	MaxSwitches       int
	MaxGeminiSwitches int
	Observe           failover.Observe
}

type Executor struct {
	runtime Runtime
	options Options
}

func NewExecutor(runtime Runtime, options Options) *Executor {
	return &Executor{runtime: runtime, options: options}
}

// Execute opens a fresh session and preserves the last forwarded result even
// when a subsequent selection or resource acquisition fails.
func (e *Executor) Execute(ctx context.Context, in execution.Request, sink upstream.OutputSink) (execution.ExecutionResult, error) {
	ctx = requeststate.WithExecutionHints(ctx, in.Hints)
	ctx = requeststate.WithRoutingState(ctx, in.Routing)
	session, err := e.runtime.Open(ctx, in, sink)
	if err != nil {
		return execution.ExecutionResult{}, err
	}
	options := e.options
	if in.Text.Protocol == protocol.ProtocolGeminiGenerateContent {
		options.MaxSwitches = options.MaxGeminiSwitches
	}
	return Run(options, session)
}
