package compiler_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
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

func TestCompileRejectsCrossNamespaceReference(t *testing.T) {
	t.Parallel()

	in := staticChatInput()
	in.Routes[0].Spec.Targets[0].Pool = "other/pool-a"
	_, issues := compiler.New().Compile(context.Background(), in)
	assertIssueCode(t, issues, compiler.IssueCrossNamespaceReference)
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

func assertIssueCode(t *testing.T, issues []adminv1.Issue, code string) {
	t.Helper()
	for _, issue := range issues {
		if issue.Code == code {
			return
		}
	}
	t.Fatalf("issues %#v do not contain code %q", issues, code)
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
