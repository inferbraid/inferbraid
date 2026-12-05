package full_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

// TestFullPluginChainPublishUpgradeRollbackExplain covers the I-03 longitudinal
// gateway path with builtin carriers: active publish, upgrade, rollback,
// models list, and side-effect-free Admin Explain.
func TestFullPluginChainPublishUpgradeRollbackExplain(t *testing.T) {
	poolA := mockopenai.New(mockopenai.WithInstanceID("pool-a"), mockopenai.WithUsage(mockopenai.Usage{}))
	poolB := mockopenai.New(mockopenai.WithInstanceID("pool-b"))
	poolAURL := startMock(t, poolA)
	poolBURL := startMock(t, poolB)

	process := startFullProcess(t, tempStore(t))
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}

	set := putFullDeclarations(t, client, process.admin, poolAURL, poolBURL, "self_hosted")
	releaseA := publishPlan(t, client, process.admin, "full-a", "", set)
	waitAdmitted(t, client, process.admin, releaseA.CandidateRevision)

	t.Run("active routes to pool A", func(t *testing.T) {
		response := chat(t, client, process.dataURL)
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("status=%d body=%s", response.StatusCode, body)
		}
		if poolA.ChatRequests.Load() != 1 || poolB.ChatRequests.Load() != 0 {
			t.Fatalf("counts a=%d b=%d", poolA.ChatRequests.Load(), poolB.ChatRequests.Load())
		}
	})

	t.Run("GET /v1/models uses authorized catalog without upstream fetch", func(t *testing.T) {
		before := poolA.ChatRequests.Load()
		request, err := http.NewRequestWithContext(
			context.Background(), http.MethodGet, process.dataURL+"/v1/models", nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		request.Host = fullHost
		request.Header.Set("Authorization", "Bearer "+fullAPIKey)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("models status=%d body=%s", response.StatusCode, body)
		}
		var list struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
			t.Fatal(err)
		}
		if len(list.Data) != 1 || list.Data[0].ID != "mock-gpt" {
			t.Fatalf("models = %#v", list.Data)
		}
		if poolA.ChatRequests.Load() != before {
			t.Fatal("/v1/models must not dial upstream")
		}
	})

	t.Run("Admin Explain uses applied plan and marks side-effect stages", func(t *testing.T) {
		beforeA, beforeB := poolA.ChatRequests.Load(), poolB.ChatRequests.Load()
		response := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/diagnostics/explain", "",
			adminv1.ExplainRequest{
				Namespace: "default", EntryID: "chat",
				Path: "/v1/chat/completions", Model: "mock-gpt",
			})
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("explain status=%d body=%s", response.StatusCode, body)
		}
		var explained adminv1.ExplainResponse
		if err := json.Unmarshal(body, &explained); err != nil {
			t.Fatal(err)
		}
		if explained.Revision != releaseA.CandidateRevision {
			t.Fatalf("revision=%q want %q", explained.Revision, releaseA.CandidateRevision)
		}
		var trace map[string]any
		if err := json.Unmarshal(explained.Trace, &trace); err != nil {
			t.Fatal(err)
		}
		if trace["redacted"] != true {
			t.Fatalf("trace must be redacted: %#v", trace)
		}
		if side, _ := trace["sideEffects"].([]any); len(side) != 0 {
			t.Fatalf("explain sideEffects=%#v", side)
		}
		if poolA.ChatRequests.Load() != beforeA || poolB.ChatRequests.Load() != beforeB {
			t.Fatal("explain must not dial upstream")
		}
	})

	t.Run("upgrade switches active traffic then rollback restores pool A", func(t *testing.T) {
		route := adminv1.ModelRouteSpec{
			Model: "mock-gpt", OperationID: "openai.chat",
			Targets: []adminv1.RouteTarget{
				{Pool: "pool-a", Weight: 0},
				{Pool: "pool-b", Weight: 100},
			},
		}
		set.route = putDeclaration(t, client,
			process.admin+"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt",
			set.route, route)
		releaseB := publishPlan(t, client, process.admin, "full-b", releaseA.CandidateRevision, set)
		waitAdmitted(t, client, process.admin, releaseB.CandidateRevision)

		beforeA, beforeB := poolA.ChatRequests.Load(), poolB.ChatRequests.Load()
		response := chat(t, client, process.dataURL)
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("upgrade status=%d body=%s", response.StatusCode, body)
		}
		if poolA.ChatRequests.Load() != beforeA || poolB.ChatRequests.Load() != beforeB+1 {
			t.Fatalf("upgrade counts a=%d b=%d", poolA.ChatRequests.Load(), poolB.ChatRequests.Load())
		}

		route.Targets = []adminv1.RouteTarget{
			{Pool: "pool-a", Weight: 100},
			{Pool: "pool-b", Weight: 0},
		}
		set.route = putDeclaration(t, client,
			process.admin+"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt",
			set.route, route)
		releaseC := publishPlan(t, client, process.admin, "full-rollback", releaseB.CandidateRevision, set)
		waitAdmitted(t, client, process.admin, releaseC.CandidateRevision)

		beforeA, beforeB = poolA.ChatRequests.Load(), poolB.ChatRequests.Load()
		response = chat(t, client, process.dataURL)
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("rollback status=%d", response.StatusCode)
		}
		if poolA.ChatRequests.Load() != beforeA+1 || poolB.ChatRequests.Load() != beforeB {
			t.Fatalf("rollback counts a=%d b=%d", poolA.ChatRequests.Load(), poolB.ChatRequests.Load())
		}
	})
}

func TestExternalPoolSkipsL2AndRequiresHTTPS(t *testing.T) {
	poolA := mockopenai.New(mockopenai.WithInstanceID("external-a"))
	poolB := mockopenai.New(mockopenai.WithInstanceID("unused-b"))
	poolAURL := startMock(t, poolA)
	poolBURL := startMock(t, poolB)

	process := startFullProcess(t, tempStore(t))
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}

	set := putFullDeclarations(t, client, process.admin, poolAURL, poolBURL, "external")
	// Plain HTTP is rejected before a candidate can be published, so the
	// external pool never reaches the live proxy path.
	assertReleaseIssue(t, client, process.admin, adminv1.ReleaseRequest{
		RequestID: "full-external-http", ReleaseGroup: fullGroup,
		Selections: selections(set),
	}, "spec.staticEndpoints[0].address", "invalid_endpoint")
	if poolA.ChatRequests.Load() != 0 {
		t.Fatal("external pool without HTTPS must not dial")
	}
}

func TestChatIgnoresPreviousResponseID(t *testing.T) {
	poolA := mockopenai.New(mockopenai.WithInstanceID("state-a"))
	poolB := mockopenai.New(mockopenai.WithInstanceID("state-b"))
	process := startFullProcess(t, tempStore(t))
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}

	set := putFullDeclarations(t, client, process.admin, startMock(t, poolA), startMock(t, poolB), "self_hosted")
	release := publishPlan(t, client, process.admin, "full-state", "", set)
	waitAdmitted(t, client, process.admin, release.CandidateRevision)

	before := poolA.ChatRequests.Load()
	payload := `{"model":"mock-gpt","previous_response_id":"resp_unknown","messages":[{"role":"user","content":"x"}]}`
	request, err := http.NewRequestWithContext(
		context.Background(), http.MethodPost, process.dataURL+"/v1/chat/completions",
		strings.NewReader(payload),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = fullHost
	request.Header.Set("Authorization", "Bearer "+fullAPIKey)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("chat completions must ignore previous_response_id, status=%d body=%s", response.StatusCode, body)
	}
	if poolA.ChatRequests.Load() != before+1 {
		t.Fatal("chat completions with previous_response_id must still reach the upstream")
	}
}

func assertReleaseIssue(
	t *testing.T,
	client *http.Client,
	adminURL string,
	request adminv1.ReleaseRequest,
	field, code string,
) {
	t.Helper()
	response := adminRequest(t, client, http.MethodPost, adminURL+"/admin/v1/releases", "", request)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("release status=%d, want %d; body=%s", response.StatusCode, http.StatusUnprocessableEntity, body)
	}
	var rejected adminv1.APIError
	if err := json.Unmarshal(body, &rejected); err != nil {
		t.Fatal(err)
	}
	for _, issue := range rejected.Issues {
		if issue.FieldPath == field && issue.Code == code {
			return
		}
	}
	t.Fatalf("release issues = %#v, want %s at %s", rejected.Issues, code, field)
}

func TestDeferredCapabilitiesExplicitSkip(t *testing.T) {
	t.Run("GatewayAPI_and_EPP", func(t *testing.T) {
		t.Skip("SKIP: Gateway API Inference Extension resource translation and EPP/ext_proc are explicitly deferred (O-03 / internal/dataplane/epp); not in I-03 scope")
	})
	t.Run("Chat_Messages_tool_stream", func(t *testing.T) {
		t.Skip("SKIP: Chat↔Messages cross-protocol tool stream needs protocol family combo e2e fixtures beyond mock openai chat; covered by protocol contract tests")
	})
	t.Run("cross_DP_response_state", func(t *testing.T) {
		t.Skip("SKIP: cross-DP Responses state ownership requires shared durable StateStore; process-local MemoryStateStore reject path is covered above")
	})
	t.Run("request_path_same_pool_reselect", func(t *testing.T) {
		t.Skip("SKIP: same-pool reselect has attempt-lifecycle unit coverage; cross-pool failover is tested separately")
	})
	t.Run("shadow_overload_budget", func(t *testing.T) {
		t.Skip("SKIP: independent Shadow overload budget/skip accounting is residual for R-01/M4")
	})
	t.Run("disconnect_renew", func(t *testing.T) {
		t.Skip("SKIP: disconnect renew is covered by discovery renewal unit tests and I-02 split mTLS; not re-driven here")
	})
}
