package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	planholder "github.com/inferbraid/inferbraid/internal/dataplane/plan"
	dpsync "github.com/inferbraid/inferbraid/internal/dataplane/sync"
)

func TestScopedGroupConvergence(t *testing.T) {
	for _, mode := range []string{"merged", "cp"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlite.Open(t.TempDir() + "/status.db")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close(ctx) }()
			const group = "blue"
			const path = "/admin/v1/release-groups/blue/status"
			c, err := release.OpenCoordinator(ctx, group, st, []string{"sync/v1"})
			if err != nil {
				t.Fatal(err)
			}
			s := admin.New(st, nil)
			s.Coordinator = c
			s.Tokens["reader"] = admin.TokenGrant{Subject: "reader", Namespaces: map[string]bool{"demo": true}, ReleaseGroups: map[string]bool{group: true}, Permissions: map[string]bool{api.PermissionStatusRead: true}}
			cp := &controlPlaneRuntime{store: st, group: group, adminToken: "root", sessions: map[string]*remoteSession{}}
			var holder planholder.Holder
			dp, err := dpsync.NewClient(dpsync.Config{Holder: &holder, InstanceID: mergedInstanceID, Capabilities: []string{splitIngressCapability}, SyncVersions: []string{"sync/v1"}, PlanVersions: []string{planv1.SchemaVersion}})
			if err != nil {
				t.Fatal(err)
			}
			merged := &mergedRuntime{dp: dp, coordinator: c}
			versions := declarationVersions{store: st}
			base := mergedAdminHandler(s.Handler(), merged, versions)
			s.LiveAdmissions = merged.liveAdmissions
			if mode == "cp" {
				base = cpAdminHandler(s.Handler(), cp, versions)
				s.LiveAdmissions = cp.liveAdmissions
				s.RequiredAdmissionCapability = splitIngressCapability
			}
			h := newAdminSurfaceWithOptions(s, base, "root", "", true, true)
			check := func(url string, status int, want string) {
				t.Helper()
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, url, nil)
				req.Header.Set("Authorization", "Bearer reader")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				var body map[string]json.RawMessage
				if w.Code != status || json.Unmarshal(w.Body.Bytes(), &body) != nil || string(body["converged"]) != want || body["members"] != nil || strings.Contains(w.Body.String(), mergedInstanceID) || strings.Contains(w.Body.String(), "Generation") {
					t.Fatalf("%s got %d %s, want %d %q", url, w.Code, w.Body, status, want)
				}
			}
			check("/admin/v1/status", 403, "")
			check("/admin/v1/release-groups/red/status", 403, "")
			check(path, 200, "")
			p := planv1.Plan{SchemaVersion: planv1.SchemaVersion, PluginContractVersion: planv1.PluginContractVersion, ReleaseGroup: group, Revision: "r1",
				SelectedDeclarations: []planv1.ResourceVersion{{Namespace: "demo", Kind: "Entry", Name: "chat", Revision: "v1"}},
				EntryMatches:         []planv1.EntryMatch{{Namespace: "demo", EntryID: "chat"}},
				PluginVersions:       []planv1.PinnedPluginVersion{{Namespace: "demo", Name: "sink", Version: "v1", ImplementationID: "private-pin"}},
				Stages:               []planv1.Stage{{Category: "observer", Stage: "ConsumeEvents", Carrier: "grpc", PluginContractVersion: planv1.PluginContractVersion, Namespace: "demo", Scope: "demo/entry/chat", PluginName: "sink", PluginVersion: "v1", MountID: "private-mount"}}}
			p.Digest, err = p.ComputeDigest()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			checkExport := func(want any) {
				t.Helper()
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/admin/v1/capabilities", nil)
				req.Header.Set("Authorization", "Bearer reader")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				var view struct{ Features map[string]map[string]any }
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil || strings.Contains(w.Body.String(), mergedInstanceID) || strings.Contains(w.Body.String(), "private-") {
					t.Fatal(w.Body)
				}
				f := view.Features["observer.export"]
				logs := view.Features["telemetry.logs"]
				if f["applied"] != want || logs["enabled"] != false || logs["supported"] != true {
					t.Fatal(w.Body)
				}
				if want == true {
					ns, _ := json.Marshal(f["namespaces"])
					groups, _ := json.Marshal(f["releaseGroups"])
					if string(ns) != `["demo"]` || string(groups) != `["blue"]` || f["supported"] != true || f["enabled"] != true || f["queryable"] != false || f["allNamespaces"] != false || f["allReleaseGroups"] != false {
						t.Fatal(w.Body)
					}
				}
			}
			reader := s.Tokens["reader"]
			reader.Permissions[admin.PermissionLogs] = true
			reader.Permissions[admin.PermissionExport] = true
			checkExport(nil)
			record, err := c.BeginRelease(ctx, release.ReleaseRequest{ReleaseID: "one", CandidateRevision: "r1", Plan: raw, PlanDigest: p.Digest, WarmDeadline: time.Now().Add(time.Minute)})
			if err != nil || record.Status != release.StatusConverged {
				t.Fatal(record.Status, err)
			}
			check(path, 200, "")
			session := dp.BeginSession()
			ack, nack, err := c.HandleHello(ctx, session.Hello())
			if err != nil || nack != nil {
				t.Fatal(err, nack)
			}
			if err := session.AcceptHello(ack); err != nil {
				t.Fatal(err)
			}
			remote := &remoteSession{instanceID: mergedInstanceID, group: group, generation: ack.SessionGeneration, lastSeen: time.Now(), refreshUntil: time.Now().Add(time.Minute)}
			cp.sessions["connection"] = remote
			check(path, 200, "false")
			applied := syncv1.Applied{ReleaseGroup: group, Revision: "r1", PlanDigest: p.Digest, SessionGeneration: ack.SessionGeneration}
			if nack, err := c.HandleAppliedForSession(ctx, mergedInstanceID, applied); nack != nil || err != nil {
				t.Fatal(err, nack)
			}
			check(path, 200, "false")
			grant, nack, err := c.HandleRequestAdmissionForSession(ctx, mergedInstanceID, syncv1.RequestAdmission(applied))
			if err != nil || nack != nil || grant == nil {
				t.Fatal(err, nack)
			}
			holder.Store(p)
			if err := session.GrantAdmission(*grant); err != nil {
				t.Fatal(err)
			}
			check(path, 200, "true")
			reader.Namespaces["other"] = true
			reader.ReleaseGroups["red"] = true
			checkExport(true)
			delete(reader.Namespaces, "demo")
			checkExport(nil)
			reader.Namespaces["demo"] = true
			delete(reader.ReleaseGroups, group)
			checkExport(nil)
			reader.ReleaseGroups[group] = true
			delete(reader.Permissions, admin.PermissionExport)
			checkExport(nil)
			reader.Permissions[admin.PermissionExport] = true
			if mode == "cp" {
				remote.refreshUntil = time.Now().Add(-time.Second)
				check(path, 200, "")
				remote.refreshUntil = time.Now().Add(time.Minute)
				remote.lastSeen = time.Now().Add(-sessionIdleLimit - time.Second)
				checkExport(nil)
				check(path, 200, "")
				remote.lastSeen = time.Now()
				remote.generation = "obsolete"
				check(path, 200, "")
				remote.generation = ack.SessionGeneration
				remote.group = "red"
				check(path, 200, "")
				remote.group = group
			} else {
				wrong := p
				wrong.Digest = "wrong"
				holder.Store(wrong)
				checkExport(nil)
				check(path, 200, "")
				holder.Store(p)
			}
			check(path, 200, "true")
			snap := c.Snapshot()
			s.Coordinator = policySnapshot{snap}
			member := snap.Members[mergedInstanceID]
			if mode == "cp" {
				legacy := member
				legacy.Capabilities = nil
				snap.Members[mergedInstanceID] = legacy
				check(path, 200, "")
				filtered := admin.AdmissionView(snap, splitIngressCapability)
				if admin.GroupProgress(filtered).Admitted != 0 || admin.GroupProgress(snap).Admitted != 1 {
					t.Fatal("legacy grant visible or durable gate changed")
				}
				snap.Members[mergedInstanceID] = member
			}
			for _, tc := range []struct {
				change func(*release.MemberRecord)
				want   string
			}{
				{func(m *release.MemberRecord) { m.AppliedPlanDigest = "old" }, "false"},
				{func(m *release.MemberRecord) { m.AppliedRevision = "old" }, "false"},
				{func(m *release.MemberRecord) { m.AdmissionRevision = "old" }, "false"},
				{func(m *release.MemberRecord) { m.AdmissionGeneration = "" }, ""},
				{func(m *release.MemberRecord) { m.AppliedPlanDigest = "" }, ""},
				{func(m *release.MemberRecord) { m.State = release.MemberUnknown }, ""},
			} {
				m := member
				tc.change(&m)
				snap.Members[mergedInstanceID] = m
				check(path, 200, tc.want)
			}
			s.Coordinator = c
			if err := c.HandleSessionLoss(ctx, mergedInstanceID, ack.SessionGeneration); err != nil {
				t.Fatal(err)
			}
			check(path, 200, "")
		})
	}
}
