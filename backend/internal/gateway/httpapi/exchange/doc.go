// Package exchange adapts a selected provider to one HTTP attempt. It prepares
// the upstream request, invokes the target protocol, and hands stream or
// buffered output to the HTTP delivery boundary. It does not register
// endpoints, choose another provider, or submit user billing.
//
// Entry points:
//   - unified_text_executor.go dispatches a conversation attempt.
//   - openai_responses_execution.go binds Responses conversion or passthrough.
//   - messages_executor.go and google_executors.go bind native protocol runtimes.
//   - grok_executor.go supplies platform-specific text, media, and voice calls.
//   - openai_images_execution.go supplies shared HTTP and creative image execution.
//
// Request builders resolve credentials, headers and session identity. Output
// adapters read protocol receipts and observe health. The parent package owns
// client commitment, error rule binding, keepalive and request observation.
package exchange
