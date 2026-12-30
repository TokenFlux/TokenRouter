// Package convert executes cross-protocol conversion pipelines, native replay
// envelope rewriting, and same-protocol OpenAI Responses tool adaptation over
// canonical IR values and raw ordered JSON objects.
//
// Start here:
//   - exchange.go: builds per-attempt request conversions, response transforms, and stream sessions.
//   - dialect.go: resolves target protocol capability dialects and default parameter rules.
//   - stream.go: adapts upstream SSE frames into client SSE frames with semantic annotations.
//
// File groups:
//   - buffer.go, output_meaning.go, registry.go: buffered SSE-to-JSON assembly, semantic/terminal flags, and codec registration.
//   - carriers.go, markers.go, native_replay.go: trc1 reasoning-envelope carriers, client-marker stripping, and lossless native replay repair.
//   - images.go and hosted_images.go: generation, editing and hosted result reconciliation.
//   - search.go and compact.go: standalone search evidence and encrypted summary replay.
//   - responses_bridge.go: native input preservation and HTTP bridge controls.
//   - tools_*.go: IR tool lowering and raising, serializable ToolMap state, and same-protocol Responses tool adaptation.
package convert
