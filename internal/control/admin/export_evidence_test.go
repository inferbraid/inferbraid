package admin

import (
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

func TestExportNamespaces(t *testing.T) {
	g := TokenGrant{Subject: "viewer", Permissions: map[string]bool{PermissionExport: true}, ReleaseGroups: map[string]bool{"blue": true}}
	p := planv1.Plan{ReleaseGroup: "blue", EntryMatches: []planv1.EntryMatch{{Namespace: "default", EntryID: "chat"}}, PluginVersions: []planv1.PinnedPluginVersion{{Namespace: "default", Name: "sink", Version: "v1", ImplementationID: "pin"}}}
	check := func(scopes int, enabled bool) {
		t.Helper()
		if got, on := exportNamespaces(p, g); len(got) != scopes || on != enabled {
			t.Fatalf("scopes %v enabled %v", got, on)
		}
	}
	check(1, false)
	p.Stages = []planv1.Stage{{Category: "observer", Stage: "ConsumeEvents", Carrier: "builtin", Scope: "entry/chat", MountID: "mount", PluginName: "sink", PluginVersion: "v1", PluginContractVersion: planv1.PluginContractVersion}}
	check(1, false)
	p.Stages[0].Carrier = "grpc"
	check(1, true)
	p.Stages[0].PluginVersion = "v2"
	check(0, false)
	p.Stages[0].PluginVersion = "v1"
	p.Stages[0].Scope = "entry/other"
	check(0, false)
	p.Stages[0].Scope = "entry/chat"
	p.ReleaseGroup = "red"
	check(0, false)
}
