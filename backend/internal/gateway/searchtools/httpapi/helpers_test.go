package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/searchtools"
	"github.com/TokenFlux/TokenRouter/internal/search/contract"
)

// helpers_test.go records admission and completion order for standalone search.

// searchHTTPStub records standalone-search phases and enforces completion
// before provider cleanup.
type searchHTTPStub struct {
	calls         []string           // ordered standalone search phases
	authenticated bool               // configured authentication eligibility result
	platform      string             // configured group platform label
	billing       *SearchHTTPFailure // configured funding failure pointer
	moderation    *SearchHTTPFailure // configured moderation failure pointer
	isX           bool               // observed X search intent
	released      bool               // provider release callback observed
	completed     bool               // completion snapshot callback observed
}

// DefaultModel records model selection and returns the fixed Grok fixture
// model.
func (s *searchHTTPStub) DefaultModel() string {
	s.calls = append(s.calls, "model")
	return "grok-test"
}

// NormalizeMaxResults chooses five for nonpositive fixture limits and caps
// positive limits at twenty. Other values pass through, allowing search HTTP
// tests to assert default and capped query size independently of execution.
func (s *searchHTTPStub) NormalizeMaxResults(n int) int {
	if n <= 0 {
		return 5
	}
	// Cap the fixture result count to exercise request limit normalization.
	if n > 20 {
		return 20
	}
	return n
}

// Access records fixture authentication and returns configured platform with a
// present group. The returned group ID has fresh storage; its authenticated
// flag remains configured separately so denied scenarios can retain the same
// metadata.
func (s *searchHTTPStub) Access(*gin.Context) (SearchAccess, bool) {
	s.calls = append(s.calls, "access")
	id := int64(1)
	return SearchAccess{GroupPresent: true, Platform: s.platform, GroupID: &id}, s.authenticated
}

// Billing records fixture admission order and returns the retained funding
// failure pointer. Nil admits this fixture request; tests keep a configured
// failure stable while the handler reads its status and retry metadata.
func (s *searchHTTPStub) Billing(*gin.Context) *SearchHTTPFailure {
	s.calls = append(s.calls, "billing")
	return s.billing
}

// Moderate records fixture moderation order and returns the retained failure
// pointer. Nil permits this fixture request; tests keep a configured failure
// stable while the handler interprets it and presents its local error.
func (s *searchHTTPStub) Moderate(*gin.Context, string, []byte) *SearchHTTPFailure {
	s.calls = append(s.calls, "moderation")
	return s.moderation
}

// Run records standalone execution setup and retains whether this request uses
// X search. It returns the same mutable fixture; tests use serial request state
// and finish execution before inspecting or changing phase and cleanup flags.
func (s *searchHTTPStub) Run(_ *gin.Context, _ int64, isX bool) SearchHTTPRun {
	s.calls = append(s.calls, "run")
	s.isX = isX
	return s
}

// ConcurrencyError writes the supplied fixture error text with HTTP status 429.
func (s *searchHTTPStub) ConcurrencyError(c *gin.Context, err error) {
	c.JSON(429, gin.H{"message": err.Error()})
}

// Select records fixture provider selection and returns acquired provider
// identity seven.
func (s *searchHTTPStub) Select(context.Context, string, map[int64]struct{}) (searchtools.Selection, bool, error) {
	s.calls = append(s.calls, "select")
	return searchtools.Selection{ProviderID: 7}, true, nil
}

// Acquire returns a callback marking fixture provider release and recording its
// order. It reports successful admission with no wait, so tests invoke the
// returned cleanup after completion has captured execution evidence.
func (s *searchHTTPStub) Acquire(context.Context, searchtools.Selection) (func(), bool, error) {
	return func() { s.released = true; s.calls = append(s.calls, "release") }, true, nil
}

// Execute returns the supplied query with one fixed fixture result and the
// grok-native provider label.
func (s *searchHTTPStub) Execute(_ context.Context, _ int64, request searchtools.StandaloneRequest, _ string, _ int) (*contract.SearchResponse, string, error) {
	return &contract.SearchResponse{Query: request.Query, Results: []contract.SearchResult{{URL: "https://source.test", Title: "source", Snippet: "snippet"}}}, "grok-native", nil
}

// CanSwitch disables provider failover for every fixture standalone-search
// error.
func (s *searchHTTPStub) CanSwitch(error) bool { return false }

// Complete records successful fixture completion before provider release. It
// panics when release already occurred, making snapshot ordering visible to
// tests instead of accepting completion after the selected provider resource is
// gone.
func (s *searchHTTPStub) Complete(_ *gin.Context, _ searchtools.StandaloneRequest, _ searchtools.StandaloneResult, _ bool) {
	// Reject completion after provider release because this fixture checks
	// snapshot capture while selected execution evidence remains held by
	// the owning request flow.
	if s.released {
		panic("provider released before completion snapshot")
	}
	s.completed = true
	s.calls = append(s.calls, "complete")
}

// searchContext constructs a JSON standalone-search request and its response
// recorder.
func searchContext(body string) (*gin.Context, *httptest.ResponseRecorder) {
	r := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(r)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/web_search", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, r
}
