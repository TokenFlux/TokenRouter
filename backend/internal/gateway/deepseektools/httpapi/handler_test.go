package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// handler_test.go verifies upload budgets and moderation before scheduling.

type searchBlocker struct {
	gatewayhttp.ModerationPort
	input   moderation.ContentModerationCheckInput
	content moderation.ContentModerationInput
}

func (b *searchBlocker) Check(_ context.Context, input moderation.ContentModerationCheckInput) (*moderation.Decision, error) {
	b.input = input
	if input.Extract != nil {
		b.content = input.Extract()
	}
	return &moderation.Decision{Blocked: true, StatusCode: http.StatusBadRequest, Message: "blocked search"}, nil
}

func TestToolUploadLimit(t *testing.T) {
	require.EqualValues(t, 48<<20, toolUploadLimit(deepseek.ToolSearch))
	require.EqualValues(t, 104<<20, toolUploadLimit(deepseek.ToolOCR))
	require.EqualValues(t, 104<<20, toolUploadLimit(deepseek.ToolASR))
	require.Zero(t, toolUploadLimit(deepseek.ToolTTS))
	require.Zero(t, toolUploadLimit(deepseek.ToolFetch))
}

func runSearchAdmission(body string) (*httptest.ResponseRecorder, *searchBlocker) {
	blocker := &searchBlocker{}
	h := Handler{Operation: gatewayhttp.Operation{
		Dependencies: gatewayhttp.OpenAIDependencies{Handler: true, Gateway: true, Funding: true, Keys: true, Concurrency: true},
		Resources:    &gatewayhttp.AttemptResources{Moderation: blocker},
		AcquireUser:  func(*gin.Context, int64, int, bool, *bool, *zap.Logger) (func(), bool) { return nil, true },
		CheckFunding: func(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error { return nil },
	}}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	group := apikey.KeyGroupFromAuthSnapshot(&apikey.APIKeyAuthGroupSnapshot{ID: 7})
	c.Set(keyhttp.ContextKeyAPIKey, &apikey.APIKey{ID: 42, Group: group})
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 13})
	c.Request = httptest.NewRequest(http.MethodPost, "/tools/search", strings.NewReader(body))
	h.DeepSeekSearch(c)
	return rec, blocker
}

func TestDeepSeekSearchRejectsAmbiguousFieldsBeforeModeration(t *testing.T) {
	for _, body := range []string{
		`{"type":"image_to_image","image":{"url":"https://example.org/a","URL":"https://example.org/b"}}`,
		`{"type":"image_to_image","image":{"url":"https://example.org/a","region":{"x_min":0.1,"X_MIN":0.2}}}`,
	} {
		rec, blocker := runSearchAdmission(body)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "JSON key")
		require.Empty(t, blocker.input.Model)
	}
}

func TestDeepSeekSearchModeratesImageWithoutQuery(t *testing.T) {
	rec, blocker := runSearchAdmission(`{"type":"image_to_image","image":{"url":"https://example.org/photo"}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "blocked search")
	require.Equal(t, "deepseek-search", blocker.input.Model)
	require.Equal(t, "deepseek_search", blocker.input.Protocol)
	require.NotNil(t, blocker.input.Extract)
	require.Empty(t, blocker.content.Text)
	require.Equal(t, []string{"https://example.org/photo"}, blocker.content.Images)
}

func TestDeepSeekSearchModeratesInlineImage(t *testing.T) {
	const encoded = "UklGRhwAAABXRUJQVlA4TA8AAAAvCcADAAdQxIj+ByKi/wEA"
	rec, blocker := runSearchAdmission(`{"type":"image_to_image","query":"blue","image":{"base64":"` + encoded + `"}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "blocked search")
	require.Equal(t, "blue", blocker.content.Text)
	require.Equal(t, []string{"data:image/webp;base64," + encoded}, blocker.content.Images)
}
