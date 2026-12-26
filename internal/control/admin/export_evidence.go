package admin

import (
	"context"
	"encoding/json"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Read the immutable plan and member evidence at one ledger head. A mounted
// external consumer says nothing about delivery or downstream persistence.
func (s *Server) exportEvidence(ctx context.Context, g TokenGrant, f map[string]any) {
	if s.Store == nil || s.Coordinator == nil {
		return
	}
	group := s.localGroup()
	var snap release.Snapshot
	var plan planv1.Plan
	err := s.Store.Txn(ctx, func(tx store.Txn) error {
		obj, err := tx.Get(ctx, store.Key{Namespace: "_system", Kind: "release_group_state", Name: group})
		if err != nil {
			return err
		}
		var l struct {
			publicationLedger
			Members map[string]release.MemberRecord
		}
		if json.Unmarshal(obj.Payload, &l) != nil || l.ReleaseGroup != group || len(l.CommitRecords) == 0 {
			return errScope
		}
		head := l.CommitRecords[len(l.CommitRecords)-1]
		if head.ReleaseID != l.DesiredReleaseID || head.DesiredRevision != l.DesiredRevision || head.PlanDigest != l.DesiredPlanDigest {
			return errScope
		}
		snap = release.Snapshot{ReleaseGroup: group, CommittedRevision: head.DesiredRevision, CommittedPlanDigest: head.PlanDigest, Members: l.Members}
		plan, err = l.committed(ctx, tx, head)
		return err
	})
	if err != nil || plan.SchemaVersion != planv1.SchemaVersion || plan.PluginContractVersion != planv1.PluginContractVersion {
		return
	}
	scopes, enabled := exportNamespaces(plan, g)
	if len(scopes) == 0 {
		return
	}
	f["releaseGroups"], f["allReleaseGroups"] = []string{group}, false
	f["namespaces"], f["allNamespaces"] = scopes, false
	f["enabled"], f["sourceVersion"] = enabled, "host/observer/v1"
	if !enabled {
		f["reason"] = "export_disabled"
		return
	}
	if applied, known := s.groupConvergence(snap); known {
		f["applied"] = applied
		if applied {
			f["reason"] = "delivery_unknown"
		}
	}
}

func exportNamespaces(p planv1.Plan, g TokenGrant) ([]string, bool) {
	authorized := map[string]bool{}
	entries := map[string]bool{}
	for _, e := range p.EntryMatches {
		ns := normalizedNamespace(e.Namespace)
		if e.EntryID == "" || !g.Allows(PermissionExport, ns, p.ReleaseGroup) {
			continue
		}
		scope := "entry/" + e.EntryID
		if ns != adminv1.DefaultNamespace {
			scope = ns + "/" + scope
		}
		entries[ns+"\x00"+scope] = true
		authorized[ns] = true
	}
	type identity struct{ ns, name, version string }
	pins := map[identity]bool{}
	for _, v := range p.PluginVersions {
		if v.ImplementationID != "" && v.Name != "" && v.Version != "" {
			pins[identity{v.Namespace, v.Name, v.Version}] = true
		}
	}
	visible := map[string]bool{}
	for _, m := range p.Stages {
		ns := m.StageNamespace()
		if m.Category == "observer" && m.Stage == "ConsumeEvents" && m.Carrier == "grpc" && authorized[ns] {
			if m.MountID == "" || m.PluginContractVersion != planv1.PluginContractVersion || !entries[ns+"\x00"+m.Scope] || !pins[identity{ns, m.PluginName, m.PluginVersion}] {
				return nil, false
			}
			visible[ns] = true
		}
	}
	if len(visible) == 0 {
		return enabledNames(authorized), false
	}
	return enabledNames(visible), true
}
