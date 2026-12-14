package provider

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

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
// different observed or attempted in-memory values. Header creation returns
// the signing task ID when recovery needs it, and connection invalidation is
// passed to the coordinator after successful persistence. Response redaction
// uses the selected provider's credentials.

// agentIdentityWSConnectionInvalidator discards connections tied to a
// provider's replaced signing task.
type agentIdentityWSConnectionInvalidator interface {
	// InvalidateAgentIdentityWSConnections discards connections using the provider's replaced task credentials.
	InvalidateAgentIdentityWSConnections(providerID int64)
}

// ExecutionAgentIdentity adapts shared task registration and signed
// authentication for execution targets.
type ExecutionAgentIdentity struct {
	// store supplies provider reads and persistence for registered task IDs.
	store ExecutionProviderStore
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

// ensureAgentIdentityTaskForProvider connects execution targets to the shared
// provider task coordinator. It retains a record-to-target association so
// registration and persistence callbacks use the target loaded for that
// record; the coordinator owns task locking, rereads, and registration order.
//
// The persistence callback copies credentials onto that target before storage
// and mirrors them back to the record even on errors. The final target
// copy-back also runs after Ensure returns. A failed registration or write may
// leave earlier in-memory updates or an upstream task; successful persistence
// permits optional connection invalidation.
func ensureAgentIdentityTaskForProvider(ctx context.Context, coordinator *acctcore.OpenAITaskCoordinator, register func(context.Context, *acctcore.Record) (string, error), repo ExecutionProviderStore, wsInvalidator agentIdentityWSConnectionInvalidator, taskMu *sync.Mutex, value *ExecutionProvider, expectedTaskID string) error {
	input := ExecutionRecord(value)
	// Repository rereads create distinct record pointers. Retain their loaded targets
	// so persistence writes the same target associated with each locked credential observation.
	originals := map[*acctcore.Record]*ExecutionProvider{input: value}
	legacyValue := func(record *acctcore.Record) *ExecutionProvider {
		if original, ok := originals[record]; ok {
			return original
		}
		return NewExecutionProvider(record)
	}
	options := acctcore.OpenAITaskOptions{
		FallbackMutex: taskMu,
		Register: func(ctx context.Context, record *acctcore.Record) (string, error) {
			return register(ctx, legacyValue(record).View())
		},
		Persist: func(ctx context.Context, record *acctcore.Record, credentials map[string]any) error {
			original := legacyValue(record)
			// Task persistence can mutate credentials before failing. Mirror the target
			// map back so the coordinator receives that attempted update along with its error.
			err := PersistExecutionCredentials(ctx, repo, original, credentials)
			record.Credentials = original.Record.Credentials
			return err
		},
	}
	if repo != nil {
		options.Read = func(ctx context.Context, id int64) (*acctcore.Record, error) {
			original, err := repo.GetByID(ctx, id)
			record := ExecutionRecord(original)
			originals[record] = original
			return record, err
		}
	}
	if wsInvalidator != nil {
		options.Invalidate = wsInvalidator.InvalidateAgentIdentityWSConnections
	}
	err := coordinator.Ensure(ctx, options, input, expectedTaskID)
	// The coordinator may install a fresher task during its locked reread. Transfer
	// the resulting observation even when later registration or persistence returns an error.
	if value != nil {
		value.Record.Credentials = input.Credentials
	}
	return err
}

// NewExecutionAgentIdentity binds the shared task coordinator, optional store,
// registration callback, and optional connection invalidator. Task work
// requires the coordinator and registration dependencies; the returned service
// supplies its own fallback mutex.
func NewExecutionAgentIdentity(coordinator *acctcore.OpenAITaskCoordinator, store ExecutionProviderStore, register func(context.Context, *acctcore.Record) (string, error), invalidate func(int64)) *ExecutionAgentIdentity {
	return &ExecutionAgentIdentity{store: store, coordinator: coordinator, register: register, invalidate: invalidate}
}

// Ensure delegates task reuse or replacement to the shared coordinator and
// copies observed credentials back. A nil receiver returns an error;
// expectedTaskID requests replacement when it matches the current task, while
// another task is reused.
func (s *ExecutionAgentIdentity) Ensure(ctx context.Context, provider *ExecutionProvider, expectedTaskID string) error {
	if s == nil {
		return errors.New("openai gateway service is nil")
	}
	return ensureAgentIdentityTaskForProvider(ctx, s.coordinator, s.register, s.store, s, &s.taskMu, provider, expectedTaskID)
}

// Headers returns signed Agent Identity authorization or a Bearer header
// containing token. Signed authorization ensures a usable task before signing.
func (s *ExecutionAgentIdentity) Headers(ctx context.Context, provider *ExecutionProvider, token string) (http.Header, error) {
	if provider == nil {
		return nil, errors.New("provider is nil")
	}
	headers := make(http.Header)
	if provider.View().IsOpenAIAgentIdentity() {
		agentHeaders, err := buildAgentIdentityAuthenticationHeaders(ctx, s.coordinator, s.register, s.store, s, &s.taskMu, provider)
		if err != nil {
			return nil, err
		}
		return agentHeaders, nil
	}
	headers.Set("Authorization", "Bearer "+token)
	return headers, nil
}

// buildAgentIdentityAuthenticationHeaders delegates task preparation and
// signing, returning the authentication headers and error. It discards the
// signing task ID; callers needing compare-based recovery use the WithTask
// variant instead.
func buildAgentIdentityAuthenticationHeaders(ctx context.Context, coordinator *acctcore.OpenAITaskCoordinator, register func(context.Context, *acctcore.Record) (string, error), repo ExecutionProviderStore, wsInvalidator agentIdentityWSConnectionInvalidator, taskMu *sync.Mutex, provider *ExecutionProvider) (http.Header, error) {
	headers, _, err := buildAgentIdentityAuthenticationHeadersWithTask(ctx, coordinator, register, repo, wsInvalidator, taskMu, provider)
	return headers, err
}

// buildAgentIdentityAuthenticationHeadersWithTask ensures task credentials,
// constructs a current-time assertion, and returns its task ID with
// authorization headers. A non-Agent-Identity target is rejected; the ID
// identifies the observed task for later replacement comparison.
func buildAgentIdentityAuthenticationHeadersWithTask(ctx context.Context, coordinator *acctcore.OpenAITaskCoordinator, register func(context.Context, *acctcore.Record) (string, error), repo ExecutionProviderStore, wsInvalidator agentIdentityWSConnectionInvalidator, taskMu *sync.Mutex, provider *ExecutionProvider) (http.Header, string, error) {
	if provider == nil || !provider.View().IsOpenAIAgentIdentity() {
		return nil, "", errors.New("agent identity provider is required")
	}
	if err := ensureAgentIdentityTaskForProvider(ctx, coordinator, register, repo, wsInvalidator, taskMu, provider, ""); err != nil {
		return nil, "", err
	}
	key, err := provideradapter.AgentIdentityKey(provider.View())
	if err != nil {
		return nil, "", err
	}
	assertion, err := openai.BuildAgentAssertion(key, time.Now())
	if err != nil {
		return nil, "", err
	}
	headers := make(http.Header)
	headers.Set("Authorization", assertion)
	return headers, key.TaskID, nil
}

// RefreshHeaders clones supplied headers and refreshes authorization when the
// target uses Agent Identity. Nil or ordinary targets
// return cloned headers.
func (s *ExecutionAgentIdentity) RefreshHeaders(ctx context.Context, provider *ExecutionProvider, headers http.Header) (http.Header, error) {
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
	authHeaders, err := buildAgentIdentityAuthenticationHeaders(ctx, s.coordinator, s.register, s.store, s, &s.taskMu, provider)
	if err != nil {
		return nil, err
	}
	refreshed.Set("Authorization", authHeaders.Get("Authorization"))
	return refreshed, nil
}

// Recover refreshes a rejected task under the provider lock.
func (s *ExecutionAgentIdentity) Recover(ctx context.Context, provider *ExecutionProvider, expectedTaskID string) error {
	return s.Ensure(ctx, provider, expectedTaskID)
}

// UsesAgentIdentity checks the selected provider authentication mode.
func (s *ExecutionAgentIdentity) UsesAgentIdentity(ctx context.Context, provider *ExecutionProvider) bool {
	return provider != nil && provider.View().IsOpenAIAgentIdentity()
}

// Redact removes known credential values from Agent Identity responses.
func (s *ExecutionAgentIdentity) Redact(_ context.Context, provider *ExecutionProvider, body []byte) []byte {
	return provideradapter.RedactAgentIdentityBody(provider.View(), body)
}

// InvalidateAgentIdentityWSConnections invokes the configured connection
// invalidation callback for id after task replacement. A missing callback
// performs no action; the shared task coordinator decides when successful
// persistence permits invalidation.
func (s *ExecutionAgentIdentity) InvalidateAgentIdentityWSConnections(id int64) {
	if s.invalidate != nil {
		s.invalidate(id)
	}
}
