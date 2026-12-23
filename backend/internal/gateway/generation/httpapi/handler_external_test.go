package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	audiohttp "github.com/TokenFlux/TokenRouter/internal/gateway/audio/httpapi"
	generationhttp "github.com/TokenFlux/TokenRouter/internal/gateway/generation/httpapi"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	inferencehttp "github.com/TokenFlux/TokenRouter/internal/gateway/inference/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// handler_external_test.go checks real admission order before dispatch.

// unreadableMediaBody counts body reads and returns a fixed admission-test
// failure.
type unreadableMediaBody struct {
	reads int // observed request body reads
}

// Read counts unexpected admission body access and returns a fixed error.
func (b *unreadableMediaBody) Read([]byte) (int, error) {
	b.reads++
	return 0, errors.New("must not read")
}

// Close finishes the counter-only media body without another error.
func (b *unreadableMediaBody) Close() error { return nil }

// mediaHTTPContext creates a request and Gin recorder for the supplied media
// route. Returned storage belongs to that test invocation, allowing callers
// to replace the body and inspect the resulting response.
func mediaHTTPContext(method, path string, body io.Reader) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, path, body)
	return c, rec
}

// TestMediaHTTPAuthenticationAndPlatformChecksDoNotReadBody invokes
// unauthenticated Images, Embeddings, AlphaSearch and Voice entry. Each
// expected authentication or unsupported response arrives before any read of
// the failing request body.
func TestMediaHTTPAuthenticationAndPlatformChecksDoNotReadBody(t *testing.T) {
	for _, kind := range []string{"images", "embeddings", "alpha", "voice"} {
		t.Run(kind, func(t *testing.T) {
			body := &unreadableMediaBody{}
			c, rec := mediaHTTPContext(http.MethodPost, "/v1/test", nil)
			c.Request.Body = body
			switch kind {
			case "images":
				(&generationhttp.Handler{}).Images(c)
			case "embeddings":
				(&inferencehttp.Handler{}).Embeddings(c)
			case "alpha":
				(&inferencehttp.Handler{}).AlphaSearch(c)
			case "voice":
				(&audiohttp.Handler{}).GrokVoice(c, "tts")
			}
			expected := 401
			if kind == "voice" {
				expected = 404
			}
			require.Equal(t, expected, rec.Code)
			require.Zero(t, body.reads)
		})
	}
}

// TestImagesHTTPValidatesMappedModelBeforeFeatureDenial supplies an image
// alias with a group mapping while image permission is absent. The recorded
// call order plans routing before presenting feature denial.
func TestImagesHTTPValidatesMappedModelBeforeFeatureDenial(t *testing.T) {
	c, rec := mediaHTTPContext(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"alias","prompt":"cat"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	h := admittedGeneration(c)
	var steps []string
	h.PlanRoute = func(_ context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
		require.EqualValues(t, 2, key.ID)
		require.Equal(t, "alias", model)
		require.False(t, gatewayhttp.HasOpsClientBusinessLimited(c))
		steps = append(steps, "auth", "plan")
		return routing.Plan(routing.PlanInput{RequestedModel: model, GroupMapping: routing.GroupMappingResult{Mapped: true, MappedModel: "gpt-image-2"}})
	}
	h.Images(c)
	if gatewayhttp.HasOpsClientBusinessLimited(c) {
		steps = append(steps, "denied")
	}
	require.Equal(t, 403, rec.Code)
	require.Equal(t, []string{"auth", "plan", "denied"}, steps)
}

// TestGrokVideoLookupSkipsBodyAndRequiresTaskID invokes video status with a
// missing task identifier and unreadable body. The entry returns its
// required-ID error and records zero body reads.
func TestGrokVideoLookupSkipsBodyAndRequiresTaskID(t *testing.T) {
	body := &unreadableMediaBody{}
	c, rec := mediaHTTPContext(http.MethodGet, "/v1/videos/", nil)
	c.Request.Body = body
	admittedGeneration(c).GrokMedia(c, "video_status", "")
	require.Equal(t, 400, rec.Code)
	require.Contains(t, rec.Body.String(), "request_id is required")
	require.Zero(t, body.reads)
}

// TestVideoHTTPRejectsUnpersistableResolution submits oversized and control-bearing
// labels to the creation endpoint. Both fail with a client error before routing
// or funding can start work that would later fail usage persistence.
func TestVideoHTTPRejectsUnpersistableResolution(t *testing.T) {
	for _, resolution := range []string{strings.Repeat("a", 51), "a\x00b"} {
		encoded, err := json.Marshal(resolution)
		require.NoError(t, err)
		var steps []string
		c, rec := mediaHTTPContext(http.MethodPost, "/v1/videos/generations", strings.NewReader(fmt.Sprintf(`{"model":"custom-video","resolution":%s}`, encoded)))
		c.Request.Header.Set("Content-Type", "application/json")
		h := admittedGeneration(c)
		h.PlanRoute = func(context.Context, *apikey.APIKey, string) routing.RoutePlan {
			steps = append(steps, "plan")
			return routing.RoutePlan{}
		}
		h.GrokMedia(c, "videos_generations", "")
		require.Equal(t, 400, rec.Code)
		require.Contains(t, rec.Body.String(), "video resolution")
		require.NotContains(t, steps, "plan")
	}
}

func admittedGeneration(c *gin.Context) *generationhttp.Handler {
	c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{ID: 2, Group: &routing.Group{}})
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 1, Concurrency: 1})
	return &generationhttp.Handler{Operation: attemptsupport.Operation{Dependencies: gatewayhttp.OpenAIDependencies{Handler: true, Keys: true, Funding: true, Concurrency: true, Gateway: true}}}
}
