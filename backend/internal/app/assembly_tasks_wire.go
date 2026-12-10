//go:build wireinject

package app

import (
	"github.com/google/wire"
)

// assembly_tasks_wire.go registers creative task services, workers, HTTP
// handlers, and activity tracking with Wire. Creative handlers participate in
// task activity tracking so shutdown can wait for submissions and queries
// before workers and shared storage close.

// tasksAssemblyProviders supplies creative HTTP, worker, activity, and
// runtime-settings constructors for the application.
var tasksAssemblyProviders = wire.NewSet(
	provideTaskActivity,
	provideCreativePublic,
	provideCreativeWorkerRuntime,
	provideCreativeHTTP,
	provideCreativeRuntimeSettings,
	provideCreativeSettingsHTTP,
)
