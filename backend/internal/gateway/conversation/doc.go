// Package conversation coordinates admitted text and multimodal requests.
// The outer loop alone selects another provider. Protocol flows rebuild a
// request on the same target only for their specific recovery conditions.
//
// Start here:
//   - outcome.go: receipt and completion decisions.
//   - loop.go: selection, attempts, resource release and completion.
//   - conversion.go: the shared converted Messages exchange.
//
// File groups:
//   - conversion*.go: IR conversion and signature repair across Messages transports.
//   - gemini*.go: Antigravity wrapped Gemini attempts.
//   - reply.go: HTTP response evidence and provider failure observations.
//   - responses.go and outcome.go: capability checks and receipt eligibility.
package conversation
