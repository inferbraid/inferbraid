package cli_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

// fakeAdmin is an in-memory Admin contract fixture for CLI acceptance tests.
type fakeAdmin struct {
	mu            sync.Mutex
	entries       map[string]adminv1.Entry
	credentials   map[string]adminv1.Credential
	credentialMat map[string][]byte
	releases      map[string]adminv1.Release
	previewCalls  atomic.Int64
	mutateCalls   atomic.Int64
	server        *httptest.Server
}

func newFakeAdmin() *fakeAdmin {
	fake := &fakeAdmin{
		entries:       make(map[string]adminv1.Entry),
		credentials:   make(map[string]adminv1.Credential),
		credentialMat: make(map[string][]byte),
		releases:      make(map[string]adminv1.Release),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/entries/{id}", fake.putEntry)
	mux.HandleFunc("GET /admin/v1/namespaces/{ns}/entries/{id}", fake.getEntry)
	mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/credentials/{name}", fake.putCredential)
	mux.HandleFunc("GET /admin/v1/namespaces/{ns}/credentials/{name}", fake.getCredential)
	mux.HandleFunc("POST /admin/v1/releases/preview", fake.preview)
	mux.HandleFunc("POST /admin/v1/releases", fake.createRelease)
	mux.HandleFunc("GET /admin/v1/releases/{id}", fake.getRelease)
	mux.HandleFunc("GET /admin/v1/status", fake.status)
	mux.HandleFunc("POST /admin/v1/diagnostics/explain", fake.explain)
	fake.server = httptest.NewServer(mux)
	return fake
}

func (f *fakeAdmin) close() {
	f.server.Close()
}

func (f *fakeAdmin) url() string {
	return f.server.URL
}

func (f *fakeAdmin) putEntry(w http.ResponseWriter, r *http.Request) {
	f.mutateCalls.Add(1)
	ns := r.PathValue("ns")
	id := r.PathValue("id")
	key := ns + "/" + id
	var spec adminv1.EntrySpec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeAPIError(w, http.StatusBadRequest, adminv1.ErrorInvalidArgument, err.Error())
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	current, exists := f.entries[key]
	ifMatch := r.Header.Get("If-Match")
	if exists && ifMatch != "" && ifMatch != current.Meta.Revision {
		writeAPIError(w, http.StatusPreconditionFailed, adminv1.ErrorPreconditionMismatch, "revision mismatch")
		return
	}
	if exists && ifMatch == "" {
		writeAPIError(w, http.StatusConflict, adminv1.ErrorConflict, "existing declaration requires If-Match")
		return
	}
	revision := "rev-1"
	if exists {
		revision = "rev-2"
	}
	entry := adminv1.Entry{
		Meta: adminv1.ResourceMeta{Namespace: ns, Name: id, Revision: revision},
		Spec: spec,
	}
	f.entries[key] = entry
	writeJSON(w, http.StatusOK, entry)
}

func (f *fakeAdmin) getEntry(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("ns") + "/" + r.PathValue("id")
	f.mu.Lock()
	defer f.mu.Unlock()
	entry, ok := f.entries[key]
	if !ok {
		writeAPIError(w, http.StatusNotFound, adminv1.ErrorNotFound, "entry not found")
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (f *fakeAdmin) putCredential(w http.ResponseWriter, r *http.Request) {
	f.mutateCalls.Add(1)
	ns := r.PathValue("ns")
	name := r.PathValue("name")
	key := ns + "/" + name
	var input adminv1.CredentialWrite
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeAPIError(w, http.StatusBadRequest, adminv1.ErrorInvalidArgument, err.Error())
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.credentialMat[key] = append([]byte(nil), input.Material...)
	credential := adminv1.Credential{
		Meta: adminv1.ResourceMeta{Namespace: ns, Name: name, Revision: "cred-1"},
		Versions: []adminv1.CredentialVersion{{
			Version: "v1",
			Status:  "active",
			Masked:  map[string]string{"owner": input.Metadata["owner"]},
		}},
	}
	f.credentials[key] = credential
	writeJSON(w, http.StatusOK, credential)
}

func (f *fakeAdmin) getCredential(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("ns") + "/" + r.PathValue("name")
	f.mu.Lock()
	defer f.mu.Unlock()
	credential, ok := f.credentials[key]
	if !ok {
		writeAPIError(w, http.StatusNotFound, adminv1.ErrorNotFound, "credential not found")
		return
	}
	writeJSON(w, http.StatusOK, credential)
}

func (f *fakeAdmin) preview(w http.ResponseWriter, r *http.Request) {
	f.previewCalls.Add(1)
	var request adminv1.PreviewRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeAPIError(w, http.StatusBadRequest, adminv1.ErrorInvalidArgument, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, adminv1.PreviewResponse{PreviewRef: "fixture-ref",
		Plan: planv1.Plan{
			Revision: "candidate-" + request.ReleaseGroup,
			Digest:   "digest-preview",
		},
	})
}

func (f *fakeAdmin) createRelease(w http.ResponseWriter, r *http.Request) {
	f.mutateCalls.Add(1)
	var request adminv1.ReleaseRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeAPIError(w, http.StatusBadRequest, adminv1.ErrorInvalidArgument, err.Error())
		return
	}
	if strings.TrimSpace(request.RequestID) == "" {
		writeAPIError(w, http.StatusBadRequest, adminv1.ErrorInvalidArgument, "requestId is required")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if existing, ok := f.releases[request.RequestID]; ok {
		writeJSON(w, http.StatusAccepted, existing)
		return
	}
	release := adminv1.Release{
		ID:                request.RequestID,
		RequestID:         request.RequestID,
		ReleaseGroup:      request.ReleaseGroup,
		BaseRevision:      request.BaseRevision,
		CandidateRevision: "cand-" + request.RequestID,
		PlanDigest:        "digest-" + request.RequestID,
		State:             "Warming",
		Members: []adminv1.ReleaseMemberStatus{
			{InstanceID: "dp-a", Prepared: true, AppliedRevision: ""},
			{InstanceID: "dp-b", Prepared: true, AppliedRevision: ""},
		},
	}
	f.releases[request.RequestID] = release
	writeJSON(w, http.StatusAccepted, release)
}

func (f *fakeAdmin) getRelease(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	f.mu.Lock()
	defer f.mu.Unlock()
	release, ok := f.releases[id]
	if !ok {
		writeAPIError(w, http.StatusNotFound, adminv1.ErrorNotFound, "release not found")
		return
	}
	writeJSON(w, http.StatusOK, release)
}

func (f *fakeAdmin) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, adminv1.Status{})
}

func (f *fakeAdmin) explain(w http.ResponseWriter, _ *http.Request) {
	writeAPIError(w, http.StatusServiceUnavailable, adminv1.ErrorUnavailable, "explain not implemented")
}

func (f *fakeAdmin) setReleaseState(id, state string, members []adminv1.ReleaseMemberStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	release := f.releases[id]
	release.State = state
	if members != nil {
		release.Members = members
	}
	f.releases[id] = release
}

func (f *fakeAdmin) entryRevision(ns, id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.entries[ns+"/"+id].Meta.Revision
}

func (f *fakeAdmin) entrySpec(ns, id string) adminv1.EntrySpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.entries[ns+"/"+id].Spec
}

func (f *fakeAdmin) hasCredentialMaterial(ns, name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.credentialMat[ns+"/"+name]) > 0
}

func (f *fakeAdmin) releaseCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.releases)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, adminv1.APIError{Code: code, Message: message, Status: status})
}
