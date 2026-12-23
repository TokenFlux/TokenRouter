package credentials

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	acctcore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// execution_agent_identity.go prepares signed authorization and associates
// task credential updates with execution targets.
// The provider coordinator serializes task registration and rereads current
// credentials. This adapter ties the result back to the execution target.
//
// Registration and credential storage can fail at separate steps, leaving
// different observed or attempted in-memory values. Connection invalidation is
// passed to the coordinator after successful persistence. Response redaction
// uses the selected provider's credentials.

// ExecutionAgentIdentity adapts shared task registration and signed
// authentication for execution targets.
type ExecutionAgentIdentity struct {
	// store supplies provider reads and persistence for registered task IDs.
	store AgentStore
	// coordinator is shared by execution, usage, and probes, keeping positive
	// provider task locks common across those consumers within this process.
	coordinator *acctcore.OpenAITaskCoordinator
	// register creates the upstream task when no reusable ID survives locked
	// checks. An upstream task can remain created if the later credential write fails.
	register   func(context.Context, *acctcore.Record) (string, error)
	invalidate func(int64) // optional task-connection invalidation callback
	// taskMu supplies the coordinator fallback lock for targets without a positive
	// persistent ID. Keep the service at one address after this mutex is used.
	taskMu sync.Mutex
}

// NewExecutionAgentIdentity binds the shared task coordinator, optional store,
// registration callback, and optional connection invalidator. Task work
// requires the coordinator and registration dependencies; the returned service
// supplies its own fallback mutex.
func NewExecutionAgentIdentity(coordinator *acctcore.OpenAITaskCoordinator, store AgentStore, register func(context.Context, *acctcore.Record) (string, error), invalidate func(int64)) *ExecutionAgentIdentity {
	return &ExecutionAgentIdentity{store: store, coordinator: coordinator, register: register, invalidate: invalidate}
}

// Recover associates task registration and persistence with the target
// observed under the coordinator lock. A changed task is reused. The caller
// sees current credentials even when the write fails.
func (s *ExecutionAgentIdentity) Recover(ctx context.Context, value *gatewayprovider.ExecutionProvider, expectedTaskID string) error {
	if s == nil {
		return errors.New("openai gateway service is nil")
	}
	input := gatewayprovider.ExecutionRecord(value)
	// Repository rereads create distinct record pointers. Retain their loaded targets
	// so persistence writes the same target associated with each locked credential observation.
	originals := map[*acctcore.Record]*gatewayprovider.ExecutionProvider{input: value}
	executionTarget := func(record *acctcore.Record) *gatewayprovider.ExecutionProvider {
		if original, ok := originals[record]; ok {
			return original
		}
		return gatewayprovider.NewExecutionProvider(record)
	}
	options := acctcore.OpenAITaskOptions{
		FallbackMutex: &s.taskMu,
		Register: func(ctx context.Context, record *acctcore.Record) (string, error) {
			return s.register(ctx, executionTarget(record).View())
		},
		Persist: func(ctx context.Context, record *acctcore.Record, credentials map[string]any) error {
			original := executionTarget(record)
			// Task persistence can mutate credentials before failing. Mirror the target
			// map back so the coordinator receives that attempted update along with its error.
			err := PersistExecutionCredentials(ctx, s.store, original, credentials)
			record.Credentials = original.Record.Credentials
			return err
		},
	}
	if s.store != nil {
		options.Read = func(ctx context.Context, id int64) (*acctcore.Record, error) {
			original, err := s.store.GetByID(ctx, id)
			record := gatewayprovider.ExecutionRecord(original)
			originals[record] = original
			return record, err
		}
	}
	options.Invalidate = s.invalidate
	err := s.coordinator.Ensure(ctx, options, input, expectedTaskID)
	// The coordinator may install a fresher task during its locked reread. Transfer
	// the resulting observation even when later registration or persistence returns an error.
	if value != nil {
		value.Record.Credentials = input.Credentials
	}
	return err
}

// Headers returns signed Agent Identity authorization or a Bearer header
// containing token. Signed authorization ensures a usable task before signing.
func (s *ExecutionAgentIdentity) Headers(ctx context.Context, provider *gatewayprovider.ExecutionProvider, token string) (http.Header, error) {
	if provider == nil {
		return nil, errors.New("provider is nil")
	}
	headers := make(http.Header)
	if !provider.View().IsOpenAIAgentIdentity() {
		headers.Set("Authorization", "Bearer "+token)
		return headers, nil
	}
	if err := s.Recover(ctx, provider, ""); err != nil {
		return nil, err
	}
	key, err := provideradapter.AgentIdentityKey(provider.View())
	if err != nil {
		return nil, err
	}
	assertion, err := openai.BuildAgentAssertion(key, time.Now())
	if err != nil {
		return nil, err
	}
	headers.Set("Authorization", assertion)
	return headers, nil
}

// RefreshHeaders clones supplied headers and refreshes authorization when the
// target uses Agent Identity. Nil or ordinary targets
// return cloned headers.
func (s *ExecutionAgentIdentity) RefreshHeaders(ctx context.Context, provider *gatewayprovider.ExecutionProvider, headers http.Header) (http.Header, error) {
	if provider == nil {
		return upstream.CloneHeader(headers), nil
	}
	if !provider.View().IsOpenAIAgentIdentity() {
		return upstream.CloneHeader(headers), nil
	}
	refreshed := upstream.CloneHeader(headers)
	if refreshed == nil {
		refreshed = make(http.Header)
	}
	authHeaders, err := s.Headers(ctx, provider, "")
	if err != nil {
		return nil, err
	}
	refreshed.Set("Authorization", authHeaders.Get("Authorization"))
	return refreshed, nil
}

// UsesAgentIdentity checks the selected provider authentication mode.
func (s *ExecutionAgentIdentity) UsesAgentIdentity(ctx context.Context, provider *gatewayprovider.ExecutionProvider) bool {
	return provider != nil && provider.View().IsOpenAIAgentIdentity()
}

// Redact removes known credential values from Agent Identity responses.
func (s *ExecutionAgentIdentity) Redact(_ context.Context, provider *gatewayprovider.ExecutionProvider, body []byte) []byte {
	return provideradapter.RedactAgentIdentityBody(provider.View(), body)
}
