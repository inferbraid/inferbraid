package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic/fake"
	ktesting "k8s.io/client-go/testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
	v1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"
)

func TestControllerPublishesAndWatchesWithoutGuessingSourceOrAdmission(t *testing.T) {
	const entryPath = "/admin/v1/namespaces/team/entries/chat"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	api := newAdminFixture(t)
	api.loseReleaseAck.Store(true)
	var failLists atomic.Bool
	kube := testKube(t, declaration(t, &v1alpha1.Entry{
		ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: "team", UID: "entry-1", Generation: 1},
		Spec:       adminv1.EntrySpec{Host: "example.com"},
	}, "Entry"))
	failLists.Store(true)
	kube.PrependReactor("list", "backendpools", func(ktesting.Action) (bool, runtime.Object, error) {
		if failLists.Load() {
			return true, nil, errors.New("list temporarily unavailable")
		}
		return false, nil, nil
	})
	control := newController(config{watchNamespace: "team", releaseGroup: "default"}, kube, api.client, 50*time.Millisecond)
	probe := healthHandler(control.Ready)
	if got := probeCode(probe, "/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("readiness before start = %d", got)
	}
	done := make(chan struct{})
	go func() { defer close(done); control.Run(ctx) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool {
		for _, action := range kube.Actions() {
			if action.Matches("list", "backendpools") {
				return true
			}
		}
		return false
	})
	if got := probeCode(probe, "/healthz"); got != http.StatusOK {
		t.Fatalf("liveness during list failure = %d", got)
	}
	if got := probeCode(probe, "/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("readiness during list failure = %d", got)
	}
	failLists.Store(false)
	waitFor(t, func() bool { return control.Ready() && api.releaseCount() == 1 })

	resource := kube.Resource(v1alpha1.GroupVersion.WithResource("entries")).Namespace("team")
	current, err := resource.Get(ctx, "chat", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	checkCondition(t, current, "Accepted", metav1.ConditionTrue, 1)
	checkCondition(t, current, "Programmed", metav1.ConditionFalse, 1)
	waitFor(t, func() bool {
		for _, action := range kube.Actions() {
			if action.Matches("watch", "entries") {
				return true
			}
		}
		return false
	})
	api.admitted.Store(true)
	waitFor(t, func() bool {
		value, _ := resource.Get(ctx, "chat", metav1.GetOptions{})
		return conditionMatches(t, value, "Programmed", metav1.ConditionTrue, 1)
	})

	current, err = resource.Get(ctx, "chat", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	current.SetGeneration(2)
	if err := unstructured.SetNestedField(current.Object, "updated.example.com", "spec", "host"); err != nil {
		t.Fatal(err)
	}
	if _, err := resource.Update(ctx, current, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return api.releaseCount() == 2 && api.writes(entryPath) == 2 })

	failLists.Store(true)
	if err := resource.Delete(ctx, "chat", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !control.Ready() })
	if _, err := resource.Create(ctx, declaration(t, &v1alpha1.Entry{
		ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: "team", UID: "entry-2", Generation: 1},
		Spec:       adminv1.EntrySpec{Host: "new.example.com"},
	}, "Entry"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	failLists.Store(false)
	waitFor(t, func() bool {
		value, _ := resource.Get(ctx, "chat", metav1.GetOptions{})
		return conditionMatches(t, value, "Degraded", metav1.ConditionTrue, 1)
	})
	if api.writes(entryPath) != 2 || api.releaseCount() != 2 || api.deletes.Load() != 0 {
		t.Fatal("incomplete list or recreated UID mutated the Admin mirror or live plan")
	}
}

func TestControllerUsesExplicitCoreSelectionsAndRotatesOnlyReferencedSecret(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	api := newAdminFixture(t)
	m := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "team", UID: types.UID(name), Generation: 1}
	}
	kube := testKube(t,
		declaration(t, &v1alpha1.Entry{ObjectMeta: m("chat")}, "Entry"),
		declaration(t, &v1alpha1.ModelRoute{ObjectMeta: m("model"), Spec: v1alpha1.ModelRouteSpec{EntryRef: "chat"}}, "ModelRoute"),
		declaration(t, &v1alpha1.BackendPool{ObjectMeta: m("mock"), Spec: adminv1.BackendPoolSpec{
			StaticEndpoints: []adminv1.Endpoint{{ID: "one", Address: "mock.example.com", Selectable: true}},
		}}, "BackendPool"),
		declaration(t, &v1alpha1.PluginVersion{ObjectMeta: m("audit"), Spec: adminv1.PluginVersionSpec{Version: "v1"}}, "PluginVersion"),
		declaration(t, &v1alpha1.Credential{ObjectMeta: m("key"), Spec: v1alpha1.CredentialSpec{
			SecretRef: v1alpha1.SecretKeyReference{Name: "token", Key: "value"},
		}}, "Credential"),
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret",
			"metadata": map[string]any{"namespace": "team", "name": "token"},
			"data":     map[string]any{"value": "ZmFrZS1vbGQ="},
		}},
	)
	control := newController(config{watchNamespace: "team", releaseGroup: "default"}, kube, api.client, 25*time.Millisecond)
	done := make(chan struct{})
	go func() { defer close(done); control.Run(ctx) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool { return control.Ready() && api.releaseCount() == 1 })
	api.mu.Lock()
	first := api.releases[0]
	firstMaterial := api.material
	api.mu.Unlock()
	if firstMaterial != "fake-old" || first.BaseRevision != "" || len(first.Selections) != 5 {
		t.Fatalf("initial release must select five versioned declarations: %+v", first)
	}
	for _, selection := range first.Selections {
		if selection.Namespace != "team" || selection.Revision == "" ||
			(selection.Kind == "PluginVersion" && selection.Name != "audit@v1") {
			t.Fatalf("selection does not match the Core compiler key: %+v", selection)
		}
	}
	secrets := kube.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace("team")
	value, err := secrets.Get(ctx, "token", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(value.Object, "ZmFrZS1uZXc=", "data", "value"); err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.Update(ctx, value, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return api.releaseCount() == 2 })
	api.mu.Lock()
	second, material := api.releases[1], api.material
	api.mu.Unlock()
	if material != "fake-new" || second.BaseRevision == "" || first.RequestID == second.RequestID {
		t.Fatalf("rotation did not pin the new Admin revision and the committed base: %+v", second)
	}
	for _, action := range kube.Actions() {
		if action.GetResource().Resource == "secrets" &&
			(action.Matches("list", "secrets") || action.Matches("watch", "secrets")) {
			t.Fatalf("controller should not need cluster Secret collection access: %v", action)
		}
	}
}

func TestControllerReportsDynamicDiscoveryUnavailableWithoutSendingInventory(t *testing.T) {
	api := newAdminFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	kube := testKube(t, declaration(t, &v1alpha1.BackendPool{
		ObjectMeta: metav1.ObjectMeta{Name: "k8s", Namespace: "team", UID: "pool-1", Generation: 1},
		Spec:       adminv1.BackendPoolSpec{Discovery: &adminv1.DiscoverySpec{DefinitionRevision: "v1"}},
	}, "BackendPool"))
	control := newController(config{watchNamespace: "team", releaseGroup: "default"}, kube, api.client, 25*time.Millisecond)
	done := make(chan struct{})
	go func() { defer close(done); control.Run(ctx) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool {
		value, _ := kube.Resource(v1alpha1.GroupVersion.WithResource("backendpools")).Namespace("team").Get(ctx, "k8s", metav1.GetOptions{})
		return conditionMatches(t, value, "Degraded", metav1.ConditionTrue, 1)
	})
	if control.Ready() || api.releaseCount() != 0 || api.writes("/admin/v1/namespaces/team/pools/k8s") != 0 {
		t.Fatal("unsupported discovery must not produce an accepted draft or release")
	}
}

func probeCode(handler http.Handler, path string) int {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
	return response.Code
}

func testKube(t *testing.T, objects ...runtime.Object) *fake.FakeDynamicClient {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewSimpleDynamicClient(scheme, objects...)
}

func declaration(t *testing.T, object runtime.Object, kind string) *unstructured.Unstructured {
	t.Helper()
	data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(object)
	if err != nil {
		t.Fatal(err)
	}
	value := &unstructured.Unstructured{Object: data}
	value.SetGroupVersionKind(v1alpha1.GroupVersion.WithKind(kind))
	return value
}

func checkCondition(t *testing.T, object *unstructured.Unstructured, name string, status metav1.ConditionStatus, generation int64) {
	t.Helper()
	if !conditionMatches(t, object, name, status, generation) {
		t.Fatalf("expected %s=%s for generation %d; got %v", name, status, generation, object.Object["status"])
	}
}

func conditionMatches(t *testing.T, object *unstructured.Unstructured, name string, status metav1.ConditionStatus, generation int64) bool {
	t.Helper()
	if object == nil {
		return false
	}
	data, _, err := unstructured.NestedMap(object.Object, "status")
	if err != nil {
		t.Fatal(err)
	}
	var decoded v1alpha1.DeclarationStatus
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(data, &decoded); err != nil {
		t.Fatal(err)
	}
	condition := meta.FindStatusCondition(decoded.Conditions, name)
	return condition != nil && condition.Status == status && condition.ObservedGeneration == generation
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for !condition() {
		select {
		case <-deadline:
			t.Fatal("controller did not reach expected state")
		case <-ticker.C:
		}
	}
}

type adminFixture struct {
	mu             sync.Mutex
	client         *adminclient.Client
	objects        map[string]map[string]any
	calls          map[string]int
	releases       []adminv1.ReleaseRequest
	byID           map[string]adminv1.Release
	base           string
	material       string
	admitted       atomic.Bool
	deletes        atomic.Int32
	loseReleaseAck atomic.Bool
}

func newAdminFixture(t *testing.T) *adminFixture {
	t.Helper()
	api := &adminFixture{
		objects: map[string]map[string]any{},
		calls:   map[string]int{},
		byID:    map[string]adminv1.Release{},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.serve(t, w, r)
	}))
	t.Cleanup(server.Close)
	var err error
	api.client, err = adminclient.New(adminclient.Config{Endpoint: server.URL, BearerToken: "fixture-token"})
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func (a *adminFixture) releaseCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.releases)
}

func (a *adminFixture) writes(path string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls[path]
}

func (a *adminFixture) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	reply := func(code int, value any) {
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Errorf("write fixture response: %v", err)
		}
	}
	notFound := func() { reply(http.StatusNotFound, adminv1.APIError{Code: adminv1.ErrorNotFound}) }
	if r.Header.Get("Authorization") != "Bearer fixture-token" {
		reply(http.StatusUnauthorized, adminv1.APIError{Code: adminv1.ErrorUnauthorized})
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/status":
		reply(200, map[string]any{
			"releaseGroup": "default", "committedRevision": a.base,
			"dataPlanes": []map[string]string{{
				"instanceId": "dp", "sessionGeneration": "session", "state": "Ready",
				"admissionGeneration": map[bool]string{true: "admission"}[a.admitted.Load()],
				"admissionRevision":   a.base, "appliedRevision": a.base, "appliedPlanDigest": "digest",
			}},
			"committedPlanDigest": "digest",
		})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/admin/v1/releases/"):
		value, ok := a.byID[strings.TrimPrefix(r.URL.Path, "/admin/v1/releases/")]
		if !ok {
			notFound()
			return
		}
		reply(200, value)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/v1/releases":
		var request adminv1.ReleaseRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.RequestID == "" || request.BaseRevision != a.base {
			t.Errorf("invalid release request %+v: %v", request, err)
			reply(409, adminv1.APIError{Code: adminv1.ErrorConflict})
			return
		}
		a.releases = append(a.releases, request)
		a.base = "candidate-" + request.RequestID
		release := adminv1.Release{
			ID: request.RequestID, RequestID: request.RequestID, ReleaseGroup: request.ReleaseGroup,
			BaseRevision: request.BaseRevision, CandidateRevision: a.base, PlanDigest: "digest", State: "Converged",
			Members: []adminv1.ReleaseMemberStatus{{InstanceID: "dp", SessionGeneration: "session", AppliedRevision: a.base}},
		}
		a.byID[release.ID] = release
		if a.loseReleaseAck.Swap(false) {
			reply(http.StatusServiceUnavailable, adminv1.APIError{Code: adminv1.ErrorUnavailable})
			return
		}
		reply(202, release)
	case r.Method == http.MethodGet:
		value, ok := a.objects[r.URL.Path]
		if !ok {
			notFound()
			return
		}
		reply(200, value)
	case r.Method == http.MethodPut:
		var spec map[string]any
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
			t.Errorf("decode public Admin write: %v", err)
			return
		}
		if _, ok := spec["meta"]; ok {
			t.Error("Core PUT expects a spec (or CredentialWrite), not client provenance")
		}
		metadata := adminv1.ResourceMeta{Source: adminv1.Source{Kind: "admin", ExternalID: "test-user"}}
		if current, ok := a.objects[r.URL.Path]; ok {
			expected := current["meta"].(adminv1.ResourceMeta).Revision
			if r.Header.Get("If-Match") != expected {
				t.Error("update did not use authoritative If-Match")
				reply(412, adminv1.APIError{Code: adminv1.ErrorPreconditionMismatch})
				return
			}
			metadata.Revision = expected + "-next"
		} else {
			metadata.Revision = "rev-1"
		}
		value := map[string]any{"meta": metadata, "spec": spec}
		if spec["material"] != nil {
			var material []byte
			encoded, err := json.Marshal(spec["material"])
			if err != nil || json.Unmarshal(encoded, &material) != nil {
				t.Error("invalid CredentialWrite material")
			}
			a.material = string(material)
			value = map[string]any{"meta": metadata, "versions": []map[string]string{{"version": "version-1", "status": "active"}}}
		}
		a.calls[r.URL.Path]++
		a.objects[r.URL.Path] = value
		reply(200, value)
	case r.Method == http.MethodDelete:
		a.deletes.Add(1)
		t.Error("Core source metadata does not prove a Kubernetes UID for deletion")
		w.WriteHeader(204)
	default:
		t.Errorf("unexpected Admin call: %s %s", r.Method, r.URL.Path)
		notFound()
	}
}
