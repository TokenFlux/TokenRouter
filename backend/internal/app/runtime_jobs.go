package app

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// runtime_jobs.go registers creative worker and Kimi, Zhipu, and DeepSeek
// monitoring lifecycle hooks. These services start at lifecycle order 980.
// Their common stop level is 20, so the manager invokes those stops
// concurrently after earlier request barriers; each service owns its draining
// behavior.

// jobsRuntimeReady marks registration of task-worker and upstream usage monitoring
// lifecycle hooks.
type jobsRuntimeReady struct{}

// provideJobsRuntime registers creative worker and upstream usage monitoring
// hooks before manager startup or shutdown. Hooks remain registered when a
// service is nil; their callbacks skip that service call. StopContext errors
// are returned from their hooks, and services at this shared stop level may
// drain concurrently.
func provideJobsRuntime(
	creativeWorker *creative.CreativeWorkerRuntime,
	usageMonitor *provider.UsageMonitor,
	manager *lifecycle.Manager,
) *jobsRuntimeReady {
	manager.Register(lifecycle.Hook{Name: "CreativeWorkerRuntime", StartOrder: 980, StopOrder: shutdownStageProducers, Start: func(ctx context.Context) error {
		if creativeWorker != nil {
			creativeWorker.Start()
		}
		return nil
	}, Stop: func(ctx context.Context) error {
		if creativeWorker != nil {
			return creativeWorker.StopContext(ctx)
		}
		return nil
	}})

	manager.Register(lifecycle.Hook{Name: "UsageMonitor", StartOrder: 980, StopOrder: shutdownStageProducers, Start: func(ctx context.Context) error {
		if usageMonitor != nil {
			return usageMonitor.StartContext(ctx)
		}
		return nil
	}, Stop: func(ctx context.Context) error {
		if usageMonitor != nil {
			return usageMonitor.StopContext(ctx)
		}
		return nil
	}})
	return &jobsRuntimeReady{}
}
