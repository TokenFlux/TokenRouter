// Package testkit builds shared gateway fixtures for cross-protocol scenarios.
//
// Start with:
//   - provider_store.go: provider capabilities and common model fixtures.
//   - runtime_settings.go: runtime services backed by test settings.
//   - recording.go: observations for completion and usage assertions.
//
// File groups:
//   - health.go and health_stores.go: recorded provider state changes.
//   - request_credentials.go and token_repository.go: token and refresh fixtures.
//   - recording_stores.go and window_costs.go: cost and usage recording.
//   - qoder.go and response_readers.go: captured upstream exchanges.
package testkit
