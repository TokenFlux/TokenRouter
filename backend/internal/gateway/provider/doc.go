// Package provider binds a provider record to the current execution route.
// Execution targets carry request-private configuration and capability evidence.
// All exchange adapters depend on this package through the same target view.
//
// Start with:
//   - execution_provider.go: copy a record and retain an attempt's resolved route.
//   - route_plan.go: resolve group mapping and verify the selected target.
//   - model_policy.go: apply platform mapping, support and scheduling rules.
//
// File groups:
//   - model_attributes.go and model_qualification.go: model capabilities and eligibility.
//   - selection.go and text_profile.go: selected targets and endpoint profiles.
//   - runtime_readers.go: live settings shared across request adapters.
package provider
