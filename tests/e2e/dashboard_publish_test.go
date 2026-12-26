package e2e_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestDashboardPublishContract(t *testing.T) {
	process := startConfiguredProcess(t, filepath.Join(t.TempDir(), "dashboard.db"))
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}
	mock := mockopenai.New(mockopenai.WithInstanceID("dashboard-mock"))
	mockURL := startMock(t, mock)

	got := readDashboardGroup(t, client, process.adminURL)
	if got.ReleaseGroup != "configured-e2e" || got.DesiredRevision != "" || got.Converged {
		t.Fatalf("initial status = %+v, want the configured group with an empty base", got)
	}

	revisions := putConfiguredDeclarations(t, client, process.adminURL, mockURL, mockURL, mockURL)
	foreignEntry := putDeclaration(t, client, process.adminURL+"/admin/v1/namespaces/other/entries/chat", "",
		struct {
			adminv1.EntrySpec
			AuthMode string `json:"authMode"`
		}{
			EntrySpec: adminv1.EntrySpec{ReleaseGroup: "other-group", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}},
			AuthMode:  "trusted",
		})
	// Use Dashboard wire kinds and names; a ModelRoute uses meta.name, not entryId/name.
	selected := []adminv1.ResourceSelection{
		{Namespace: "default", Kind: "entry", Name: "chat", Revision: revisions.entry},
		{Namespace: "default", Kind: "route", Name: "mock-gpt", Revision: revisions.route},
		{Namespace: "default", Kind: "pool", Name: "pool-a", Revision: revisions.poolA},
		{Namespace: "default", Kind: "pool", Name: "pool-b", Revision: revisions.poolB},
	}
	preview := adminv1.PreviewRequest{RequestID: "dashboard-request", ReleaseGroup: got.ReleaseGroup, BaseRevision: got.DesiredRevision, Selections: selected}
	var plan adminv1.PreviewResponse
	jsonDashboardAdmin(t, client, process.adminURL+"/admin/v1/releases/preview", preview, http.StatusOK, &plan)
	if len(plan.Plan.AuthorizedRoutes) != 1 || plan.Plan.AuthorizedRoutes[0].RouteKey != "mock-gpt" {
		t.Fatalf("preview did not compile the selected route: %+v", plan.Plan.AuthorizedRoutes)
	}

	wrongRoute := preview
	wrongRoute.Selections = append([]adminv1.ResourceSelection(nil), selected...)
	wrongRoute.Selections[1].Name = "chat/mock-gpt"
	var rejected adminv1.APIError
	jsonDashboardAdmin(t, client, process.adminURL+"/admin/v1/releases/preview", wrongRoute,
		http.StatusUnprocessableEntity, &rejected)
	if rejected.Code != adminv1.ErrorDependencyUnsatisfied || strings.Contains(rejected.Message, "chat/mock-gpt") {
		t.Fatalf("wrong route store key error = %+v", rejected)
	}

	wrongGroup := preview
	wrongGroup.Selections = append(wrongGroup.Selections,
		adminv1.ResourceSelection{Namespace: "other", Kind: "entry", Name: "chat", Revision: foreignEntry})
	jsonDashboardAdmin(t, client, process.adminURL+"/admin/v1/releases/preview", wrongGroup,
		http.StatusUnprocessableEntity, &rejected)
	if len(rejected.Issues) != 1 || rejected.Issues[0].FieldPath != "spec.releaseGroup" {
		t.Fatalf("unrelated entry group error = %+v", rejected)
	}
	if mock.ChatRequests.Load() != 0 {
		t.Fatal("Admin preview reached an upstream")
	}

	request := adminv1.ReleaseRequest{
		PreviewRef: plan.PreviewRef, RequestID: "dashboard-request", ReleaseGroup: got.ReleaseGroup,
		BaseRevision: got.DesiredRevision, Selections: selected,
	}
	var published adminv1.Release
	jsonDashboardAdmin(t, client, process.adminURL+"/admin/v1/releases", request, http.StatusAccepted, &published)
	if published.ID != request.RequestID || published.CandidateRevision != plan.Plan.Revision {
		t.Fatalf("publish did not preserve the request ID and preview revision: %+v", published)
	}
	waitAdmitted(t, client, process.adminURL, published.CandidateRevision)
	if got := readDashboardGroup(t, client, process.adminURL); got.DesiredRevision != published.CandidateRevision || !got.Converged {
		t.Fatalf("applied group status = %+v, want converged revision %q", got, published.CandidateRevision)
	}
	fetched := adminRequest(t, client, http.MethodGet, process.adminURL+"/admin/v1/releases/"+request.RequestID, "", nil)
	defer fetched.Body.Close()
	var current adminv1.Release
	if err := json.NewDecoder(fetched.Body).Decode(&current); err != nil {
		t.Fatal(err)
	}
	if fetched.StatusCode != http.StatusOK || current.ID != published.ID || current.CandidateRevision != published.CandidateRevision {
		t.Fatalf("lookup by request ID status=%d release=%+v", fetched.StatusCode, current)
	}
	request.RequestID = "dashboard-stale-base"
	jsonDashboardAdmin(t, client, process.adminURL+"/admin/v1/releases", request, http.StatusConflict, &rejected)
	if rejected.Code != adminv1.ErrorConflict {
		t.Fatalf("stale base error = %+v", rejected)
	}

	// Dashboard-facing negative cases share the same Admin preview validation.
	// Keep the positive-weight pool-a and the route target names unchanged;
	// only the zero-weight pool-b revision below carries the endpoint defect.
	duplicateID := putDeclaration(t, client, process.adminURL+"/admin/v1/namespaces/default/pools/pool-b", revisions.poolB,
		adminv1.BackendPoolSpec{
			Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
			UpstreamModel: "mock-b", UpstreamAuth: "none",
			Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
			StaticEndpoints: []adminv1.Endpoint{
				{ID: "same", Generation: "1", Address: mockURL, Selectable: true},
				{ID: "same", Generation: "2", Address: mockURL, Selectable: true},
			},
		})
	duplicatePreview := preview
	duplicatePreview.Selections = replaceSelectionRevision(preview.Selections, "pool-b", duplicateID)
	assertPreviewIssue(t, client, process.adminURL, duplicatePreview, "spec.staticEndpoints[1].id", "duplicate_endpoint")

	authURL := process.adminURL + "/admin/v1/namespaces/default/entries/chat-auth"
	authEntry := struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{
		EntrySpec: adminv1.EntrySpec{
			ReleaseGroup: "configured-e2e", Listener: "data", Host: "auth.example.test",
			PathPrefix: "/", MatchMode: "by_model",
			Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
			PrimaryAuth: &adminv1.PluginMount{
				Active: "jwt@builtin",
				Config: json.RawMessage(`{"issuer":"https://issuer.example.test","audience":"inferbraid","algorithm":"HS256","hmacSecret":"dashboard-jwt-secret"}`),
			},
		},
		AuthMode: "public",
	}
	invalid := adminRequest(t, client, http.MethodPut, authURL, "", authEntry)
	raw, readErr := io.ReadAll(invalid.Body)
	_ = invalid.Body.Close()
	var failure adminv1.APIError
	if readErr != nil || invalid.StatusCode != http.StatusBadRequest || json.Unmarshal(raw, &failure) != nil || failure.Code != adminv1.ErrorInvalidArgument || bytes.Contains(raw, []byte("dashboard-jwt-secret")) || mock.ChatRequests.Load() != 0 {
		t.Fatalf("unsafe signing material rejection failed, status %d", invalid.StatusCode)
	}
	// A config-free auth declaration still exercises the compiler's capability gate.
	authEntry.PrimaryAuth = &adminv1.PluginMount{Active: "forward-auth@builtin"}
	authRevision := putDeclaration(t, client, authURL, "", authEntry)
	assertPreviewIssue(t, client, process.adminURL, adminv1.PreviewRequest{
		ReleaseGroup: preview.ReleaseGroup, BaseRevision: preview.BaseRevision,
		Selections: []adminv1.ResourceSelection{{
			Namespace: "default", Kind: "entry", Name: "chat-auth", Revision: authRevision,
		}},
	}, "spec.primaryAuth", "unpublishable_capability")

	request.RequestID = "uncommitted-history"
	request.BaseRevision = published.CandidateRevision
	request.Selections = replaceSelectionRevision(preview.Selections, "pool-b", "never-published")
	jsonDashboardAdmin(t, client, process.adminURL+"/admin/v1/releases", request, http.StatusForbidden, &rejected)

	response := chat(t.Context(), t, client, process.dataURL, "wrong-key", false)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized || mock.ChatRequests.Load() != 0 {
		t.Fatalf("rejected inference status=%d upstream calls=%d", response.StatusCode, mock.ChatRequests.Load())
	}
	response = chat(t.Context(), t, client, process.dataURL, configuredAPIKey, false)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("mock-a")) || mock.ChatRequests.Load() != 1 {
		t.Fatalf("published inference status=%d upstream calls=%d body=%s", response.StatusCode, mock.ChatRequests.Load(), body)
	}
}

func readDashboardGroup(t *testing.T, client *http.Client, adminURL string) adminv1.ReleaseGroupStatus {
	t.Helper()
	response := adminRequest(t, client, http.MethodGet, adminURL+"/admin/v1/status", "", nil)
	defer response.Body.Close()
	var status struct {
		adminv1.Status
		CommittedRevision string `json:"committedRevision"`
		Live              bool   `json:"live"`
	}
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || !status.Live || len(status.ReleaseGroups) != 1 {
		t.Fatalf("merged Admin status = %d, %+v", response.StatusCode, status)
	}
	if status.ReleaseGroups[0].DesiredRevision != status.CommittedRevision {
		t.Fatalf("inconsistent status revisions: %+v", status)
	}
	return status.ReleaseGroups[0]
}

func replaceSelectionRevision(
	selections []adminv1.ResourceSelection, name, revision string,
) []adminv1.ResourceSelection {
	out := append([]adminv1.ResourceSelection(nil), selections...)
	for i := range out {
		if out[i].Name == name {
			out[i].Revision = revision
		}
	}
	return out
}

func assertPreviewIssue(
	t *testing.T,
	client *http.Client,
	adminURL string,
	request adminv1.PreviewRequest,
	field, code string,
) {
	t.Helper()
	var rejected adminv1.APIError
	jsonDashboardAdmin(t, client, adminURL+"/admin/v1/releases/preview", request,
		http.StatusUnprocessableEntity, &rejected)
	for _, issue := range rejected.Issues {
		if issue.FieldPath == field && issue.Code == code {
			return
		}
	}
	t.Fatalf("preview issues = %#v, want %s at %s", rejected.Issues, code, field)
}

func jsonDashboardAdmin(t *testing.T, client *http.Client, target string, request any, wantStatus int, output any) {
	t.Helper()
	response := adminRequest(t, client, http.MethodPost, target, "", request)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != wantStatus {
		t.Fatalf("%s status=%d, want %d; body=%s", target, response.StatusCode, wantStatus, body)
	}
	if err := json.Unmarshal(body, output); err != nil {
		t.Fatal(err)
	}
}
