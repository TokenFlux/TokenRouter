// Package messageforward executes selected-provider Anthropic requests for native
// Messages, counting, and OpenAI conversion. Each attempt retains its own beta,
// tool restoration, and response state while injected application services provide
// credentials, transport, health policy, and request-time settings.
//
// Reading entry points:
//   - runtime.go: Messages, token counting, and Chat/Responses conversion entry points.
//   - attempt.go: model preparation, credentials, and state for one forwarding attempt.
//   - exchange.go: upstream request construction, retries, and response options.
//
// File groups:
//   - contracts.go, preparation.go: dependency interfaces, runtime options, and construction.
//   - requests.go, mimic.go, metadata.go, cache_policy.go: headers, client identity, and cache policies.
//   - bedrock.go, passthrough.go, conversion.go, conversion_ir.go, count.go, search.go: platform handling, conversion, counting, and search.
//   - responses.go, errors.go, transport.go, compatibility.go: responses, health observations, and compatibility errors.
package messageforward
