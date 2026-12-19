package middleware

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/server/httpconfig"
)

// security_headers.go sets browser security headers and prepares nonce-bearing
// content policies for HTML and SVG responses.
// Placeholder-based browser policies use a request nonce in both the CSP header
// and the HTML rendered by the frontend server. Configured policies are
// supplemented with the sources the application's CAPTCHA, identity, payment,
// analytics, and loopback-import integrations are granted. A fixed policy is
// prepared when middleware is constructed, while optional frame origins and
// nonces are computed lazily only when an eligible response writes HTML or SVG
// (or when a handler explicitly requests the nonce via GetNonceFromContext).
//
// Baseline response headers apply to every response. Disabled CSP, WebSocket
// upgrades, and non-GET/HEAD requests bypass the response wrapper completely so
// JSON and SSE API hot paths never allocate a wrapper, invoke the frame reader,
// or generate a CSP nonce. Policy editing uses textual directive insertion, so
// callers provide canonical CSP source tokens and policy syntax. If the entropy
// reader fails, crypto/rand.Read terminates the process before the middleware
// can apply its fallback policy.

const (
	// CSPNonceKey names the Gin entry used to share the request nonce with
	// frontend rendering.
	CSPNonceKey = "csp_nonce"
	// cspStateKey stores the per-request lazy nonce and policy state in Gin context.
	cspStateKey = "csp_state"
)

// cspRequestState defers nonce generation and policy assembly until either a
// handler requests the nonce or an HTML/SVG response commits its headers.
type cspRequestState struct {
	policy             string
	getFrameSrcOrigins func() []string
	nonceOnce          sync.Once
	nonce              string
	nonceErr           error
}

// cspResponseWriter delays Content-Security-Policy header assignment until the
// first header-committing write, flush, or handler return so JSON/SSE API
// responses skip nonce generation and dynamic frame-src reads.
type cspResponseWriter struct {
	gin.ResponseWriter
	context *gin.Context
	state   *cspRequestState
	once    sync.Once
}

// GenerateNonce returns sixteen random bytes encoded as padded standard base64
// text for CSP. If the entropy reader fails, crypto/rand.Read terminates the
// process before GenerateNonce can return an error to its caller.
func GenerateNonce() (string, error) {
	// Sixteen random bytes supply a 128-bit nonce value.
	b := make([]byte, 16)
	// The error check follows the Read signature. An entropy-reader failure
	// terminates the process before this branch can run.
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate CSP nonce: %w", err)
	}
	// Encode nonce bytes as padded base64 so the shared HTML and response-policy
	// value uses printable text rather than raw random bytes.
	return base64.StdEncoding.EncodeToString(b), nil
}

// GetNonceFromContext returns the string nonce stored under CSPNonceKey in c,
// generating and caching it lazily when SecurityHeaders prepared request state
// for an eligible GET/HEAD request. Missing values, nil contexts, or wrong-type
// entries return empty text.
func GetNonceFromContext(c *gin.Context) string {
	if c == nil {
		return ""
	}
	if nonce, exists := c.Get(CSPNonceKey); exists {
		if s, ok := nonce.(string); ok {
			return s
		}
		return ""
	}
	if raw, exists := c.Get(cspStateKey); exists {
		if state, ok := raw.(*cspRequestState); ok && state != nil {
			nonce, _ := state.ensureNonce(c)
			return nonce
		}
	}
	return ""
}

// SecurityHeaders constructs baseline browser-header middleware from cfg and an
// optional frame-origin reader. Blank policy selects DefaultCSPPolicy and
// runtime supplementation runs at construction. Baseline security headers are
// written on every response; disabled CSP, WebSocket upgrades, and non-GET/HEAD
// requests skip wrapping before invoking the frame reader or generating a nonce.
//
// For eligible GET/HEAD requests, Content-Security-Policy is emitted only when
// the response media type is text/html, application/xhtml+xml, or image/svg+xml
// and no CSP header was already written by the handler. Handlers that need the
// nonce inside rendered HTML call GetNonceFromContext before writing, and the
// same nonce is substituted into the emitted header.
func SecurityHeaders(cfg httpconfig.CSPConfig, getFrameSrcOrigins func() []string) gin.HandlerFunc {
	policy := strings.TrimSpace(cfg.Policy)
	if policy == "" {
		policy = httpconfig.DefaultCSPPolicy
	}

	// Apply the configured integration permissions once before serving requests.
	// Per-request work can then add current frame sources and substitute that
	// request's nonce when an HTML/SVG response is actually produced.
	policy = enhanceCSPPolicy(policy)

	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		if !cfg.Enabled || c.Request == nil || c.IsWebsocket() ||
			(c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead) {
			c.Next()
			return
		}

		state := &cspRequestState{
			policy:             policy,
			getFrameSrcOrigins: getFrameSrcOrigins,
		}
		c.Set(cspStateKey, state)
		writer := &cspResponseWriter{
			ResponseWriter: c.Writer,
			context:        c,
			state:          state,
		}
		c.Writer = writer
		c.Next()
		writer.finalize(nil)
	}
}

func (s *cspRequestState) ensureNonce(c *gin.Context) (string, error) {
	s.nonceOnce.Do(func() {
		if c != nil {
			if existing, exists := c.Get(CSPNonceKey); exists {
				if str, ok := existing.(string); ok && str != "" {
					s.nonce = str
					return
				}
			}
		}
		s.nonce, s.nonceErr = GenerateNonce()
		if s.nonceErr == nil && c != nil {
			c.Set(CSPNonceKey, s.nonce)
		}
	})
	return s.nonce, s.nonceErr
}

// Unwrap exposes the wrapped response writer for http.ResponseController.
func (w *cspResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// WriteHeader delegates Gin's status buffering while deferring CSP finalization
// until headers are actually committed (Gin's Render sets Content-Type after
// calling WriteHeader).
func (w *cspResponseWriter) WriteHeader(statusCode int) {
	w.ResponseWriter.WriteHeader(statusCode)
}

// WriteHeaderNow finalizes CSP before committing buffered response headers.
func (w *cspResponseWriter) WriteHeaderNow() {
	w.finalize(nil)
	w.ResponseWriter.WriteHeaderNow()
}

// Write finalizes CSP using data for Content-Type sniffing when needed, then
// delegates to the wrapped Gin writer.
func (w *cspResponseWriter) Write(data []byte) (int, error) {
	w.finalize(data)
	return w.ResponseWriter.Write(data)
}

// WriteString finalizes CSP before delegating string output to Gin's writer.
func (w *cspResponseWriter) WriteString(data string) (int, error) {
	var sample []byte
	if w.Header().Get("Content-Type") == "" && data != "" {
		sample = []byte(data[:min(len(data), 512)])
	}
	w.finalize(sample)
	return w.ResponseWriter.WriteString(data)
}

// Flush finalizes CSP before flushing the wrapped response writer.
func (w *cspResponseWriter) Flush() {
	w.finalize(nil)
	w.ResponseWriter.Flush()
}

func (w *cspResponseWriter) finalize(body []byte) {
	if w == nil || w.state == nil {
		return
	}
	w.once.Do(func() {
		headers := w.Header()
		if headers.Get("Content-Security-Policy") != "" {
			return
		}
		contentType := headers.Get("Content-Type")
		if contentType == "" && len(body) > 0 {
			contentType = http.DetectContentType(body)
		}
		if !shouldApplyCSPForContentType(contentType) {
			return
		}

		finalPolicy := w.state.policy
		if w.state.getFrameSrcOrigins != nil {
			for _, origin := range w.state.getFrameSrcOrigins() {
				if origin != "" {
					finalPolicy = addToDirective(finalPolicy, "frame-src", origin)
				}
			}
		}

		nonce, err := w.state.ensureNonce(w.context)
		if err != nil {
			logging.LegacyPrintf("middleware.security_headers", "[SecurityHeaders] %v; using CSP without a nonce", err)
			headers.Set("Content-Security-Policy", strings.ReplaceAll(finalPolicy, httpconfig.NonceTemplate, "'unsafe-inline'"))
			return
		}
		headers.Set("Content-Security-Policy", strings.ReplaceAll(finalPolicy, httpconfig.NonceTemplate, "'nonce-"+nonce+"'"))
	})
}

// shouldApplyCSPForContentType reports whether contentType identifies an HTML
// or SVG document that requires a Content-Security-Policy header.
func shouldApplyCSPForContentType(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "text/html", "application/xhtml+xml", "image/svg+xml":
		return true
	default:
		return false
	}
}

// enhanceCSPPolicy adds configured integration permissions and a script nonce
// placeholder when the policy contains neither that placeholder nor any nonce
// prefix. Directive and source matching is case-sensitive; existing matching
// values stay in the first recognized directive, and literal nonce text is
// retained.
func enhanceCSPPolicy(policy string) string {
	// A policy already containing placeholder or nonce text supplies its own
	// nonce-bearing syntax. Add the script placeholder only when both forms are
	// absent.
	if !strings.Contains(policy, httpconfig.NonceTemplate) && !strings.Contains(policy, "'nonce-") {
		policy = addToDirective(policy, "script-src", httpconfig.NonceTemplate)
	}

	// Custom policies can omit configured integration sources. Add each missing
	// pair so default and supplemented policies advertise the same listed
	// permissions.
	for _, required := range httpconfig.RequiredCSPDirectiveValues {
		if !directiveHasValue(policy, required.Directive, required.Value) {
			policy = addToDirective(policy, required.Directive, required.Value)
		}
	}

	return policy
}

// directiveHasValue reports whether the first exact matching directive contains
// value as a complete whitespace-delimited token. It splits semicolon sections
// and compares case-sensitively; a later repeated directive is not consulted
// after the first match.
func directiveHasValue(policy, directive, value string) bool {
	for rawDirective := range strings.SplitSeq(policy, ";") {
		fields := strings.Fields(strings.TrimSpace(rawDirective))
		if len(fields) == 0 || fields[0] != directive {
			continue
		}
		return slices.Contains(fields[1:], value)
	}
	return false
}

// addToDirective inserts value into the first textual directive followed by a
// space. Callers provide canonical directive names and source tokens; insertion
// neither validates nor deduplicates them. Missing directives gain self and
// value after a terminated default-src section, or at the policy's front.
func addToDirective(policy, directive, value string) string {
	directivePrefix := directive + " "
	idx := strings.Index(policy, directivePrefix)

	if idx == -1 {
		// When no textual directive matches, create its own source list containing
		// self and the requested value. A terminated default-src section supplies an
		// insertion position.
		defaultSrcIdx := strings.Index(policy, "default-src ")
		if defaultSrcIdx != -1 {
			endIdx := strings.Index(policy[defaultSrcIdx:], ";")
			if endIdx != -1 {
				insertPos := defaultSrcIdx + endIdx + 1

				return policy[:insertPos] + " " + directive + " 'self' " + value + ";" + policy[insertPos:]
			}
		}

		return directive + " 'self' " + value + "; " + policy
	}

	endIdx := strings.Index(policy[idx:], ";")

	// An unterminated final directive has no separator before which to insert the
	// source. Append to that final source list so the policy text stays
	// contiguous.
	if endIdx == -1 {
		return policy + " " + value
	}

	insertPos := idx + endIdx
	return policy[:insertPos] + " " + value + policy[insertPos:]
}
