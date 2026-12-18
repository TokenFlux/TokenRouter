package mediaentry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
)

// TestClaimedVideoSurvivesQueueOverflow blocks the sole worker and fills its queue before submitting both kinds of paid media.
func TestClaimedVideoSurvivesQueueOverflow(t *testing.T) {
	pool := completion.NewUsageRecordWorkerPoolWithOptions(completion.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 1, TaskTimeout: time.Second, OverflowPolicy: "drop"})
	pool.Start()
	h := New(Bindings{Common: attemptsupport.Bindings{Support: &attemptsupport.Support{Submission: httpapi.NewCompletionSubmission(pool, true)}}})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/example", nil)
	block, release := make(chan struct{}), make(chan struct{})
	pool.Submit(func(context.Context) { close(block); <-release })
	<-block
	pool.Submit(func(context.Context) {})
	var video, image atomic.Bool
	h.submitOpenAIUsageRecordTask(c, &execution.Observation{RequestID: "grok-video:example", VideoResult: execution.VideoResult{VideoCount: 1}}, func(context.Context) { video.Store(true) })
	h.submitOpenAIUsageRecordTask(c, &execution.Observation{ImageResult: execution.ImageResult{ImageCount: 1}}, func(context.Context) { image.Store(true) })
	close(release)
	pool.Stop()
	if !image.Load() {
		t.Error("paid image completion was dropped")
	}
	if !video.Load() {
		t.Error("claimed video completion was dropped")
	}
}
