package provider

import (
	"github.com/TokenFlux/TokenRouter/internal/gateway"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// runtime_readers.go binds application-owned model, gateway and provider
// policy services used by multiple exchange adapters. Each consumer reads
// current settings at its decision point.

// RuntimeReaders retains live reader identities without caching their values.
type RuntimeReaders struct {
	Attributes *routing.ModelAttributeService // model rules for the selected route
	Gateway    *gateway.RuntimeSettings       // forwarding and client identity policy
	Provider   *provider.RuntimeSettings      // provider-specific health and cooldown policy
}
