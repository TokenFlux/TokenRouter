package provider

import (
	"context"
	"fmt"
	"strings"
	"sync"

	egressprovider "github.com/TokenFlux/TokenRouter/internal/egress/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	openaiwire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/qoder"
)

// qoder_runtime.go constructs Qoder execution targets and publishes the
// runtime executor with its activity callback. Qoder requests use a
// conversation store and a lazily constructed executor shared by this runtime.
// The activity callback is captured on the first executor read, so application
// binding precedes request execution, while provider mapping rewrites the wire
// model and leaves response identity separate.
//
// Targets defer credential, attribute, dialect, transport, and site-profile
// lookup to callbacks using the provider record. A bad site can appear as Global
// in initial metadata but still fail production client creation, while an
// injected nonproduction client can bypass that creation path. The mutex
// coordinates executor publication and callback binding inside this process;
// callers serialize access to borrowed provider values and own selection,
// funding, and retries.

// QoderRuntimeOptions binds app-owned token, transport, attribute, health, and
// conversation dependencies.
type QoderRuntimeOptions struct {
	// request model attribute service
	Attributes *routing.ModelAttributeService
	// Qoder session credential source
	Tokens *provideradapter.QoderTokenProvider
	// Client is reused when it is not a concrete production qoder.Client.
	// A concrete production client is rebuilt from the provider site profile.
	Client qoder.StreamClient
	// shared Qoder request transport
	Transport provideradapter.QoderTransport
	// provider TLS profile reader
	Profiles *egressprovider.TLSProfiles
	// provider failure state writer
	Health provideradapter.QoderHealthStore
	// Conversations can supply the app-owned conversation store. Nil selects a
	// runtime-owned store with QoderConversationTTL when NewQoderRuntime constructs it.
	Conversations *qoder.QoderConversationStore
}

// QoderRuntime lazily owns a shared executor using its bound conversation
// store.
type QoderRuntime struct {
	options QoderRuntimeOptions // bound app execution dependencies
	// mu protects executor publication and enter binding. The runtime must stay
	// at one address once those methods start using the lock.
	mu sync.Mutex
	// shared executor conversation storage
	conversations *qoder.QoderConversationStore
	// executor is created once under mu using the current enter callback.
	// It remains the same object for subsequent attempts handled by this runtime.
	executor *qoder.Executor
	// enter is captured when executor is created; bind it before that first
	// read so application activity admission covers each platform attempt.
	enter func() (func(), error)
}

// NewQoderRuntime binds dependencies and uses the supplied conversation store
// or creates one with QoderConversationTTL. Construction starts no execution;
// provider selection, funding, and retry policy remain with the gateway caller.
func NewQoderRuntime(options QoderRuntimeOptions) *QoderRuntime {
	conversations := options.Conversations
	if conversations == nil {
		conversations = qoder.NewQoderConversationStore(qoder.QoderConversationTTL)
	}
	return &QoderRuntime{options: options, conversations: conversations}
}

// BindAttemptActivity sets the activity callback under the runtime mutex. Bind
// it before the first Executor call, since an already constructed executor
// keeps the callback captured when it was created.
func (r *QoderRuntime) BindAttemptActivity(enter func() (func(), error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.enter = enter
}

// Executor lazily constructs and returns one Qoder executor under the runtime
// mutex. It captures the conversation store and current activity callback at
// first construction, so later bindings do not modify that executor.
func (r *QoderRuntime) Executor() *qoder.Executor {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Capture activity and conversation dependencies once when publishing this
	// executor so every subsequent caller receives the same initialized owner.
	if r.executor == nil {
		r.executor = qoder.NewExecutor(qoder.ExecuteOptions{Conversations: r.conversations, Enter: r.enter})
	}
	return r.executor
}

// PrepareQoderTarget returns the shared executor and one attempt input with
// legacy Responses ingress normalized, provider model mapped, stream flag
// extracted, and cached attribute and ConversionDialect resolvers bound onto
// Target. Normalization failures stay recorded on Target.IngressError so
// Executor.Execute surfaces them as local RequestError rejections.
func (r *QoderRuntime) PrepareQoderTarget(
	metadata qoder.RequestMetadata,
	value *provider.Record,
	body []byte,
	wire protocol.ProtocolID,
	responseModel string,
) (upstream.Executor, upstream.AttemptInput) {
	return r.PrepareQoderTargetWithContext(context.Background(), metadata, value, body, wire, responseModel)
}

// PrepareQoderTargetWithContext prepares one Qoder attempt while reading
// out-of-band client model, group-mapped model, and streaming hints from ctx
// when the raw client JSON omits top-level model or stream fields. Payloads
// without a top-level model member remain byte-identical so strict request
// decoders record no synthetic extra_dropped losses.
func (r *QoderRuntime) PrepareQoderTargetWithContext(
	ctx context.Context,
	metadata qoder.RequestMetadata,
	value *provider.Record,
	body []byte,
	wire protocol.ProtocolID,
	responseModel string,
) (upstream.Executor, upstream.AttemptInput) {
	preparedBody := body
	var ingressErr error
	if wire == protocol.ProtocolOpenAIResponses {
		normalized, changed, normErr := NormalizeOpenAIResponsesLegacyIngress(body)
		if normErr != nil {
			ingressErr = normErr
		} else if changed {
			preparedBody = normalized
		}
	}

	preMappedModel := ""
	if wire != protocol.ProtocolGeminiGenerateContent {
		preMappedModel, _ = qoder.ExtractTopLevelModelJSON(preparedBody)
	}
	preMappedEffort := requeststate.ExtractRoutingReasoningEffort(preparedBody, wire)
	mappedBody := preparedBody
	mappedModelOverride := ""
	var stream bool
	if preMappedModel != "" {
		mappedBody = mapQoderRequestModel(value, preparedBody, preMappedModel, preMappedEffort)
		stream = qoder.ExtractTopLevelStreamJSON(mappedBody)
	} else {
		baseModel := requeststate.MappedModelFromContext(ctx)
		if baseModel == "" {
			baseModel = requeststate.ClientModelFromContext(ctx)
		}
		if baseModel == "" {
			baseModel = strings.TrimSpace(responseModel)
		}
		preMappedModel = baseModel
		mappedModelOverride = resolveQoderMappedModelName(value, baseModel, preMappedEffort)
		if hintedStream, hasHint := requeststate.ClientStreamFromContext(ctx); hasHint {
			stream = hintedStream
		} else {
			stream = qoder.ExtractTopLevelStreamJSON(mappedBody)
		}
	}

	target := r.Target(metadata, value)
	target.IngressError = ingressErr
	target.MappedModel = mappedModelOverride

	// Synchronize per-attempt attribute resolution under cacheMu so Target.Dialect
	// and Target.Attributes reuse one resolved snapshot for the same model and wire
	// protocol without querying ModelAttributeService twice.
	var (
		cacheMu    sync.Mutex
		hasCached  bool
		cachedMod  string
		cachedWire protocol.ProtocolID
		cachedRes  modelrules.Resolution
	)
	baseAttrResolver := target.Attributes
	resolveCachedAttributes := func(ctx context.Context, model string, clientWire protocol.ProtocolID) (modelrules.Resolution, error) {
		cacheMu.Lock()
		if hasCached && cachedMod == model && cachedWire == clientWire {
			res := cachedRes
			cacheMu.Unlock()
			return res, nil
		}
		cacheMu.Unlock()

		res, err := baseAttrResolver(ctx, model, clientWire)
		if err != nil {
			return modelrules.Resolution{}, err
		}
		cacheMu.Lock()
		hasCached = true
		cachedMod = model
		cachedWire = clientWire
		cachedRes = res
		cacheMu.Unlock()
		return res, nil
	}

	target.Attributes = resolveCachedAttributes
	target.Dialect = func(ctx context.Context, model string, clientWire protocol.ProtocolID) (convert.Dialect, error) {
		baseRes, err := resolveCachedAttributes(ctx, model, clientWire)
		if err != nil {
			return convert.Dialect{}, err
		}
		adjusted := baseRes.ForRequest(ModelRequestState(mappedBody))
		execTarget := NewExecutionProvider(value)
		effortCtx := ctx
		if effortCtx == nil {
			effortCtx = context.Background()
		}
		if preMappedEffort != "" && requeststate.RoutingReasoningEffortFromContext(effortCtx) == "" {
			effortCtx = requeststate.WithRoutingReasoningEffort(effortCtx, preMappedEffort)
		}
		dialect := ConversionDialect(effortCtx, execTarget, adjusted, protocol.ProtocolQoderChat)
		// Recheck effort_model_mapping against the pre-provider-mapped model when no
		// RoutePlan was attached to ctx so direct attempts strip consumed effort too.
		if !dialect.StripEffort && preMappedModel != "" && preMappedModel != model &&
			ExecutionModelPolicy(execTarget).ShouldStripWireEffort(effortCtx, preMappedModel) {
			dialect.StripEffort = true
		}
		return dialect, nil
	}

	return r.Executor(), upstream.AttemptInput{
		Protocol:      wire,
		Body:          mappedBody,
		ResponseModel: responseModel,
		Stream:        stream,
		Target:        target,
	}
}

// Target binds provider metadata plus callbacks for attributes, session
// credentials, client selection, and request transport. Site parse errors use
// Global in metadata initially; production client construction reparses the
// provider and returns site errors when invoked.
//
// A supplied nonproduction StreamClient is reused for fixtures or custom
// execution; a concrete Qoder client is rebuilt from the current site profile.
// Attribute lookup reuses request sessions or creates one from the bound
// service. Callers keep the borrowed provider record stable while those
// callbacks resolve its credentials, site, proxy, and model identity.
func (r *QoderRuntime) Target(metadata qoder.RequestMetadata, value *provider.Record) *qoder.Target {
	site, err := qoderRuntimeSite(value)
	// Metadata remains constructible when site parsing fails; the production client
	// callback reparses and returns that error before it can choose a site profile.
	if err != nil {
		site = qoder.SiteGlobal
	}
	id := int64(0)
	if value != nil {
		id = value.ID
	}
	return &qoder.Target{
		ProviderID: id, Site: site, Metadata: metadata,
		Attributes: func(ctx context.Context, model string, wire protocol.ProtocolID) (modelrules.Resolution, error) {
			if _, err := value.QoderModelIndex(); err != nil {
				return modelrules.Resolution{}, &qoder.APIError{StatusCode: 503, Code: "model_catalog_unavailable", Message: err.Error()}
			}
			target := value.ModelAttributeRoute(model, string(wire), string(protocol.ProtocolQoderChat))
			session := routing.ModelAttributesFromContext(ctx)
			if session == nil {
				session = r.options.Attributes.NewSession()
			}
			var groupID int64
			if group, ok := requeststate.GroupFromContext(ctx); ok && group != nil {
				groupID = group.ID
			}
			return session.Resolve(ctx, groupID, target)
		},
		Session: func(ctx context.Context) (*qoder.SessionContext, error) {
			return r.options.Tokens.GetSession(ctx, value)
		},
		Client: func() (qoder.StreamClient, error) {
			if r.options.Client != nil {
				if _, production := r.options.Client.(*qoder.Client); !production {
					return r.options.Client, nil
				}
			}
			resolved, err := qoderRuntimeSite(value)
			if err != nil {
				return nil, err
			}
			profile, err := qoder.ProfileForSite(resolved)
			if err != nil {
				return nil, err
			}
			return qoder.NewClientForProfile(profile), nil
		},
		Doer: provideradapter.QoderRequestDoer(value, r.options.Transport, r.options.Profiles),
	}
}

// ObserveQoderFailure passes a provider-attributed execution error to the
// shared Qoder health observer. Nil runtime or provider returns immediately;
// the adapter decides how API failure classifications affect persistent state.
func (r *QoderRuntime) ObserveQoderFailure(ctx context.Context, value *provider.Record, err error) {
	if r == nil || value == nil {
		return
	}
	provideradapter.ObserveQoderUpstreamError(ctx, value.ID, r.options.Health, err)
}

// qoderRuntimeSite parses the provider credential site using Qoder platform
// rules. A nil record returns Global with an error, allowing callers to choose
// metadata recovery while execution still reports missing provider configuration.
func qoderRuntimeSite(value *provider.Record) (qoder.Site, error) {
	if value == nil {
		return qoder.SiteGlobal, fmt.Errorf("qoder: provider is nil")
	}
	return qoder.ParseSite(value.GetCredential("site"))
}

// mapQoderRequestModel applies one nonempty effort-aware provider model mapping
// using jsontext-extracted model and protocol-aware reasoning effort without
// decoding through map[string]any or gjson. Nil or non-Qoder records, empty
// bodies or models, and unchanged target names return body untouched.
func mapQoderRequestModel(value *provider.Record, body []byte, model, effort string) []byte {
	if len(body) == 0 || model == "" {
		return body
	}
	mapped := resolveQoderMappedModelName(value, model, effort)
	if mapped == "" || mapped == model {
		return body
	}
	return openaiwire.ReplaceModelInBody(body, mapped)
}

// resolveQoderMappedModelName resolves one effort-aware provider model mapping
// hop for model without modifying request bytes. Nil or non-Qoder records,
// empty models, or unmatched mappings return model unchanged.
func resolveQoderMappedModelName(value *provider.Record, model, effort string) string {
	trimmed := strings.TrimSpace(model)
	if value == nil || !value.IsQoder() || trimmed == "" {
		return trimmed
	}
	mapped, matched, _ := provider.ResolveMappedModelForEffort(
		provider.ResolveModelMapping(value, provideradapter.ModelDefaults()),
		provider.ResolveEffortModelMapping(value),
		trimmed,
		effort,
	)
	if !matched || strings.TrimSpace(mapped) == "" {
		return trimmed
	}
	return strings.TrimSpace(mapped)
}
