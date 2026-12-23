// Package responses binds Responses requests to the selected provider,
// including HTTP passthrough, compatible clients and Grok-specific exchanges.
//
// Start here:
//   - prelude.go: identity, ingress policy and transport preparation.
//   - converted_exchange.go: one dispatch and repair cycle for converted Messages, Chat and Gemini.
//   - http.go: a selected HTTP exchange and bounded recovery.
//
// File groups:
//   - requests.go, converted.go and transform*.go: request conversion and model policy.
//   - passthrough*.go: native Responses passthrough and failures.
//   - grok_*.go: OAuth requests, image descriptions and upstream observations.
package responses
