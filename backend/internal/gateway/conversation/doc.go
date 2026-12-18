// Package conversation coordinates admitted text and multimodal requests.
// The outer loop alone selects another provider. Protocol flows rebuild a
// request on the same target only for their specific recovery conditions.
//
// Start here:
//   - executor.go: request-local state and application bindings.
//   - loop.go: selection, attempts, resource release and completion.
//   - conversion.go: the shared converted Messages exchange.
//
// File groups:
//   - messages*.go and anthropic*.go: native Messages and API key passthrough.
//   - conversion*.go and mimic.go: IR conversion, signature repair and client preparation.
//   - gemini*.go: Antigravity wrapped Gemini attempts.
//   - count*.go: upstream Messages counting after slot-free admission.
//   - responses.go and outcome.go: capability checks and recovery observations.
package conversation
