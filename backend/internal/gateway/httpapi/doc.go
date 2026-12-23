// Package httpapi registers gateway routes and owns the request and response
// boundaries shared across business handlers. Application assembly supplies
// endpoint functions. Neither registration nor middleware selects an executor.
//
// Entry points:
//   - routes.go and protocol_routes.go bind endpoints and aliases.
//   - authorization.go and body.go establish identity and bounded input.
//   - operation_admission.go and provider_attempt.go acquire request resources.
//   - output.go applies upstream headers only while the client can receive them.
//   - error_rule_binding.go and failover_projection.go select public failures.
//   - ops_observation.go and ops_capture.go record dispatch and delivery evidence.
//
// Handler lifetimes belong to each operation. The exchange subpackage bridges a
// selected provider to HTTP, while this package owns heartbeat accounting, client
// commitment, cancellation, and the transfer of frozen completion inputs.
package httpapi
