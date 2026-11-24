// Package upstream defines request execution and output interfaces shared by
// platform adapters.
// Each selected exchange reports usage and output evidence for gateway completion,
// while shared image parsing, transport markers, and error classifiers supply the
// request values used by those platform implementations.
//
// Start with:
//   - attempt.go: attempt inputs, results, and the execution interface.
//   - output.go: response headers, bytes, and flushes delivered to the caller's
//     output adapter.
//   - image_request_parse.go: image generation and edit request parsing.
//
// File groups:
//   - attempt.go, output.go, frame.go, responses_observation.go: execution and
//     output observations.
//   - image*.go: image models, request fields, uploads, and response bytes.
//   - error_message.go, model_error.go, stream_error.go: error classification
//     and client messages.
//   - client_tools_stream.go, responses_tool_stream.go: Responses client-tool stream conversion.
//   - gemini_stream.go, gemini_collect.go: validated Gemini stream consumption
//     and candidate-preserving buffered collection.
//   - sse_heartbeat.go: bounded upstream heartbeat classification and line filtering.
//   - http_profile.go, path_segment.go, session_identity.go, wait.go: transport,
//     paths, sessions, and cancellable waits.
package upstream
