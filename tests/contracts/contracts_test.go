package contracts_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestAllJSONVectorsAreValid(t *testing.T) {
	t.Parallel()
	vectors := os.DirFS("testdata")
	err := fs.WalkDir(vectors, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}
		data, err := fs.ReadFile(vectors, path)
		if err != nil {
			return err
		}
		if !json.Valid(data) {
			t.Errorf("%s is not valid JSON", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestStaticChatPlanGoldenDigest(t *testing.T) {
	t.Parallel()
	var plan planv1.Plan
	readJSON(t, "testdata/static-chat/plan.json", &plan)

	got, err := plan.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSpace(readText(t, "testdata/static-chat/digest.txt"))
	if got != want {
		t.Fatalf("plan digest = %q, want %q", got, want)
	}
	if plan.SchemaVersion != planv1.SchemaVersion || plan.ReleaseGroup != "local" {
		t.Fatalf("unexpected plan identity: schema=%q group=%q", plan.SchemaVersion, plan.ReleaseGroup)
	}
	if len(plan.EntryMatches) != 1 || plan.EntryMatches[0].AuthMode != "public" {
		t.Fatalf("entry auth mode was not compiled: %#v", plan.EntryMatches)
	}
	if len(plan.AuthorizedRoutes) != 1 || len(plan.AuthorizedRoutes[0].PoolTargets) != 2 {
		t.Fatal("expected one route with two ordered pool targets")
	}
	targets := plan.AuthorizedRoutes[0].PoolTargets
	if targets[0].PoolID != "pool-a" || targets[0].Weight != 100 ||
		targets[1].PoolID != "pool-b" || targets[1].Weight != 0 {
		t.Fatalf("unexpected release-1 targets: %#v", targets)
	}
	if len(plan.Pools) != 2 || len(plan.Pools[0].StaticEndpoints) != 2 {
		t.Fatal("expected two pools and two pool-a static endpoints")
	}
	if !plan.Pools[0].StaticEndpoints[0].Selectable ||
		plan.Pools[0].StaticEndpoints[1].Selectable {
		t.Fatal("static endpoint eligibility distinction was lost")
	}
	raw := readText(t, "testdata/static-chat/plan.json")
	for _, forbidden := range []string{"secret", "material", "runtimeHealth", "releaseId", "wallClock"} {
		if strings.Contains(strings.ToLower(raw), strings.ToLower(forbidden)) {
			t.Fatalf("plan contains forbidden field or material marker %q", forbidden)
		}
	}
}

func TestNormalizationPreservesOrderedStages(t *testing.T) {
	t.Parallel()
	var plan planv1.Plan
	readJSON(t, "testdata/static-chat/plan.json", &plan)
	before := make([]string, len(plan.Stages))
	for i := range plan.Stages {
		before[i] = plan.Stages[i].MountID
	}
	normalized := plan.Normalized()
	for i := range normalized.Stages {
		if normalized.Stages[i].MountID != before[i] {
			t.Fatalf("stage %d reordered from %q to %q", i, before[i], normalized.Stages[i].MountID)
		}
	}
}

func TestDigestCanonicalizesConfigKeyOrder(t *testing.T) {
	t.Parallel()
	first := planv1.Plan{Stages: []planv1.Stage{{MountID: "m", Config: json.RawMessage(`{"b":2,"a":1}`)}}}
	second := planv1.Plan{Stages: []planv1.Stage{{MountID: "m", Config: json.RawMessage(`{"a":1,"b":2}`)}}}
	firstDigest, err := first.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	secondDigest, err := second.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	if firstDigest != secondDigest {
		t.Fatalf("config key order changed digest: %s != %s", firstDigest, secondDigest)
	}
}

func TestReleaseIdentityAndWeightFlip(t *testing.T) {
	t.Parallel()
	var releases []struct {
		ID                string         `json:"id"`
		CandidateRevision string         `json:"candidateRevision"`
		PlanDigest        string         `json:"planDigest"`
		Weights           map[string]int `json:"weights"`
	}
	readJSON(t, "testdata/static-chat/releases.json", &releases)
	if len(releases) != 2 {
		t.Fatalf("release count = %d, want 2", len(releases))
	}
	if releases[0].ID == releases[1].ID || releases[0].CandidateRevision == releases[1].CandidateRevision {
		t.Fatal("release IDs and candidate revisions must be independently versioned")
	}
	if releases[0].Weights["pool-a"] != 100 || releases[0].Weights["pool-b"] != 0 ||
		releases[1].Weights["pool-a"] != 0 || releases[1].Weights["pool-b"] != 100 {
		t.Fatal("expected 100/0 then 0/100 release weights")
	}
	if releases[0].PlanDigest == releases[1].PlanDigest {
		t.Fatal("different revisions must have distinct plan identities")
	}
	if releases[0].PlanDigest != strings.TrimSpace(readText(t, "testdata/static-chat/digest.txt")) {
		t.Fatal("release-1 does not identify the golden plan")
	}
}

func TestRequiredAndOptionalCapabilities(t *testing.T) {
	t.Parallel()
	required := plugin.Manifest{RequiredCapabilities: []string{"unknown.required"}}
	if _, err := required.CheckCapabilities(plugin.CapabilitySet{}); err == nil {
		t.Fatal("unknown required capability must fail preparation")
	}
	optional := plugin.Manifest{OptionalCapabilities: []string{"unknown.optional"}}
	unsupported, err := optional.CheckCapabilities(plugin.CapabilitySet{})
	if err != nil || len(unsupported) != 1 || unsupported[0] != "unknown.optional" {
		t.Fatalf("optional capability result = %#v, %v", unsupported, err)
	}
}

func TestEmptyValueCompatibility(t *testing.T) {
	t.Parallel()
	absent := plugin.AuthResult{}
	empty := plugin.AuthResult{AllowedModels: &[]string{}}
	if absent.AllowedModels != nil {
		t.Fatal("absent allowed_models must mean no additional restriction")
	}
	if empty.AllowedModels == nil || len(*empty.AllowedModels) != 0 {
		t.Fatal("present empty allowed_models must grant no models")
	}
	zero := int64(0)
	reportedZero := meta.Usage{Availability: meta.UsageReported, InputTokens: &zero}
	missing := meta.Usage{Availability: meta.UsageMissing}
	if reportedZero.InputTokens == nil || *reportedZero.InputTokens != 0 || missing.InputTokens != nil {
		t.Fatal("reported token zero and missing token count were conflated")
	}
}

func TestIllegalAcknowledgementVector(t *testing.T) {
	t.Parallel()
	msg := syncv1.ControlMessage{Prepared: &syncv1.Prepared{
		ReleaseID: "release-1", CandidateRevision: "revision-1",
		PlanDigest: "sha256:example", AdmissionGeneration: "admission-1",
	}}
	if err := msg.Validate(); err == nil || !strings.Contains(err.Error(), "sessionGeneration") {
		t.Fatalf("illegal ACK error = %v", err)
	}
}

func TestSyncFlowVectors(t *testing.T) {
	t.Parallel()
	var vector struct {
		Control       []syncv1.ControlMessage `json:"control"`
		AlternateNack syncv1.ControlMessage   `json:"alternateNack"`
		Streams       []struct {
			Kind string `json:"kind"`
		} `json:"streams"`
		CredentialDelivery struct {
			Request  syncv1.GetVersionsRequest  `json:"request"`
			Response syncv1.GetVersionsResponse `json:"response"`
		} `json:"credentialDelivery"`
	}
	readJSON(t, "testdata/static-chat/sync.json", &vector)
	for i, message := range vector.Control {
		if err := message.Validate(); err != nil {
			t.Errorf("control message %d: %v", i, err)
		}
	}
	if err := vector.AlternateNack.Validate(); err != nil {
		t.Errorf("alternate NACK: %v", err)
	}
	if len(vector.Streams) != 3 ||
		vector.Streams[0].Kind != "config" ||
		vector.Streams[1].Kind != "endpoints" ||
		vector.Streams[2].Kind != "revocations" {
		t.Fatalf("expected config/endpoints/revocations stream vectors: %#v", vector.Streams)
	}
	if vector.CredentialDelivery.Request.SessionGeneration == "" ||
		len(vector.CredentialDelivery.Response.Credentials) != 1 {
		t.Fatal("credential delivery vector is not session-bound")
	}
}

func TestAdminErrorCompatibility(t *testing.T) {
	t.Parallel()
	var vectors []struct {
		Case       string `json:"case"`
		HTTPStatus int    `json:"httpStatus"`
		Code       string `json:"code"`
	}
	readJSON(t, "testdata/compat/admin-errors.json", &vectors)
	want := map[string]int{
		adminv1.ErrorPreconditionMismatch:  412,
		adminv1.ErrorConflict:              409,
		adminv1.ErrorDependencyUnsatisfied: 422,
	}
	for code, status := range want {
		found := false
		for _, vector := range vectors {
			if vector.Code == code && vector.HTTPStatus == status {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing error compatibility vector %s/%d", code, status)
		}
	}
}

func TestAdminPathsDeclarePermissions(t *testing.T) {
	t.Parallel()
	spec := readText(t, "../../api/admin/v1/openapi.yaml")
	const impact = "/admin/v1/namespaces/{ns}/plugins/{name}/versions/{ver}/impact"
	const executions = "/admin/v1/telemetry/executions"
	required := []string{
		impact, executions,
		"/admin/v1/namespaces/{ns}/credentials/{name}",
		"/admin/v1/namespaces/{ns}/plugins/{name}/versions/{ver}",
		"/admin/v1/namespaces/{ns}/pools/{name}",
		"/admin/v1/namespaces/{ns}/entries/{id}",
		"/admin/v1/namespaces/{ns}/entries/{id}/routes/{key}",
		"/admin/v1/release-requests",
		"/admin/v1/release-inventory",
		"/admin/v1/releases/preview",
		"/admin/v1/releases",
		"/admin/v1/revocations",
		"/admin/v1/withdrawals",
		"/admin/v1/status",
		"/admin/v1/snapshot",
		"/admin/v1/diagnostics/explain",
		"/admin/v1/namespaces/{ns}/diagnostics/probe-upstream",
		"/admin/v1/capabilities",
		"/admin/v1/telemetry/status",
		"/admin/v1/telemetry/overview",
		"/admin/v1/telemetry/logs",
		"/admin/v1/telemetry/caller-keys/stats",
		"/admin/v1/version",
		"/admin/v1/release-groups/{group}/status",
		"/admin/v1/releases/{id}",
		"/admin/v1/namespaces/{ns}/caller-keys",
		"/admin/v1/namespaces/{ns}/caller-keys/{name}",
		"/admin/v1/namespaces/{ns}/discovery/bindings",
		"/admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/writer",
		"/admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/endpoints",
		"/admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/observations",
		"/admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/observations/ack",
		"/admin/v1/withdrawals/{id}",
		"/admin/v1/withdrawals/{id}/ingress-confirmation",
		"/admin/v1/withdrawals/{id}/termination-confirmation",
	}
	for _, path := range required {
		index := strings.Index(spec, "  "+path+":")
		if index < 0 {
			t.Errorf("missing Admin path %s", path)
			continue
		}
		next := strings.Index(spec[index+2:], "\n  /")
		block := spec[index:]
		if next >= 0 {
			block = spec[index : index+2+next]
		}
		if !strings.Contains(block, "x-inferbraid-permission:") {
			t.Errorf("Admin path %s has no permission declaration", path)
		}
	}
	// Derive the permission-bearing paths from the loaded spec so a newly
	// documented operation cannot bypass the explicit enumeration above.
	declared := map[string]bool{}
	doc := loadAdminOpenAPI(t)
	for path, permission := range map[string]string{impact: adminv1.PermissionPluginRead, executions: adminv1.PermissionTelemetryLogsRead} {
		item := doc.Paths.Find(path)
		if item == nil || item.Get == nil || operationPermission(item.Get) != permission {
			t.Errorf("GET %s must require %s", path, permission)
		}
	}
	server := newAdminContractServer(t)
	server.Executions = &telemetry.ExecutionStore{}
	const impactURL = "/admin/v1/namespaces/default/plugins/demo/versions/v1/impact?releaseGroup=default"
	const executionURL = executions + "?namespace=default&releaseGroup=default&requestId=host-id"
	for _, tc := range []struct {
		path        string
		permissions []string
		status      int
	}{
		{impactURL, []string{adminv1.PermissionPluginRead}, 403},
		{impactURL, []string{adminv1.PermissionReleaseRead}, 403},
		{impactURL, []string{adminv1.PermissionPluginRead, adminv1.PermissionReleaseRead}, 200},
		{executionURL, []string{adminv1.PermissionTelemetryRead}, 403},
		{executionURL, []string{adminv1.PermissionTelemetryLogsRead}, 200},
	} {
		grant := admin.TokenGrant{Subject: "reader", Namespaces: map[string]bool{"default": true}, ReleaseGroups: map[string]bool{"default": true}, Permissions: map[string]bool{}}
		for _, perm := range tc.permissions {
			grant.Permissions[perm] = true
		}
		server.Tokens["limited"] = grant
		backendCallWithToken(t, server.Handler(), "GET", tc.path, "limited", "", tc.status)
	}
	for path, item := range doc.Paths.Map() {
		for _, op := range item.Operations() {
			if operationPermission(op) != "" {
				declared[path] = true
			}
		}
	}
	for _, path := range required {
		delete(declared, path)
	}
	for path := range declared {
		t.Errorf("permission-bearing Admin path %s is not explicitly checked", path)
	}
}

func TestProtoContractsAreCategorySplitAndReserveFields(t *testing.T) {
	t.Parallel()
	pluginProto := readText(t, "../../api/plugin/v1/plugin.proto")
	if strings.Contains(pluginProto, "rpc Invoke") {
		t.Fatal("plugin contract must not expose generic Invoke")
	}
	for _, service := range []string{"service Auth", "service L1", "service L2", "service Transform", "service MetricsCollector", "service Observer"} {
		if !strings.Contains(pluginProto, service) {
			t.Errorf("missing %s", service)
		}
	}
	for _, path := range []string{
		"../../api/admin/v1/admin.proto",
		"../../api/plan/v1/plan.proto",
		"../../api/sync/v1/sync.proto",
		"../../api/plugin/v1/plugin.proto",
	} {
		if !strings.Contains(readText(t, path), "reserved ") {
			t.Errorf("%s does not reserve deleted/future field numbers", path)
		}
	}
}

func readJSON(t *testing.T, path string, out any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
