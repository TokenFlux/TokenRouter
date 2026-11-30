package httpapi

import (
	"bytes"
	"compress/gzip"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
)

// SystemOne composite-prefix failures use the decision endpoint's model error
// envelope, including its machine-readable code. Endpoint matching accepts a
// trailing slash while keeping unrelated SystemOne-like paths out of that response choice.

// TestSystemOneCompositeErrorUsesDecisionEndpoint exercises the decision path
// with and without a trailing slash. Both requests must abort with a model
// parameter error and the composite-prefix-required code, while other paths
// retain their own endpoint classification.
func TestSystemOneCompositeErrorUsesDecisionEndpoint(t *testing.T) {
	for _, path := range []string{EndpointSystemOne, EndpointSystemOne + "/"} {
		require.True(t, IsSystemOneEndpoint(path))
		require.False(t, IsOpenAICompositeEndpoint(path))
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, path, nil)
		AbortCompositeKeyError(c, apikey.ErrCompositeKeyPrefixRequired)
		require.True(t, c.IsAborted())
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), `"code":"COMPOSITE_KEY_MODEL_PREFIX_REQUIRED"`)
		require.Contains(t, rec.Body.String(), `"param":"model"`)
	}
	require.False(t, IsSystemOneEndpoint("/v1/chat/completions"))
	require.False(t, IsSystemOneEndpoint("/other/systemone"))
	require.True(t, IsOpenAICompositeEndpoint("/v1/chat/completions"))
}

// TestSystemOneModelExtractionDefersQuestionValidation preserves admission's
// missing-model error while reading routing identity from incomplete questions.
// The SystemOne endpoint owns full question validation after key selection.
func TestSystemOneModelExtractionDefersQuestionValidation(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, EndpointSystemOne, strings.NewReader(`{"model":"GPT/alias","questions":{}}`))
	model, err := CompositeModelFromRequest(request)
	require.NoError(t, err)
	require.Equal(t, "GPT/alias", model)
	request = httptest.NewRequest(http.MethodPost, EndpointSystemOne, strings.NewReader(`{"state":"test"}`))
	_, err = CompositeModelFromRequest(request)
	require.ErrorIs(t, err, apikey.ErrCompositeKeyPrefixRequired)
}

// TestCompositeModelFromRequestRejectsAmbiguousJSONAndMultipartWithBadRequest
// sends duplicate JSON model keys and duplicate or uppercase multipart model
// parts. Composite model extraction must return bad-request errors that
// AbortCompositeKeyError maps to HTTP 400 instead of 500.
func TestCompositeModelFromRequestRejectsAmbiguousJSONAndMultipartWithBadRequest(t *testing.T) {
	for _, raw := range []string{
		`{"model":"GroupA/cheap","model":"GroupB/expensive"}`,
		`{"model":"GroupA/cheap","Model":"GroupB/expensive"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		_, err := CompositeModelFromRequest(req)
		require.Error(t, err, raw)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = req
		AbortCompositeKeyError(c, err)
		require.Equal(t, http.StatusBadRequest, rec.Code, raw)
	}

	for _, fields := range [][][2]string{
		{{"model", "GroupA/cheap"}, {"model", "GroupB/expensive"}},
		{{"Model", "GroupA/cheap"}},
	} {
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		for _, field := range fields {
			require.NoError(t, writer.WriteField(field[0], field[1]))
		}
		require.NoError(t, writer.Close())

		req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", &buf)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		_, err := CompositeModelFromRequest(req)
		require.Error(t, err)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = req
		AbortCompositeKeyError(c, err)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	}
}

// TestReadAndRestoreRequestBodyReusesImmutableBufferAcrossStages verifies that
// repeated composite and lenient reads reuse the decoded backing slice, clear
// Content-Encoding after gzip decompression, handle partial reads, and reject
// raw control bytes during composite inspection before lenient normalization.
func TestReadAndRestoreRequestBodyReusesImmutableBufferAcrossStages(t *testing.T) {
	raw := []byte(`{"model":"GroupA/gpt-5","input":"hello"}`)
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, err := gz.Write(raw)
	require.NoError(t, err)
	require.NoError(t, gz.Close())

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(gzBuf.Bytes()))
	req.Header.Set("Content-Encoding", "gzip")

	first, err := ReadAndRestoreRequestBody(req)
	require.NoError(t, err)
	require.Equal(t, raw, first)
	require.Empty(t, req.Header.Get("Content-Encoding"))
	require.Equal(t, int64(len(raw)), req.ContentLength)

	for range 5 {
		again, readErr := ReadAndRestoreRequestBody(req)
		require.NoError(t, readErr)
		require.Same(t, &first[0], &again[0])
	}

	lenient, err := ReadLenientJSONRequestBodyWithPrealloc(req, 1<<20)
	require.NoError(t, err)
	require.Same(t, &first[0], &lenient[0])
	leftover, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Empty(t, leftover)

	SetRequestBody(req, raw)
	prefix := make([]byte, 8)
	_, err = io.ReadFull(req.Body, prefix)
	require.NoError(t, err)
	remaining, err := ReadLenientJSONRequestBodyWithPrealloc(req, 1<<20)
	require.NoError(t, err)
	require.Equal(t, raw[8:], remaining)

	controlReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader("{\"model\":\"GroupA/gpt-5\",\"input\":\"raw\nnewline\"}"))
	_, err = CompositeModelFromRequest(controlReq)
	require.Error(t, err)

	// Fast-path reread must exhaust any retained prior Body handle, install an
	// independent cursor at offset zero, and restore a deleted Content-Length header.
	SetRequestBody(req, []byte("abc"))
	oldBody := req.Body
	req.Header.Del("Content-Length")
	restored, err := ReadAndRestoreRequestBody(req)
	require.NoError(t, err)
	require.Equal(t, []byte("abc"), restored)
	require.Equal(t, int64(3), req.ContentLength)
	require.Equal(t, "3", req.Header.Get("Content-Length"))
	oldRemaining, err := io.ReadAll(oldBody)
	require.NoError(t, err)
	require.Empty(t, oldRemaining)
	freshRemaining, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, []byte("abc"), freshRemaining)

	// Nil slices installed via SetRequestBody must read back as non-nil empty slices.
	SetRequestBody(req, nil)
	emptyRestored, err := ReadAndRestoreRequestBody(req)
	require.NoError(t, err)
	require.NotNil(t, emptyRestored)
	require.Empty(t, emptyRestored)
	SetRequestBody(req, nil)
	emptyPrealloc, err := ReadRequestBodyWithPrealloc(req)
	require.NoError(t, err)
	require.NotNil(t, emptyPrealloc)
	require.Empty(t, emptyPrealloc)
}

// BenchmarkReadAndRestoreRequestBodySixReads1MB measures five composite/key
// redirect body inspections followed by the handler's lenient JSON read on a
// 1 MiB request payload after initial wire buffering.
func BenchmarkReadAndRestoreRequestBodySixReads1MB(b *testing.B) {
	payload := []byte(`{"model":"GroupA/gpt-5","input":"` + strings.Repeat("x", 1<<20) + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	SetRequestBody(req, payload)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		SetRequestBody(req, payload)
		for range 5 {
			got, err := ReadAndRestoreRequestBody(req)
			if err != nil || len(got) != len(payload) {
				b.Fatalf("ReadAndRestoreRequestBody() = %d, %v", len(got), err)
			}
		}
		got, err := ReadLenientJSONRequestBodyWithPrealloc(req, 2<<20)
		if err != nil || len(got) != len(payload) {
			b.Fatalf("ReadLenientJSONRequestBodyWithPrealloc() = %d, %v", len(got), err)
		}
	}
}

// BenchmarkCompositeAndRedirectMultiVersionBody1MB measures admission across
// composite prefix removal, API-key model redirect rewriting, and lenient
// handler reading when each rewrite produces a new 1 MiB slice on the same memo.
func BenchmarkCompositeAndRedirectMultiVersionBody1MB(b *testing.B) {
	initial := []byte(`{"model":"GroupA/alias-model","input":"` + strings.Repeat("x", 1<<20) + `"}`)
	groupID := int64(10)
	key := &apikey.APIKey{
		IsComposite: true,
		CompositeGroups: []apikey.APIKeyCompositeGroup{
			{GroupID: groupID, Prefix: "GroupA", NormalizedPrefix: "groupa"},
		},
		ModelMapping: map[string]string{
			"alias-model": "gpt-5",
		},
	}
	b.SetBytes(int64(len(initial)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		ensureRequestValidationMemo(c)
		SetRequestBody(c.Request, initial)

		origModel, err := CompositeModelFromRequest(c.Request)
		if err != nil {
			b.Fatal(err)
		}
		binding, actualModel, err := key.ResolveCompositeModel(origModel)
		if err != nil {
			b.Fatal(err)
		}
		if err := RewriteCompositeAdditionalModels(c.Request, key, binding); err != nil {
			b.Fatal(err)
		}
		if err := RewriteCompositeRequestModel(c.Request, actualModel); err != nil {
			b.Fatal(err)
		}
		ApplyAPIKeyModelRedirect(c, key)
		finalBody, err := ReadLenientJSONRequestBodyWithPrealloc(c.Request, 2<<20)
		if err != nil || len(finalBody) == 0 {
			b.Fatalf("ReadLenientJSONRequestBodyWithPrealloc() = %d, %v", len(finalBody), err)
		}
	}
}
