package capabilities_test

import (
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// TestExternalStageDocumentsLiveProjection locks the stages exposed to live
// external gRPC mounts. Reserved RPCs stay closed until their host call sites
// and negative tests are wired.
func TestExternalStageDocumentsLiveProjection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		category plugin.Category
		stage    string
		want     bool
	}{
		{plugin.CategoryL1, plugin.StageRequestAdmit, true},
		{plugin.CategoryL1, plugin.StageMatch, true},
		{plugin.CategoryL1, plugin.StageFilter, true},
		{plugin.CategoryL2, plugin.StageFilter, true},
		{plugin.CategoryL2, plugin.StageScore, true},
		{plugin.CategoryL2, plugin.StagePick, true},
		{plugin.CategoryObserver, plugin.StageConsumeEvents, true},
		// Still reserved in the live external carrier.
		{plugin.CategoryL1, plugin.StageSelect, false},
		{plugin.CategoryL1, plugin.StageAdmit, false},
		{plugin.CategoryL1, plugin.StageFailover, false},
		{plugin.CategoryAuth, plugin.StageAuthenticate, false},
		{plugin.CategoryL2, plugin.StagePostSchedule, false},
		{plugin.CategoryTransform, plugin.StagePreRoute, false},
		{plugin.CategoryMetricsCollector, plugin.StageCollectSignals, false},
	} {
		got := capabilities.ExternalStage(plugin.RuntimeGRPC, tc.category, tc.stage)
		if got != tc.want {
			t.Errorf("ExternalStage(grpc, %s, %s) = %t, want %t", tc.category, tc.stage, got, tc.want)
		}
		if capabilities.ExternalStage(plugin.RuntimeBuiltin, tc.category, tc.stage) {
			t.Errorf("ExternalStage(builtin, %s, %s) must stay false", tc.category, tc.stage)
		}
	}
}

func TestExternalManifestRejectsPrivilegedObserversAndAdmittors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		m    plugin.Manifest
		want bool
	}{
		{
			name: "request admit",
			m: plugin.Manifest{
				Name: "rpm", Version: "v1", Category: plugin.CategoryL1, Runtime: plugin.RuntimeGRPC,
				Stages: []string{plugin.StageRequestAdmit}, ContractVersion: capabilities.GRPCContract,
				ImplementationID: "test/rpm/1",
			},
			want: true,
		},
		{
			name: "observer",
			m: plugin.Manifest{
				Name: "usage", Version: "v1", Category: plugin.CategoryObserver, Runtime: plugin.RuntimeGRPC,
				Stages: []string{plugin.StageConsumeEvents}, ContractVersion: capabilities.GRPCContract,
				ImplementationID: "test/usage/1",
			},
			want: true,
		},
		{
			name: "observer with permission",
			m: plugin.Manifest{
				Name: "usage", Version: "v1", Category: plugin.CategoryObserver, Runtime: plugin.RuntimeGRPC,
				Stages: []string{plugin.StageConsumeEvents}, ContractVersion: capabilities.GRPCContract,
				ImplementationID: "test/usage/1", Permissions: []string{"raw_body"},
			},
			want: false,
		},
		{
			name: "request admit with capability claim",
			m: plugin.Manifest{
				Name: "rpm", Version: "v1", Category: plugin.CategoryL1, Runtime: plugin.RuntimeGRPC,
				Stages: []string{plugin.StageRequestAdmit}, ContractVersion: capabilities.GRPCContract,
				ImplementationID: "test/rpm/1", RequiredCapabilities: []string{"redis.client"},
			},
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := capabilities.ExternalManifest(tc.m); got != tc.want {
				t.Fatalf("ExternalManifest = %t, want %t", got, tc.want)
			}
		})
	}
}
