package compiler_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestCompileStaticChatMatchesGoldenPlan(t *testing.T) {
	t.Parallel()

	got, issues := compiler.New().Compile(context.Background(), staticChatInput())
	if len(issues) != 0 {
		t.Fatalf("compile issues = %#v", issues)
	}

	var want planv1.Plan
	data, err := os.ReadFile("../../../tests/contracts/testdata/static-chat/plan.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	var gotValue, wantValue any
	gotData, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(gotData, &gotValue); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &wantValue); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		wantJSON, _ := json.MarshalIndent(want, "", "  ")
		t.Fatalf("compiled plan does not match golden\n got: %s\nwant: %s", gotJSON, wantJSON)
	}
}

func TestCompileEntryAuthModes(t *testing.T) {
	t.Parallel()

	t.Run("public requires primary auth", func(t *testing.T) {
		in := staticChatInput()
		in.Entries[0] = entryWithAuthMode(t, in.Entries[0], "public")
		in.Entries[0].Spec.PrimaryAuth = nil

		_, issues := compiler.New().Compile(t.Context(), in)
		assertIssueAt(t, issues, compiler.IssueInvalidDeclaration, "spec.primaryAuth")
	})

	t.Run("trusted allows anonymous and is compiled", func(t *testing.T) {
		in := staticChatInput()
		in.Entries[0] = entryWithAuthMode(t, in.Entries[0], "trusted")
		in.Entries[0].Spec.PrimaryAuth = nil

		compiled, issues := compiler.New().Compile(t.Context(), in)
		if len(issues) != 0 {
			t.Fatalf("compile issues = %#v", issues)
		}
		if len(compiled.EntryMatches) != 1 {
			t.Fatalf("entry matches = %#v", compiled.EntryMatches)
		}
		raw, err := json.Marshal(compiled.EntryMatches[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"authMode":"trusted"`) {
			t.Fatalf("compiled entry lost authMode: %s", raw)
		}
		if compiled.EntryMatches[0].AuthMountID != "" {
			t.Fatalf("trusted anonymous auth mount = %q, want empty", compiled.EntryMatches[0].AuthMountID)
		}
	})

	t.Run("strict compilation rejects missing mode", func(t *testing.T) {
		in := staticChatInput()
		in.Entries[0].AuthMode = ""
		in.StrictEntryAuth = true

		_, issues := compiler.New().Compile(t.Context(), in)
		assertIssueAt(t, issues, compiler.IssueInvalidDeclaration, "authMode")
	})

	t.Run("development compilation keeps authenticated legacy entries", func(t *testing.T) {
		in := staticChatInput()
		in.Entries[0].AuthMode = ""

		compiled, issues := compiler.New().Compile(t.Context(), in)
		if len(issues) != 0 {
			t.Fatalf("compile issues = %#v", issues)
		}
		if compiled.EntryMatches[0].AuthMode != "" || compiled.EntryMatches[0].AuthMountID == "" {
			t.Fatalf("legacy entry = %#v, want empty mode with pinned auth", compiled.EntryMatches[0])
		}
	})
}

func TestCompileRejectsCrossNamespaceReference(t *testing.T) {
	t.Parallel()

	in := staticChatInput()
	in.Routes[0].Spec.Targets[0].Pool = "other/pool-a"
	_, issues := compiler.New().Compile(context.Background(), in)
	assertIssueCode(t, issues, compiler.IssueCrossNamespaceReference)
}

func TestCompileRejectsResponsesOperationEvenWithPublishableMounts(t *testing.T) {
	t.Parallel()

	in := staticChatInput()
	in.Routes[0].Spec.OperationID = "openai.responses"
	for _, pool := range in.Pools {
		pool.Spec.Capabilities["operation"] = "openai.responses"
	}
	_, issues := compiler.New().Compile(t.Context(), in)
	assertIssueAt(t, issues, compiler.IssueUnpublishableCapability, "spec.operationId")
}

func TestCompileRejectsListenerHostPathConflict(t *testing.T) {
	t.Parallel()

	in := staticChatInput()
	conflict := in.Entries[0]
	conflict.Meta.Name = "chat-two"
	conflict.Meta.UID = "entry-uid-two"
	conflict.Meta.Revision = "decl-entry-2"
	in.Entries = append(in.Entries, conflict)
	_, issues := compiler.New().Compile(context.Background(), in)
	assertIssueCode(t, issues, compiler.IssueEntryMatchConflict)
}

func TestCompileRejectsWeightSugarAndExplicitSelector(t *testing.T) {
	t.Parallel()

	in := staticChatInput()
	in.Routes[0].Spec.L1Pipeline.Select = []adminv1.PluginMount{{Active: "weighted@builtin"}}
	_, issues := compiler.New().Compile(context.Background(), in)
	assertIssueCode(t, issues, compiler.IssueStageConflict)
}

func TestCompileRejectsRouteWithoutSelectedEntry(t *testing.T) {
	t.Parallel()

	in := staticChatInput()
	in.Entries = nil
	_, issues := compiler.New().Compile(context.Background(), in)
	assertIssueCode(t, issues, compiler.IssueDependencyUnsatisfied)
}

func TestCompileRejectsUnknownPluginRequiredCapability(t *testing.T) {
	t.Parallel()

	in := staticChatInput()
	in.Entries[0].Spec.ObserverPlugins = []adminv1.PluginMount{{Active: "audit@v1"}}
	in.Plugins = []adminv1.PluginVersion{{
		Meta: adminv1.ResourceMeta{
			Namespace: "default", Name: "audit", Revision: "decl-plugin-audit-v1",
		},
		Spec: adminv1.PluginVersionSpec{
			Version:              "v1",
			Category:             "observer",
			Carrier:              "grpc",
			ImplementationID:     "grpc/audit/v1",
			Stages:               []string{"ConsumeEvents"},
			RequiredCapabilities: []string{"audit.events@2"},
		},
	}}
	_, issues := compiler.New().Compile(context.Background(), in)
	assertIssueCode(t, issues, compiler.IssueUnsupportedCapability)
}

func TestCompileDoesNotInferPlanCapabilityFromExternalPluginName(t *testing.T) {
	in := staticChatInput()
	in.Entries[0].Spec.Protocol.Active = "passthrough@builtin"
	for i := range in.Pools {
		in.Pools[i].Spec.Protocol.Active = "passthrough@builtin"
	}
	in.Pools[0].Spec.L2Pipeline.Score = []adminv1.PluginMount{{Active: "openai-chat@v2"}}
	m := plugin.Manifest{
		Name: "openai-chat", Version: "v2", ImplementationID: "test/chat-name-scorer",
		Category: plugin.CategoryL2, Runtime: plugin.RuntimeGRPC, Stages: []string{plugin.StageScore},
		ContractVersion: capabilities.GRPCContract,
	}
	in.Plugins = []adminv1.PluginVersion{{
		Meta: adminv1.ResourceMeta{Namespace: "default", Name: m.Name, Revision: "decl-scorer"},
		Spec: adminv1.PluginVersionSpec{
			Version: m.Version, ImplementationID: m.ImplementationID,
			Category: string(m.Category), Carrier: string(m.Runtime), Stages: m.Stages,
		},
	}}
	reg := registry.New()
	reg.MustRegister(catalogTestFactory{manifest: m})
	compiled, issues := compiler.NewWithRegistry(reg).Compile(t.Context(), in)
	if len(issues) != 0 {
		t.Fatalf("compile issues = %#v", issues)
	}
	if slices.ContainsFunc(compiled.RequiredCapabilities, func(r planv1.CapabilityRequirement) bool {
		return r.Name == capabilities.Chat
	}) {
		t.Fatalf("external scorer added a protocol capability: %+v", compiled.RequiredCapabilities)
	}
}

type catalogTestFactory struct {
	plugin.Factory
	manifest plugin.Manifest
}

func (f catalogTestFactory) Manifest() plugin.Manifest { return f.manifest }

func TestCompileDeduplicatesCredentialVersions(t *testing.T) {
	t.Parallel()

	in := staticChatInput()
	in.Pools[1].Spec.CredentialRef = "mock-key"
	in.Pools[1].Spec.UpstreamAuth = ""
	plan, issues := compiler.New().Compile(context.Background(), in)
	if len(issues) != 0 {
		t.Fatalf("compile issues = %#v", issues)
	}
	if len(plan.CredentialVersions) != 1 {
		t.Fatalf("credential versions = %#v, want one pin", plan.CredentialVersions)
	}
}

func TestCompileIncludesConfiguredFailoverStage(t *testing.T) {
	t.Parallel()

	in := staticChatInput()
	in.Routes[0].Spec.L1Pipeline.Failover = []adminv1.PluginMount{{
		Active: "failover@builtin",
		Config: json.RawMessage(`{"order":["pool-a","pool-b"],"maxAttempts":2}`),
	}}
	plan, issues := compiler.New().Compile(t.Context(), in)
	if len(issues) != 0 {
		t.Fatalf("compile issues = %#v", issues)
	}
	for _, stage := range plan.Stages {
		if stage.Stage == "Failover" && stage.PluginName == "failover" &&
			stage.Scope == "route/chat/mock-gpt" {
			return
		}
	}
	t.Fatalf("stages = %#v, want failover stage", plan.Stages)
}

func TestCompileIncludesPublishableBuiltinObservers(t *testing.T) {
	t.Parallel()

	in := staticChatInput()
	in.Entries[0].Spec.ObserverPlugins = []adminv1.PluginMount{
		{Active: "access-log@builtin"},
		{Active: "logobs@builtin"},
		{Active: "prometheus@builtin"},
	}
	plan, issues := compiler.New().Compile(t.Context(), in)
	if len(issues) != 0 {
		t.Fatalf("compile issues = %#v", issues)
	}
	got := map[string]bool{}
	for _, stage := range plan.Stages {
		if stage.Stage == "ConsumeEvents" {
			got[stage.PluginName] = true
		}
	}
	for _, name := range []string{"access-log", "logobs", "prometheus"} {
		if !got[name] {
			t.Fatalf("observer stages = %#v, want %q", got, name)
		}
	}
}

func assertIssueCode(t *testing.T, issues []adminv1.Issue, code string) {
	t.Helper()
	for _, issue := range issues {
		if issue.Code == code {
			return
		}
	}
	t.Fatalf("issues %#v do not contain code %q", issues, code)
}

func assertIssueAt(t *testing.T, issues []adminv1.Issue, code, field string) { //nolint:unparam // Helper supports asserting arbitrary compiler issue codes.
	t.Helper()
	for _, issue := range issues {
		if issue.Code == code && issue.FieldPath == field {
			return
		}
	}
	t.Fatalf("issues %#v do not contain code %q at %q", issues, code, field)
}

func entryWithAuthMode(t *testing.T, entry adminv1.Entry, mode string) adminv1.Entry {
	t.Helper()
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["authMode"], err = json.Marshal(mode)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	return entry
}

func staticChatInput() compiler.Input {
	source := adminv1.Source{Kind: "admin"}
	return compiler.Input{
		ReleaseGroup: "local",
		Revision:     "revision-1",
		Entries: []adminv1.Entry{{
			Meta: adminv1.ResourceMeta{
				Namespace: "default", Name: "chat", UID: "entry-uid-chat",
				Revision: "decl-entry-1", Source: source,
			},
			AuthMode: "public",
			Spec: adminv1.EntrySpec{
				ReleaseGroup: "local",
				Listener:     "data",
				Host:         "chat.example.test",
				PathPrefix:   "/",
				MatchMode:    "by_model",
				Protocol:     adminv1.PluginMount{Active: "openai-chat@builtin"},
				PrimaryAuth:  &adminv1.PluginMount{Active: "api-key@builtin"},
			},
		}},
		Routes: []adminv1.ModelRoute{{
			Meta: adminv1.ResourceMeta{
				Namespace: "default", Name: "mock-gpt", UID: "route-uid-mock-gpt",
				Revision: "decl-route-1", Source: source,
			},
			EntryID: "chat",
			Spec: adminv1.ModelRouteSpec{
				Model:       "mock-gpt",
				OperationID: "openai.chat",
				Targets: []adminv1.RouteTarget{
					{Pool: "pool-a", Weight: 100},
					{Pool: "pool-b", Weight: 0},
				},
			},
		}},
		Pools: []adminv1.BackendPool{
			{
				Meta: adminv1.ResourceMeta{
					Namespace: "default", Name: "pool-a", UID: "pool-uid-a",
					Revision: "decl-pool-a-1", Source: source,
				},
				Spec: adminv1.BackendPoolSpec{
					Kind:          "self_hosted",
					Protocol:      adminv1.PluginMount{Active: "openai-chat@builtin"},
					UpstreamModel: "mock-a",
					CredentialRef: "mock-key",
					Capabilities:  map[string]string{"operation": "openai.chat", "streaming": "true"},
					StaticEndpoints: []adminv1.Endpoint{
						{ID: "a-healthy", Generation: "gen-a1", Address: "http://192.0.2.10:8000", Selectable: true},
						{ID: "a-disabled", Generation: "gen-a2", Address: "http://192.0.2.11:8000", ExclusionCode: "disabled_by_declaration"},
					},
				},
			},
			{
				Meta: adminv1.ResourceMeta{
					Namespace: "default", Name: "pool-b", UID: "pool-uid-b",
					Revision: "decl-pool-b-1", Source: source,
				},
				Spec: adminv1.BackendPoolSpec{
					Kind:          "self_hosted",
					Protocol:      adminv1.PluginMount{Active: "openai-chat@builtin"},
					UpstreamModel: "mock-b",
					UpstreamAuth:  "none",
					Capabilities:  map[string]string{"operation": "openai.chat", "streaming": "true"},
					StaticEndpoints: []adminv1.Endpoint{
						{ID: "b-healthy", Generation: "gen-b1", Address: "http://192.0.2.20:8000", Selectable: true},
					},
				},
			},
		},
		Credentials: []adminv1.Credential{{
			Meta: adminv1.ResourceMeta{
				Namespace: "default", Name: "mock-key", Revision: "decl-credential-1", Source: source,
			},
			Versions: []adminv1.CredentialVersion{{Version: "cred-v1", Status: "active"}},
		}},
	}
}

func TestCatalogDistinguishesRegisteredAndExecutable(t *testing.T) {
	t.Parallel()
	catalog := compiler.New().Catalog()
	if catalog.PluginContractVersion != compiler.PluginContractVersion {
		t.Fatalf("catalog contract = %q", catalog.PluginContractVersion)
	}
	states := map[string]string{}
	for _, item := range catalog.Plugins {
		states[item.Name] = item.State
	}
	if states["healthy"] != compiler.CapabilityExecutable ||
		states["least-request"] != compiler.CapabilityExecutable ||
		states["pick"] != compiler.CapabilityExecutable ||
		states["prefix-cache"] != compiler.CapabilityExecutable {
		t.Fatalf("publishable L2 presets missing: %#v", states)
	}
	for _, name := range []string{"failover", "access-log", "logobs", "prometheus"} {
		if states[name] != compiler.CapabilityExecutable {
			t.Fatalf("publishable plugin %q state = %q, want executable", name, states[name])
		}
	}
	if states["jwt"] != compiler.CapabilityRegistered || states["gpu-usage"] != compiler.CapabilityRegistered {
		t.Fatalf("registered-only plugins must not be publishable: %#v", states)
	}
	if states["header-match"] != compiler.CapabilityPreheatable {
		t.Fatalf("header-match catalog state = %q", states["header-match"])
	}
}

func TestCompileRejectsUnwiredMountsAndInvalidEndpoints(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*compiler.Input)
		code   string
		field  string
	}{
		{"jwt auth", func(in *compiler.Input) {
			in.Entries[0].Spec.PrimaryAuth = &adminv1.PluginMount{Active: "jwt@builtin"}
		}, compiler.IssueUnpublishableCapability, "spec.primaryAuth"},
		{"auth verify", func(in *compiler.Input) {
			in.Entries[0].Spec.AuthPipeline = []adminv1.PluginMount{{Active: "verify@v1"}}
			in.Plugins = []adminv1.PluginVersion{declaredPlugin("verify", "auth", []string{"Verify"})}
		}, compiler.IssueUnwiredMount, "spec.authPipeline[0]"},
		{"wasm l1 filter", func(in *compiler.Input) {
			in.Routes[0].Spec.L1Pipeline.Filter = []adminv1.PluginMount{{Active: "wfilter@v1"}}
			in.Plugins = []adminv1.PluginVersion{declaredPlugin("wfilter", "l1", []string{"Filter"})}
			in.Plugins[0].Spec.Carrier = "wasm"
		}, compiler.IssueUnwiredMount, "spec.l1Pipeline.filter[0].carrier"},
		{"failure policy on unwired plugin", func(in *compiler.Input) {
			in.Entries[0].Spec.PrimaryAuth = &adminv1.PluginMount{
				Active: "jwt@builtin", FailurePolicy: string(plugin.FailurePolicyFailClosed),
			}
		}, compiler.IssueUnwiredMount, "spec.primaryAuth.failurePolicy"},
		{"timeout on unwired plugin", func(in *compiler.Input) {
			in.Entries[0].Spec.PrimaryAuth = &adminv1.PluginMount{
				Active: "jwt@builtin", TimeoutMillis: 100,
			}
		}, compiler.IssueUnwiredMount, "spec.primaryAuth.timeoutMillis"},
		{"external http", func(in *compiler.Input) {
			in.Pools[0].Spec.Kind = "external"
			in.Pools[0].Spec.StaticEndpoints[0].Address = "http://models.example.test"
		}, compiler.IssueInvalidEndpoint, "spec.staticEndpoints[0].address"},
		{"duplicate endpoint id", func(in *compiler.Input) {
			in.Pools[0].Spec.StaticEndpoints[1].ID = in.Pools[0].Spec.StaticEndpoints[0].ID
		}, compiler.IssueDuplicateEndpoint, "spec.staticEndpoints[1].id"},
		{"external l2 post schedule", func(in *compiler.Input) {
			in.Pools[0].Spec.Kind = "external"
			in.Pools[0].Spec.StaticEndpoints[0].Address = "https://models.example.test"
			in.Pools[0].Spec.L2Pipeline.PostSchedule = []adminv1.PluginMount{{Active: "reserved@builtin"}}
		}, compiler.IssueStageConflict, "spec.l2Pipeline"},
		{"static pick scores", func(in *compiler.Input) {
			in.Pools[0].Spec.L2Pipeline.Pick = []adminv1.PluginMount{{
				Active: "pick@builtin", Config: json.RawMessage(`{"scores":{"a-healthy":1}}`),
			}}
		}, compiler.IssueInvalidDeclaration, "spec.l2Pipeline.pick[0].config"},
		{"score weight out of range", func(in *compiler.Input) {
			in.Pools[0].Spec.L2Pipeline.Score = []adminv1.PluginMount{{
				Active: "least-request@builtin", Config: json.RawMessage(`{"weight":2}`),
			}}
		}, compiler.IssueInvalidDeclaration, "spec.l2Pipeline.score[0].config"},
		{"schema watermark", func(in *compiler.Input) {
			in.Plugins = []adminv1.PluginVersion{declaredPlugin("access-log", "observer", []string{"ConsumeEvents"})}
			in.Plugins[0].Spec.ConfigSchemaVersion = "plugin/v0"
			in.Entries[0].Spec.ObserverPlugins = []adminv1.PluginMount{{Active: "access-log@v1"}}
		}, compiler.IssueUnsupportedCapability, "spec.observerPlugins[0].configSchemaVersion"},
		{"publishable label outside whitelist", func(in *compiler.Input) {
			in.Plugins = []adminv1.PluginVersion{declaredPlugin("audit", "observer", []string{"ConsumeEvents"})}
			in.Entries[0].Spec.ObserverPlugins = []adminv1.PluginMount{{Active: "audit@v1"}}
		}, compiler.IssueUnpublishableCapability, "spec.observerPlugins[0]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := staticChatInput()
			tc.mutate(&in)
			_, issues := compiler.New().Compile(t.Context(), in)
			for _, got := range issues {
				if got.Code == tc.code && got.FieldPath == tc.field {
					return
				}
			}
			t.Fatalf("issues = %#v, want %s at %s", issues, tc.code, tc.field)
		})
	}
}

func TestCompilePropagatesGovernanceForExecutableBuiltin(t *testing.T) {
	t.Parallel()
	in := staticChatInput()
	in.Pools[0].Spec.L2Pipeline.Score = []adminv1.PluginMount{{
		Active: "prefix-cache@builtin", FailurePolicy: string(plugin.FailurePolicySkip),
		TimeoutMillis: 25, Config: json.RawMessage(`{"optional":true}`),
	}}
	plan, issues := compiler.New().Compile(t.Context(), in)
	if len(issues) != 0 {
		t.Fatalf("issues = %#v", issues)
	}
	for _, stage := range plan.Stages {
		if stage.PluginName != "prefix-cache" || stage.Stage != plugin.StageScore {
			continue
		}
		if stage.FailurePolicy != string(plugin.FailurePolicySkip) ||
			stage.TimeoutMillis != 25 || !stage.Optional {
			t.Fatalf("compiled governance = %#v", stage)
		}
		return
	}
	t.Fatal("prefix-cache score stage was not compiled")
}

func TestCompileRejectsSkipForRequiredBuiltinStage(t *testing.T) {
	t.Parallel()
	in := staticChatInput()
	in.Entries[0].Spec.PrimaryAuth.FailurePolicy = string(plugin.FailurePolicySkip)
	_, issues := compiler.New().Compile(t.Context(), in)
	for _, issue := range issues {
		if issue.Code == compiler.IssueInvalidDeclaration &&
			issue.FieldPath == "spec.primaryAuth.failurePolicy" {
			return
		}
	}
	t.Fatalf("issues = %#v, want invalid required-stage failure policy", issues)
}

func TestCompileExplicitSelectStaysWithinTargets(t *testing.T) {
	t.Parallel()
	in := staticChatInput()
	in.Routes[0].Spec.L1Pipeline.Select = []adminv1.PluginMount{{
		Active: "weighted@builtin",
		Config: json.RawMessage(`{"weights":{"pool-a":100,"pool-b":0}}`),
	}}
	plan, issues := compiler.New().Compile(t.Context(), in)
	if len(issues) != 0 {
		t.Fatalf("issues = %#v", issues)
	}
	var selectStage *planv1.Stage
	for i := range plan.Stages {
		if plan.Stages[i].Stage == "Select" {
			selectStage = &plan.Stages[i]
		}
	}
	if selectStage == nil || len(selectStage.AllowedPools) != 2 ||
		selectStage.AllowedPools[0] != "default/pool-a" || selectStage.AllowedPools[1] != "default/pool-b" {
		t.Fatalf("select stage = %#v", selectStage)
	}
	if selectStage.FailurePolicy != planv1.FailurePolicyFailClosed ||
		selectStage.PluginContractVersion != compiler.PluginContractVersion {
		t.Fatalf("stage governance fields = %#v", selectStage)
	}

	in.Routes[0].Spec.L1Pipeline.Select[0].Config = json.RawMessage(`{"weights":{"pool-a":100,"pool-b":100}}`)
	_, issues = compiler.New().Compile(t.Context(), in)
	assertIssueCode(t, issues, compiler.IssueStageConflict)
}

func TestCompileSameNamesInDifferentNamespaces(t *testing.T) {
	t.Parallel()
	in := staticChatInput()
	in.Entries = append(in.Entries, cloneEntry(in.Entries[0], "blue"))
	in.Routes = append(in.Routes, cloneRoute(in.Routes[0], "blue"))
	blueA := clonePool(in.Pools[1], "blue")
	blueA.Meta.Name = "pool-a"
	blueB := clonePool(in.Pools[0], "blue")
	blueB.Meta.Name = "pool-b"
	in.Pools = append(in.Pools, blueA, blueB)
	plan, issues := compiler.New().Compile(t.Context(), in)
	if len(issues) != 0 {
		t.Fatalf("issues = %#v", issues)
	}
	if len(plan.EntryMatches) != 2 || len(plan.AuthorizedRoutes) != 2 {
		t.Fatalf("namespaced identities = %#v %#v", plan.EntryMatches, plan.AuthorizedRoutes)
	}
	seen := map[string]bool{}
	for _, stage := range plan.Stages {
		if seen[stage.MountID] {
			t.Fatalf("duplicate mount id %q", stage.MountID)
		}
		seen[stage.MountID] = true
	}
}

func declaredPlugin(name, category string, stages []string) adminv1.PluginVersion {
	return adminv1.PluginVersion{
		Meta: adminv1.ResourceMeta{Namespace: "default", Name: name, Revision: "decl-" + name, Source: adminv1.Source{Kind: "admin"}},
		Spec: adminv1.PluginVersionSpec{
			Version: "v1", Category: category, Carrier: "builtin", ImplementationID: "test/" + name,
			Stages: stages, Labels: map[string]string{"publishable": "true"},
		},
	}
}

func cloneEntry(in adminv1.Entry, namespace string) adminv1.Entry {
	in.Meta.Namespace = namespace
	in.Spec.Host = namespace + "." + in.Spec.Host
	return in
}

func cloneRoute(in adminv1.ModelRoute, namespace string) adminv1.ModelRoute {
	in.Meta.Namespace = namespace
	return in
}

func clonePool(in adminv1.BackendPool, namespace string) adminv1.BackendPool {
	in.Meta.Namespace = namespace
	in.Spec.CredentialRef = ""
	in.Spec.UpstreamAuth = "none"
	return in
}

func TestCompileDynamicDiscoverySpec(t *testing.T) {
	t.Parallel()

	t.Run("derives binding id, revision, capability and default healthy filter", func(t *testing.T) {
		in := staticChatInput()
		in.Pools[0].Spec.StaticEndpoints = nil
		in.Pools[0].Spec.L2Pipeline = adminv1.StagePipeline{}
		in.Pools[0].Spec.Discovery = &adminv1.DiscoverySpec{
			Source:   "selector",
			Selector: map[string]string{"app": "qwen3"},
			Port:     8000,
			Scheme:   "http",
		}

		got, issues := compiler.New().Compile(t.Context(), in)
		if len(issues) != 0 {
			t.Fatalf("compile issues = %#v", issues)
		}
		if len(got.Pools) < 1 || got.Pools[0].DiscoveryBindingID == "" {
			t.Fatalf("expected derived discovery binding id, got %+v", got.Pools)
		}
		if len(got.DiscoveryBindings) != 1 {
			t.Fatalf("expected 1 discovery binding, got %+v", got.DiscoveryBindings)
		}
		binding := got.DiscoveryBindings[0]
		if binding.BindingID != got.Pools[0].DiscoveryBindingID || binding.PoolUID != in.Pools[0].Meta.UID {
			t.Fatalf("unexpected discovery binding: %+v", binding)
		}
		hasHealthy := false
		for _, stage := range got.Stages {
			if stage.Stage == "Filter" && stage.PluginName == "healthy" {
				hasHealthy = true
				break
			}
		}
		if !hasHealthy {
			t.Fatalf("expected default healthy filter on dynamic self_hosted pool, got %+v", got.Stages)
		}
		hasCap := false
		for _, cap := range got.RequiredCapabilities {
			if cap.Name == "dynamic-discovery" && cap.Version == "1" {
				hasCap = true
				break
			}
		}
		if !hasCap {
			t.Fatalf("expected dynamic-discovery@1 in required capabilities, got %+v", got.RequiredCapabilities)
		}
	})

	t.Run("rejects discovery on external pool", func(t *testing.T) {
		in := staticChatInput()
		in.Pools[0].Spec.Kind = "external"
		in.Pools[0].Spec.L2Pipeline = adminv1.StagePipeline{}
		in.Pools[0].Spec.Discovery = &adminv1.DiscoverySpec{
			Source:   "selector",
			Selector: map[string]string{"app": "qwen3"},
			Port:     8000,
		}

		_, issues := compiler.New().Compile(t.Context(), in)
		assertIssueAt(t, issues, compiler.IssueInvalidDeclaration, "spec.discovery")
	})

	t.Run("rejects selector discovery without port or portName", func(t *testing.T) {
		in := staticChatInput()
		in.Pools[0].Spec.StaticEndpoints = nil
		in.Pools[0].Spec.Discovery = &adminv1.DiscoverySpec{
			Source:   "selector",
			Selector: map[string]string{"app": "qwen3"},
		}

		_, issues := compiler.New().Compile(t.Context(), in)
		assertIssueAt(t, issues, compiler.IssueInvalidDeclaration, "spec.discovery.port")
	})

	t.Run("rejects invalid scheme", func(t *testing.T) {
		in := staticChatInput()
		in.Pools[0].Spec.StaticEndpoints = nil
		in.Pools[0].Spec.Discovery = &adminv1.DiscoverySpec{
			Source:   "selector",
			Selector: map[string]string{"app": "qwen3"},
			Port:     8000,
			Scheme:   "ftp",
		}

		_, issues := compiler.New().Compile(t.Context(), in)
		assertIssueAt(t, issues, compiler.IssueInvalidDeclaration, "spec.discovery.scheme")
	})
}

type fakeExternalPickFactory struct {
	manifest plugin.Manifest
}

func (f fakeExternalPickFactory) Manifest() plugin.Manifest { return f.manifest }
func (fakeExternalPickFactory) Create(context.Context, []byte) (plugin.Instance, error) {
	return nil, nil
}

type scopedPickFactory struct{ fakeExternalPickFactory }

func (f scopedPickFactory) PlanIdentity() string { return "approved-pick" }
func (f scopedPickFactory) ApprovesConfig(scope registry.MountScope, _ []byte) bool {
	return scope == (registry.MountScope{Resource: "pool/pool-a", MountID: "pool-a-pick", Namespace: "default", ReleaseGroup: "local", Stage: plugin.StagePick})
}

func TestCompileExternalGRPCL2Pick(t *testing.T) {
	t.Parallel()
	reg := registry.New()
	if err := reg.Register(scopedPickFactory{fakeExternalPickFactory{manifest: plugin.Manifest{
		Name:             "pd-router",
		Version:          "v1",
		ImplementationID: "example/pd-router/1",
		Category:         plugin.CategoryL2,
		Runtime:          plugin.RuntimeGRPC,
		Stages:           []string{plugin.StagePick},
		ContractVersion:  "inferbraid.plugin.v1",
		CarrierVersion:   "inferbraid.plugin.v1",
	}}}); err != nil {
		t.Fatal(err)
	}
	in := staticChatInput()
	in.Plugins = append(in.Plugins, adminv1.PluginVersion{
		Meta: adminv1.ResourceMeta{Namespace: "default", Name: "pd-router", Revision: "decl-pd-router", Source: adminv1.Source{Kind: "admin"}},
		Spec: adminv1.PluginVersionSpec{
			Version: "v1", Category: "l2", Carrier: "grpc",
			ImplementationID: "example/pd-router/1",
			Stages:           []string{"Pick"},
		},
	})
	in.Pools[0].Spec.L2Pipeline = adminv1.StagePipeline{
		Pick: []adminv1.PluginMount{{
			Active: "pd-router@v1",
			Config: json.RawMessage(`{"engineProtocol":"mock-pd/v1"}`),
		}},
	}
	plan, issues := compiler.NewWithRegistry(reg).Compile(t.Context(), in)
	if len(issues) != 0 {
		t.Fatalf("expected external L2.Pick to compile cleanly, got issues=%#v", issues)
	}
	var found bool
	for _, stage := range plan.Stages {
		if stage.Category == "l2" && stage.Stage == "Pick" && stage.PluginName == "pd-router" && stage.Carrier == "grpc" {
			found = true
		}
	}
	if !found {
		t.Fatalf("compiled plan missing external L2.Pick stage: %#v", plan.Stages)
	}

	// The exact same config in another release group needs its own grant.
	in.ReleaseGroup = "other"
	in.Entries[0].Spec.ReleaseGroup = "other"
	_, issues = compiler.NewWithRegistry(reg).Compile(t.Context(), in)
	assertIssueAt(t, issues, compiler.IssueInvalidDeclaration, "spec.l2Pipeline.pick[0].config")
	in.ReleaseGroup = "local"
	in.Entries[0].Spec.ReleaseGroup = "local"

	// A second namespace cannot reuse the same declaration and mount ID.
	in.Pools[0].Spec.L2Pipeline.Pick[0].MountID = "pool-a-pick"
	for _, ns := range []string{"other", "default"} {
		in.Entries[0].Meta.Namespace = ns
		in.Routes[0].Meta.Namespace = ns
		in.Plugins[0].Meta.Namespace = ns
		in.Credentials[0].Meta.Namespace = ns
		for i := range in.Pools {
			in.Pools[i].Meta.Namespace = ns
		}
		_, issues = compiler.NewWithRegistry(reg).Compile(t.Context(), in)
		if ns == "other" {
			assertIssueAt(t, issues, compiler.IssueInvalidDeclaration, "spec.l2Pipeline.pick[0].config")
		} else if len(issues) > 0 {
			t.Fatal(issues)
		}
	}

	// Pick is fail-closed and cannot declare failurePolicy=skip.
	in.Pools[0].Spec.L2Pipeline.Pick[0].FailurePolicy = "skip"
	_, issues = compiler.NewWithRegistry(reg).Compile(t.Context(), in)
	assertIssueAt(t, issues, compiler.IssueInvalidDeclaration, "spec.l2Pipeline.pick[0].failurePolicy")
}

// fakeGovernanceFactory mirrors an external gRPC factory for compile-only
// tests: the manifest drives publishability and carrier/stage checks.
type fakeGovernanceFactory struct{ manifest plugin.Manifest }

func (f fakeGovernanceFactory) Manifest() plugin.Manifest { return f.manifest }
func (fakeGovernanceFactory) Create(context.Context, []byte) (plugin.Instance, error) {
	return nil, nil
}

func TestCompileExternalGovernanceStages(t *testing.T) {
	t.Parallel()
	reg := registry.New()
	for _, m := range []plugin.Manifest{
		{
			Name: "ext-admit", Version: "v1", ImplementationID: "example/ext-admit/1",
			Category: plugin.CategoryL1, Runtime: plugin.RuntimeGRPC,
			Stages: []string{plugin.StageRequestAdmit}, ContractVersion: capabilities.GRPCContract,
			CarrierVersion: capabilities.GRPCContract,
		},
		{
			Name: "ext-obs", Version: "v1", ImplementationID: "example/ext-obs/1",
			Category: plugin.CategoryObserver, Runtime: plugin.RuntimeGRPC,
			Stages: []string{plugin.StageConsumeEvents}, ContractVersion: capabilities.GRPCContract,
			CarrierVersion: capabilities.GRPCContract,
		},
	} {
		if err := reg.Register(fakeGovernanceFactory{manifest: m}); err != nil {
			t.Fatal(err)
		}
	}

	in := staticChatInput()
	in.Plugins = append(in.Plugins,
		adminv1.PluginVersion{
			Meta: adminv1.ResourceMeta{Namespace: "default", Name: "ext-admit", Revision: "ext-admit-r1", Source: adminv1.Source{Kind: "admin"}},
			Spec: adminv1.PluginVersionSpec{
				Version: "v1", Category: "l1", Carrier: "grpc", ImplementationID: "example/ext-admit/1",
				Stages: []string{"RequestAdmit"},
			},
		},
		adminv1.PluginVersion{
			Meta: adminv1.ResourceMeta{Namespace: "default", Name: "ext-obs", Revision: "ext-obs-r1", Source: adminv1.Source{Kind: "admin"}},
			Spec: adminv1.PluginVersionSpec{
				Version: "v1", Category: "observer", Carrier: "grpc", ImplementationID: "example/ext-obs/1",
				Stages: []string{"ConsumeEvents"},
			},
		},
	)
	in.Routes[0].Spec.RequestAdmitPipeline = []adminv1.PluginMount{{Active: "ext-admit@v1"}}
	in.Entries[0].Spec.ObserverPlugins = []adminv1.PluginMount{{Active: "ext-obs@v1"}}

	plan, issues := compiler.NewWithRegistry(reg).Compile(context.Background(), in)
	if len(issues) != 0 {
		t.Fatalf("expected external governance stages to compile, issues=%#v", issues)
	}
	var admit, observer bool
	for _, stage := range plan.Stages {
		if stage.Category == "l1" && stage.Stage == plugin.StageRequestAdmit && stage.PluginName == "ext-admit" && stage.Carrier == "grpc" {
			admit = true
		}
		if stage.Category == "observer" && stage.Stage == plugin.StageConsumeEvents && stage.PluginName == "ext-obs" && stage.Carrier == "grpc" {
			observer = true
		}
	}
	if !admit || !observer {
		t.Fatalf("compiled plan missing external governance stages: admit=%t observer=%t stages=%#v", admit, observer, plan.Stages)
	}

	// A privileged external observer is not publishable.
	if !capabilities.ExternalManifest(plugin.Manifest{
		Name: "ext-obs", Version: "v1", ImplementationID: "example/ext-obs/1",
		Category: plugin.CategoryObserver, Runtime: plugin.RuntimeGRPC,
		Stages: []string{plugin.StageConsumeEvents}, ContractVersion: capabilities.GRPCContract,
		Permissions: []string{"raw_body"},
	}) {
		// expected rejection
		return
	}
	t.Fatal("privileged observer must not be publishable")
}

func TestRejectEmbeddingConversion(t *testing.T) {
	in := staticChatInput()
	in.Routes[0].Spec.OperationID = "openai.embeddings"
	in.Entries[0].Spec.Protocol.Active = "openai-embeddings@builtin"
	for _, pool := range in.Pools {
		pool.Spec.Capabilities["operation"] = "openai.embeddings"
		pool.Spec.Capabilities["streaming"] = "false"
	}
	_, issues := compiler.New().Compile(t.Context(), in)
	assertIssueAt(t, issues, compiler.IssueUnpublishableCapability, "spec.operationId")
}

func TestCompilerRejectsAmbiguousMountBeforeScoreOptions(t *testing.T) {
	for _, raw := range []string{`{"weight":0,"weight":1}`, `{"nested":[{"id":1,"\u0069d":2}]}`} {
		in := staticChatInput()
		in.Pools[0].Spec.L2Pipeline.Score = []adminv1.PluginMount{{Active: "engine-load@builtin", Config: json.RawMessage(raw)}}
		p, issues := compiler.New().Compile(t.Context(), in)
		assertIssueAt(t, issues, compiler.IssueInvalidDeclaration, "spec.l2Pipeline.score[0].config")
		if p.Digest != "" {
			t.Fatal("invalid plan was stamped")
		}
	}
}

func TestScoreOptionsPreserveNestedNamesAndIntegerPrecision(t *testing.T) {
	in := staticChatInput()
	in.Pools[0].Spec.L2Pipeline.Score = []adminv1.PluginMount{{
		Active: "prefix-cache@builtin",
		Config: json.RawMessage(`{"weight":0.25,"optional":true,"items":[{"weight":9007199254740993},{"weight":2}]}`),
	}}
	plan, issues := compiler.New().Compile(t.Context(), in)
	if len(issues) != 0 {
		t.Fatalf("compile issues: %+v", issues)
	}
	for _, stage := range plan.Stages {
		if stage.Stage == plugin.StageScore {
			if stage.ScoreWeight != 0.25 || !stage.Optional || string(stage.Config) != `{"items":[{"weight":9007199254740993},{"weight":2}]}` {
				t.Fatalf("score options changed: %+v", stage)
			}
			return
		}
	}
	t.Fatal("missing Score stage")
}
