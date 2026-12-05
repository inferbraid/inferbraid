// Package capabilities describes external stages wired into the live gateway.
package capabilities

import (
	"slices"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const GRPCContract = "inferbraid.plugin.v1"

// ExternalStage reports the carrier/stage combinations enabled by the gateway.
// The SDK's carrier matrix also includes stages available outside live releases.
func ExternalStage(runtime plugin.Runtime, category plugin.Category, stage string) bool {
	if runtime != plugin.RuntimeGRPC || !plugin.CarrierSupportsStage(runtime, category, stage) {
		return false
	}
	switch category {
	case plugin.CategoryL1:
		return stage == plugin.StageMatch || stage == plugin.StageFilter
	case plugin.CategoryL2:
		return stage == plugin.StageFilter || stage == plugin.StageScore
	default:
		return false
	}
}

// ExternalManifest admits only the public transport and stages that require
// no additional host privileges. Other registrations remain test/SDK only.
func ExternalManifest(m plugin.Manifest) bool {
	if m.ContractVersion != GRPCContract || m.ImplementationID == "" || len(m.Stages) == 0 ||
		len(m.RequiredCapabilities) != 0 || len(m.Permissions) != 0 {
		return false
	}
	return !slices.ContainsFunc(m.Stages, func(stage string) bool {
		return !ExternalStage(m.Runtime, m.Category, stage)
	})
}
