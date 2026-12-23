// Package httpapi admits HTTP conversations and owns each exchange session.
//
// Start here:
//   - text_admission.go validates input, resolves funding, and holds user resources.
//   - text.go starts the shared conversation loop on the admitted request.
//   - session.go keeps immutable inputs separate from the selected provider.
//
// File groups:
//   - text_*.go, compact_request.go and gemini_native.go prepare client protocols.
//   - selection.go, admission.go and sessions.go own routing and provider leases.
//   - forward.go, gemini.go and feedback.go dispatch and classify exchanges.
//   - completion.go and errors.go commit receipts and present terminal failures.
package httpapi
