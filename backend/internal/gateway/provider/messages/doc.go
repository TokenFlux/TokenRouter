// Package messages executes selected-provider Anthropic requests for native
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
//   - compatible_*.go: third-party native and converted Messages dispatch.
//   - result_projection.go: inclusive client view of native token buckets.
//   - contracts.go, preparation.go: dependency interfaces, runtime options, and construction.
//   - requests.go, mimic.go, metadata.go: headers, client identity, and OAuth mimicry.
//   - bedrock.go, passthrough.go, conversion_ir.go, count.go, search.go: platform handling, IR conversion, counting, and search.
//   - responses.go, errors.go, transport.go, compatibility.go: responses, health observations, and compatibility errors.
package messages
