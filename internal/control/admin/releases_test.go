package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

type compilerStub struct{}

func (compilerStub) Compile(
	_ context.Context, in compiler.Input,
) (planv1.Plan, []adminv1.Issue) {
	plan := planv1.Plan{SchemaVersion: planv1.SchemaVersion, Revision: in.Revision, ReleaseGroup: in.ReleaseGroup}
	digest, _ := plan.WithDigest()
	return digest, nil
}

type capturingCompiler struct {
	input compiler.Input
}

func (c *capturingCompiler) Compile(
	_ context.Context, in compiler.Input,
) (planv1.Plan, []adminv1.Issue) {
	c.input = in
	plan := planv1.Plan{SchemaVersion: planv1.SchemaVersion, Revision: in.Revision, ReleaseGroup: in.ReleaseGroup}
	digest, _ := plan.WithDigest()
	return digest, nil
}

type releaseSubmitterStub struct {
	calls   int
	release adminv1.Release
}

func (s *releaseSubmitterStub) Submit(
	_ context.Context, request adminv1.ReleaseRequest, plan planv1.Plan,
) (adminv1.Release, error) {
	s.calls++
	s.release = adminv1.Release{
		ID: request.RequestID, RequestID: request.RequestID,
		ReleaseGroup: request.ReleaseGroup, BaseRevision: request.BaseRevision,
		CandidateRevision: plan.Revision, PlanDigest: plan.Digest, State: "Warming",
	}
	return s.release, nil
}

func (s *releaseSubmitterStub) GetRelease(_ context.Context, id string) (adminv1.Release, error) {
	if id != s.release.ID {
		return adminv1.Release{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: http.StatusNotFound}
	}
	return s.release, nil
}

func TestCreateReleaseIsIdempotentForNormalizedInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := sqlite.Open(t.TempDir() + "/releases.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	submitter := &releaseSubmitterStub{}
	server := admin.New(st, registry.New())
	server.Compiler = compilerStub{}
	server.ReleaseSubmitter = submitter

	request := adminv1.ReleaseRequest{
		RequestID: "retry-key", ReleaseGroup: "default", BaseRevision: "",
	}
	request.PreviewRef = testPreviewRef(t, server, request)
	first := postRelease(t, server, request, http.StatusAccepted)
	if submitter.calls != 1 || first.ID != "retry-key" {
		t.Fatalf("first release = %+v, calls = %d", first, submitter.calls)
	}
	second := postRelease(t, server, request, http.StatusAccepted)
	if submitter.calls != 1 || second.ID != first.ID || second.CandidateRevision != first.CandidateRevision {
		t.Fatalf("retry changed release: %+v, calls = %d", second, submitter.calls)
	}

	changed := request
	changed.BaseRevision = "base-2"
	postRelease(t, server, changed, http.StatusConflict)
	if submitter.calls != 1 {
		t.Fatalf("conflicting retry reached submitter %d times", submitter.calls)
	}
}

func TestStrictEntryAuthPropagatesToReleaseCompilation(t *testing.T) {
	st, err := sqlite.Open(t.TempDir() + "/strict-release.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	capture := &capturingCompiler{}
	server := admin.New(st, registry.New())
	server.StrictEntryAuth = true
	server.Compiler = capture
	server.ReleaseSubmitter = &releaseSubmitterStub{}

	req := adminv1.ReleaseRequest{RequestID: "strict-release", ReleaseGroup: "default"}
	req.PreviewRef = testPreviewRef(t, server, req)
	postRelease(t, server, req, http.StatusAccepted)
	if !capture.input.StrictEntryAuth {
		t.Fatal("strict production mode was not propagated to release compilation")
	}
}

func postRelease(
	t *testing.T, server *admin.Server, request adminv1.ReleaseRequest, wantStatus int,
) adminv1.Release {
	t.Helper()
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/v1/releases", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, req)
	if response.Code != wantStatus {
		t.Fatalf("release status = %d, want %d; body = %s", response.Code, wantStatus, response.Body.String())
	}
	var out adminv1.Release
	if wantStatus == http.StatusAccepted {
		if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func testPreviewRef(t *testing.T, s *admin.Server, r adminv1.ReleaseRequest) string {
	t.Helper()
	resp := requestJSON(t, s.Handler(), "POST", "/admin/v1/releases/preview", "test-token", "", adminv1.PreviewRequest{RequestID: r.RequestID, ReleaseGroup: r.ReleaseGroup, BaseRevision: r.BaseRevision, Selections: r.Selections})
	var preview adminv1.PreviewResponse
	decodeResponse(t, resp, &preview)
	if preview.PreviewRef == "" {
		t.Fatal(resp.Body.String())
	}
	return preview.PreviewRef
}
