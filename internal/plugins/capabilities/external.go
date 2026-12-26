// Package capabilities describes the features and stages wired into live Core.
package capabilities

import (
	"fmt"
	"slices"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// MountScope comes from the compiler or the validated plan, never plugin input.
type MountScope struct {
	Resource     string
	MountID      string
	Namespace    string
	ReleaseGroup string
	Stage        string
}

const GRPCContract = "inferbraid.plugin.v1"

// GRPCHostCapabilities reports what the live Protobuf/UDS carrier grants to
// its plugins. The decision RPCs expose scoped inputs, not Core host services.
// Standalone fixture carriers do not use this live policy.
func GRPCHostCapabilities() plugin.CapabilitySet { return nil }

func CheckGRPCPrivileges(required, permissions []string) error {
	if len(permissions) != 0 {
		return fmt.Errorf("live gRPC stages do not grant plugin permissions")
	}
	_, err := (plugin.Manifest{RequiredCapabilities: required}).CheckCapabilities(GRPCHostCapabilities())
	return err
}

// ExternalStage reports the carrier/stage combinations enabled by the gateway.
// The SDK's carrier matrix also includes stages available outside live releases.
//
// Live external gRPC mounts are limited to a narrow, privilege-free projection:
//
//	PluginInfo Describe/ValidateConfig (required of every external plugin)
//	L1        RequestAdmit, Match, Filter, Select
//	L2        Filter, Score, Pick (Pick is fail-closed)
//	Observer  ConsumeEvents (asynchronous, bounded, best-effort)
//
// Every stage receives only its named input view (see sdk/go/plugin). Plugins
// get no host services, no raw bodies/credentials, and no arbitrary attrs;
// required capabilities and permissions must be empty. Defaults are fail-closed
// at the host, bounded by the carrier's deadline/limit config, and pinned to
// the version warmed at Prepare time.
func ExternalStage(runtime plugin.Runtime, category plugin.Category, stage string) bool {
	if runtime != plugin.RuntimeGRPC || !plugin.CarrierSupportsStage(runtime, category, stage) {
		return false
	}
	switch category {
	case plugin.CategoryL1:
		return stage == plugin.StageRequestAdmit || stage == plugin.StageMatch || stage == plugin.StageFilter || stage == plugin.StageSelect
	case plugin.CategoryL2:
		return stage == plugin.StageFilter || stage == plugin.StageScore || stage == plugin.StagePick
	case plugin.CategoryObserver:
		return stage == plugin.StageConsumeEvents
	default:
		return false
	}
}

// ExternalManifest admits only the public transport and stages that require
// no additional host privileges. Other registrations remain test/SDK only.
func ExternalManifest(m plugin.Manifest) bool {
	if m.ContractVersion != GRPCContract || m.ImplementationID == "" || len(m.Stages) == 0 ||
		CheckGRPCPrivileges(m.RequiredCapabilities, m.Permissions) != nil {
		return false
	}
	return !slices.ContainsFunc(m.Stages, func(stage string) bool {
		return !ExternalStage(m.Runtime, m.Category, stage)
	})
}
