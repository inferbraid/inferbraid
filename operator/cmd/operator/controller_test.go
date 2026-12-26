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
		Spec: v1alpha1.EntrySpec{AuthMode: "public", EntrySpec: adminv1.EntrySpec{
			MatchMode: "by_model", PrimaryAuth: &adminv1.PluginMount{Active: "api-key@builtin"}, Host: "example.com",
		}},
	}, "Entry"))
	failLists.Store(true)
	kube.PrependReactor("list", "backendpools", func(ktesting.Action) (bool, runtime.Object, error) {
		if failLists.Load() {
			return true, nil, errors.New("list temporarily unavailable")
		}
		return false, nil, nil
	})
	control := newController(config{grants: testGrants(), watchNamespace: "team", releaseGroup: "default"}, kube, api.client, 50*time.Millisecond)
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

	mirrored, err := api.client.GetEntry(ctx, "team", "chat")
	if err != nil || mirrored.AuthMode != "public" {
		t.Fatalf("public authMode must survive in Admin: mode=%q, err=%v", mirrored.AuthMode, err)
	}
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
	if err := unstructured.SetNestedField(current.Object, string(v1alpha1.EntryAuthModeTrusted), "spec", "authMode"); err != nil {
		t.Fatal(err)
	}
	if _, err := resource.Update(ctx, current, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return api.releaseCount() >= 2 })
	mirrored, err = api.client.GetEntry(ctx, "team", "chat")
	if err != nil || mirrored.AuthMode != "trusted" || api.writes(entryPath) != 2 {
		t.Fatalf("authMode-only change must update the Admin draft: mode=%q, writes=%d, err=%v",
			mirrored.AuthMode, api.writes(entryPath), err)
	}

	failLists.Store(true)
	if err := resource.Delete(ctx, "chat", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !control.Ready() })
	if api.writes(entryPath) != 2 || api.deletes.Load() != 0 {
		t.Fatal("incomplete list deleted or rewrote the Admin mirror")
	}
	if _, err := resource.Create(ctx, declaration(t, &v1alpha1.Entry{
		ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: "team", UID: "entry-2", Generation: 1},
		Spec: v1alpha1.EntrySpec{AuthMode: "public", EntrySpec: adminv1.EntrySpec{
			MatchMode: "by_model", PrimaryAuth: &adminv1.PluginMount{Active: "api-key@builtin"}, Host: "new.example.com",
		}},
	}, "Entry"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if api.writes(entryPath) != 2 || api.deletes.Load() != 0 {
		t.Fatal("recreated UID mutated the Admin mirror before the list recovered")
	}
	failLists.Store(false)
	waitFor(t, func() bool {
		value, err := resource.Get(ctx, "chat", metav1.GetOptions{})
		if err != nil || value.Object["status"] == nil {
			return false
		}
		return api.deletes.Load() == 0 && api.writes(entryPath) == 2 && conditionMatches(t, value, "Degraded", metav1.ConditionTrue, 1)
	})
}

func TestControllerUsesExplicitCoreSelectionsAndRotatesOnlyReferencedSecret(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	api := newAdminFixture(t)
	m := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "team", UID: types.UID(name), Generation: 1}
	}
	kube := testKube(t,
		declaration(t, &v1alpha1.Entry{ObjectMeta: m("chat"), Spec: v1alpha1.EntrySpec{AuthMode: "trusted", EntrySpec: adminv1.EntrySpec{MatchMode: "by_model"}}}, "Entry"),
		declaration(t, &v1alpha1.ModelRoute{ObjectMeta: m("model"), Spec: v1alpha1.ModelRouteSpec{
			EntryRef: "chat", ModelRouteSpec: adminv1.ModelRouteSpec{
				OperationID: "chat", Targets: []adminv1.RouteTarget{{Pool: "mock", Weight: 1}},
			},
		}}, "ModelRoute"),
		declaration(t, &v1alpha1.BackendPool{ObjectMeta: m("mock"), Spec: adminv1.BackendPoolSpec{Protocol: adminv1.PluginMount{Active: "openai@builtin"}, Kind: "self_hosted",
			StaticEndpoints: []adminv1.Endpoint{{ID: "one", Address: "mock.example.com", Selectable: true}},
		}}, "BackendPool"),
		declaration(t, &v1alpha1.PluginVersion{ObjectMeta: m("audit"), Spec: adminv1.PluginVersionSpec{
			Version: "v1", Category: "observer", Carrier: "builtin", ImplementationID: "audit", Stages: []string{"Observe"},
		}}, "PluginVersion"),
		declaration(t, &v1alpha1.Credential{ObjectMeta: m("key"), Spec: v1alpha1.CredentialSpec{
			SecretRef: v1alpha1.SecretKeyReference{Name: "token", Key: "value"},
		}}, "Credential"),
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret",
			"metadata": map[string]any{"namespace": "team", "name": "token"},
			"data":     map[string]any{"value": "ZmFrZS1vbGQ="},
		}},
	)
	control := newController(config{grants: testGrants(), watchNamespace: "team", releaseGroup: "default"}, kube, api.client, 25*time.Millisecond)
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
	// Inventory persists in Admin when the Kubernetes object disappears.
	// The next release must explicitly omit it, even after an Operator restart.
	plugins := kube.Resource(v1alpha1.GroupVersion.WithResource("pluginversions")).Namespace("team")
	api.loseReleaseAck.Store(true)
	if err := plugins.Delete(ctx, "audit", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return api.releaseCount() == 3 && control.Ready() && !api.loseReleaseAck.Load() })
	cancel()
	<-done
	restartedCtx, stop := context.WithCancel(t.Context())
	restarted := newController(config{grants: testGrants(), watchNamespace: "team", releaseGroup: "default"}, kube, api.client, 25*time.Millisecond)
	stopped := make(chan struct{})
	go func() { defer close(stopped); restarted.Run(restartedCtx) }()
	defer func() { stop(); <-stopped }()
	// The redacted credential requires one fresh write after restart.
	waitFor(t, func() bool { return restarted.Ready() && api.releaseCount() == 4 })
	api.mu.Lock()
	for _, req := range api.releases[2:] {
		removed := req.Inventory.Removed
		if len(req.Selections) != 4 || len(removed) != 1 || removed[0] != (adminv1.ResourceSelection{Namespace: "team", Kind: "PluginVersion", Name: "audit@v1", Revision: "rev-1"}) {
			t.Errorf("wrong removal set: %+v", req)
		}
	}
	if len(api.registry) != 5 || api.deletes.Load() != 0 || api.requestReads > api.inventoryReads+1 {
		t.Error("unexpected registry mutation or per-object release reads")
	}
	api.mu.Unlock()
	for _, action := range kube.Actions() {
		if action.GetResource().Resource == "secrets" &&
			(action.Matches("list", "secrets") || action.Matches("watch", "secrets")) {
			t.Fatalf("controller should not need cluster Secret collection access: %v", action)
		}
	}
}

func TestInventoryRefusalAndEmptyNamespacePreservePlan(t *testing.T) {
	api := newAdminFixture(t)
	api.base = "previous"
	api.denyInventory = true
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	kube := testKube(t, declaration(t, &v1alpha1.Entry{
		ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: "team", UID: "entry", Generation: 1},
		Spec:       v1alpha1.EntrySpec{AuthMode: "trusted", EntrySpec: adminv1.EntrySpec{MatchMode: "by_model"}},
	}, "Entry"))
	entries := kube.Resource(v1alpha1.GroupVersion.WithResource("entries")).Namespace("team")
	control := newController(config{grants: testGrants(), watchNamespace: "team", releaseGroup: "default"}, kube, api.client, 25*time.Millisecond)
	done := make(chan struct{})
	go func() { defer close(done); control.Run(ctx) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool {
		entry, err := entries.Get(ctx, "chat", metav1.GetOptions{})
		return err == nil && conditionMatches(t, entry, "Degraded", metav1.ConditionTrue, 1)
	})
	if control.Ready() {
		t.Fatal("inventory refusal marked ready")
	}
	if err := entries.Delete(ctx, "chat", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, control.Ready)
	cancel()
	<-done
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.inventoryReads == 0 || api.requestReads != 0 || len(api.releases) != 0 || api.deletes.Load() != 0 || api.base != "previous" || len(api.registry) != 0 {
		t.Fatal("denied inventory or empty namespace changed the previous plan")
	}
}

func TestControllerReportsDynamicDiscoveryUnavailableWithoutSendingInventory(t *testing.T) {
	api := newAdminFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	kube := testKube(t, declaration(t, &v1alpha1.BackendPool{
		ObjectMeta: metav1.ObjectMeta{Name: "k8s", Namespace: "team", UID: "pool-1", Generation: 1},
		Spec:       adminv1.BackendPoolSpec{Protocol: adminv1.PluginMount{Active: "openai@builtin"}, Discovery: &adminv1.DiscoverySpec{DefinitionRevision: "v1"}},
	}, "BackendPool"))
	control := newController(config{grants: testGrants(), watchNamespace: "team", releaseGroup: "default"}, kube, api.client, 25*time.Millisecond)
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

func TestControllerWatchesPodsAndPushesDynamicDiscoveryWithoutExtraRelease(t *testing.T) {
	api := newAdminFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	podResource := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	makePod := func(name, uid, ip string, ready bool) *unstructured.Unstructured {
		status := "False"
		if ready {
			status = "True"
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Pod",
			"metadata": map[string]any{
				"namespace": "team",
				"name":      name,
				"uid":       uid,
				"labels":    map[string]any{"app": "qwen3"},
			},
			"status": map[string]any{
				"phase": "Running",
				"podIP": ip,
				"conditions": []any{
					map[string]any{"type": "Ready", "status": status},
				},
			},
		}}
	}

	kube := testKubeWithPods(t,
		declaration(t, &v1alpha1.BackendPool{
			ObjectMeta: metav1.ObjectMeta{Name: "qwen", Namespace: "team", UID: "k8s-pool-uid", Generation: 1},
			Spec: adminv1.BackendPoolSpec{Protocol: adminv1.PluginMount{Active: "openai@builtin"},
				Kind: "self_hosted",
				Discovery: &adminv1.DiscoverySpec{
					Source:   "selector",
					Selector: map[string]string{"app": "qwen3"},
					Port:     8000,
					Scheme:   "http",
				},
			},
		}, "BackendPool"),
		makePod("qwen-0", "pod-0", "10.0.0.10", true),
		makePod("qwen-1", "pod-1", "10.0.0.11", false),
	)

	control := newController(config{grants: testGrants(), watchNamespace: "team", releaseGroup: "default"}, kube, api.client, 50*time.Millisecond)
	done := make(chan struct{})
	go func() { defer close(done); control.Run(ctx) }()
	defer func() { cancel(); <-done }()

	// Wait for initial publish + Ready pod inventory push.
	waitFor(t, func() bool {
		return control.Ready() && api.releaseCount() == 1 && len(api.latestEndpoints()) == 1
	})
	initial := api.latestEndpoints()
	if initial[0].Address != "http://10.0.0.10:8000" {
		t.Fatalf("unexpected initial discovered endpoint: %+v", initial)
	}
	if api.lastDiscoveryPoolUID() != "k8s-pool-uid" {
		t.Fatalf("expected discovery calls to use the CRD-sourced Admin pool UID, got %q", api.lastDiscoveryPoolUID())
	}

	// Add a second Ready pod -> Operator pushes 2 endpoints without creating a new release.
	if _, err := kube.Resource(podResource).Namespace("team").Create(ctx, makePod("qwen-2", "pod-2", "10.0.0.12", true), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(api.latestEndpoints()) == 2 })
	if api.releaseCount() != 1 {
		t.Fatalf("pod scale-up must not create a new release; releases=%d", api.releaseCount())
	}

	// Delete the first pod -> Operator pushes only qwen-2 without creating a new release.
	if err := kube.Resource(podResource).Namespace("team").Delete(ctx, "qwen-0", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		eps := api.latestEndpoints()
		return len(eps) == 1 && eps[0].Address == "http://10.0.0.12:8000"
	})
	if api.releaseCount() != 1 {
		t.Fatalf("pod scale-down must not create a new release; releases=%d", api.releaseCount())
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

func testKubeWithPods(t *testing.T, objects ...runtime.Object) *fake.FakeDynamicClient {
	t.Helper()
	return fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		v1alpha1.GroupVersion.WithResource("entries"):        "EntryList",
		v1alpha1.GroupVersion.WithResource("modelroutes"):    "ModelRouteList",
		v1alpha1.GroupVersion.WithResource("backendpools"):   "BackendPoolList",
		v1alpha1.GroupVersion.WithResource("pluginversions"): "PluginVersionList",
		v1alpha1.GroupVersion.WithResource("credentials"):    "CredentialList",
		{Version: "v1", Resource: "pods"}:                    "PodList",
		{Version: "v1", Resource: "secrets"}:                 "SecretList",
	}, objects...)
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
	mu               sync.Mutex
	client           *adminclient.Client
	objects          map[string]map[string]any
	calls            map[string]int
	releases         []adminclient.InventoryReleaseRequest
	registry         map[string]adminv1.ResourceSelection
	inventoryReads   int
	requestReads     int
	denyInventory    bool
	generation       int
	byID             map[string]adminv1.Release
	base             string
	material         string
	admitted         atomic.Bool
	deletes          atomic.Int32
	loseReleaseAck   atomic.Bool
	writerGen        int
	discoveryPoolUID string
	endpoints        []adminv1.Endpoint
}

func newAdminFixture(t *testing.T) *adminFixture {
	t.Helper()
	api := &adminFixture{
		objects: map[string]map[string]any{}, registry: map[string]adminv1.ResourceSelection{}, generation: 1,
		calls: map[string]int{},
		byID:  map[string]adminv1.Release{},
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

func (a *adminFixture) latestEndpoints() []adminv1.Endpoint {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]adminv1.Endpoint(nil), a.endpoints...)
}

func (a *adminFixture) lastDiscoveryPoolUID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.discoveryPoolUID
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
	case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/release-groups/default/status":
		reply(200, map[string]any{
			"releaseGroup": "default", "committedRevision": a.base,
			"admission": adminv1.GroupAdmission{
				AdmittedMembers: map[bool]int{true: 1}[a.admitted.Load()],
				AppliedMembers:  map[bool]int{true: 1}[a.admitted.Load()],
			},
			"committedPlanDigest": "digest",
		})
	case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/release-inventory":
		a.inventoryReads++
		if a.denyInventory || r.URL.Query().Get("releaseGroup") != "default" {
			reply(403, adminv1.APIError{Code: adminv1.ErrorForbidden})
			return
		}
		objects := make([]adminv1.ResourceSelection, 0, len(a.registry))
		for _, obj := range a.registry {
			objects = append(objects, obj)
		}
		reply(200, map[string]any{"writerGeneration": a.generation, "baseRevision": a.base, "objects": objects})
	case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/release-requests":
		a.requestReads++
		if r.URL.Query().Get("releaseGroup") != "default" {
			t.Error("missing group")
		}
		release, ok := a.byID["rel-"+r.URL.Query().Get("requestId")]
		if !ok {
			notFound()
			return
		}
		reply(200, release)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/admin/v1/releases/"):
		a.requestReads++
		value, ok := a.byID[strings.TrimPrefix(r.URL.Path, "/admin/v1/releases/")]
		if !ok {
			notFound()
			return
		}
		reply(200, value)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/v1/releases":
		var request adminclient.InventoryReleaseRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.RequestID == "" || request.BaseRevision != a.base {
			t.Errorf("invalid release request %+v: %v", request, err)
			reply(409, adminv1.APIError{Code: adminv1.ErrorConflict})
			return
		}
		if request.Inventory.WriterGeneration != uint64(a.generation) || request.Inventory.Removed == nil || len(request.Selections) == 0 {
			reply(403, adminv1.APIError{Code: adminv1.ErrorForbidden})
			return
		}
		pending := map[adminv1.ResourceSelection]bool{}
		for _, obj := range a.registry {
			// Core maps both Credential and credential to the same registry key.
			if obj.Kind == "credential" {
				obj.Kind = "Credential"
			}
			pending[obj] = true
		}
		for _, set := range [][]adminv1.ResourceSelection{request.Selections, request.Inventory.Removed} {
			for _, obj := range set {
				if obj.Kind == "credential" {
					obj.Kind = "Credential"
				}
				if !pending[obj] {
					t.Error("invalid selection or removal")
					notFound()
					return
				}
				delete(pending, obj)
			}
		}
		if len(pending) != 0 {
			t.Error("partial batch")
			notFound()
			return
		}
		a.releases = append(a.releases, request)
		a.base = "candidate-" + request.RequestID
		release := adminv1.Release{
			ID: "rel-" + request.RequestID, RequestID: request.RequestID, ReleaseGroup: request.ReleaseGroup,
			BaseRevision: request.BaseRevision, CandidateRevision: a.base, PlanDigest: "digest", State: "Converged",
			Members: []adminv1.ReleaseMemberStatus{{InstanceID: "dp", SessionGeneration: "session", AppliedRevision: a.base}},
		}
		a.byID[release.ID] = release
		if a.loseReleaseAck.Swap(false) {
			reply(http.StatusServiceUnavailable, adminv1.APIError{Code: adminv1.ErrorUnavailable})
			return
		}
		reply(202, release)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/discovery/bindings"):
		reply(200, map[string]any{"bindings": []adminv1.DiscoveryBinding{}})
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/writer"):
		var req adminv1.SetWriterRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode set writer: %v", err)
			reply(400, adminv1.APIError{Code: adminv1.ErrorInvalidArgument})
			return
		}
		a.writerGen++
		a.discoveryPoolUID = req.PoolUID
		reply(200, adminv1.DiscoveryBinding{
			Namespace:        "team",
			PoolUID:          req.PoolUID,
			WriterGeneration: "1",
		})
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/endpoints"):
		var req adminv1.ReplaceEndpointsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode replace endpoints: %v", err)
			reply(400, adminv1.APIError{Code: adminv1.ErrorInvalidArgument})
			return
		}
		a.discoveryPoolUID = req.PoolUID
		a.endpoints = append([]adminv1.Endpoint(nil), req.Endpoints...)
		reply(200, adminv1.EndpointInventory{
			WriterGeneration: req.WriterGeneration,
			InventoryVersion: req.InventoryVersion,
			Endpoints:        a.endpoints,
		})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/observations"):
		reply(422, adminv1.APIError{Code: adminv1.ErrorDependencyUnsatisfied, Message: "no pending refresh"})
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
		_, hasMeta := spec["meta"]
		_, hasSpec := spec["spec"]
		if hasMeta || hasSpec {
			t.Error("Core PUT expects a flat body without client provenance")
		}
		metadata := adminv1.ResourceMeta{Source: adminv1.Source{Kind: adminv1.SourceKindAdmin, ExternalID: "test-user"}}
		if r.Header.Get(adminv1.HeaderSourceKind) == adminv1.SourceKindCRD {
			externalID := r.Header.Get(adminv1.HeaderSourceExternalID)
			if externalID == "" {
				reply(http.StatusBadRequest, adminv1.APIError{Code: adminv1.ErrorInvalidArgument, Message: "missing CRD external id"})
				return
			}
			metadata.Source = adminv1.Source{
				Kind:       adminv1.SourceKindCRD,
				ExternalID: externalID,
				Generation: r.Header.Get(adminv1.HeaderSourceGeneration),
			}
			metadata.UID = externalID
		} else if strings.Contains(r.URL.Path, "/pools/") {
			name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			metadata.UID = "admin-uid-" + name
		}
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
		if mode, ok := spec["authMode"]; ok && strings.Contains(r.URL.Path, "/entries/") && !strings.Contains(r.URL.Path, "/routes/") {
			value["authMode"] = mode
			delete(spec, "authMode")
		}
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
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/admin/v1/namespaces/team/"), "/")
		kind := map[string]string{"entries": "Entry", "pools": "BackendPool", "credentials": "credential", "plugins": "PluginVersion"}[parts[0]]
		name := parts[1]
		if kind == "Entry" && len(parts) > 2 {
			kind = "ModelRoute"
			name = parts[3]
		}
		if kind == "PluginVersion" {
			name += "@" + parts[3]
		}
		a.registry[r.URL.Path] = adminv1.ResourceSelection{Kind: kind, Namespace: "team", Name: name, Revision: metadata.Revision}
		a.objects[r.URL.Path] = value
		reply(200, value)
	case r.Method == http.MethodDelete:
		a.deletes.Add(1)
		t.Error("controller attempted to delete a draft")
		reply(403, adminv1.APIError{Code: adminv1.ErrorForbidden})
	default:
		t.Errorf("unexpected Admin call: %s %s", r.Method, r.URL.Path)
		notFound()
	}
}

func TestScopeFailureStopsWholeSnapshot(t *testing.T) {
	for _, tc := range []string{"credential", "secret", "key", "service", "group", "inventory"} {
		t.Run(tc, func(t *testing.T) {
			api := newAdminFixture(t)
			api.base = "previous"
			meta := func(name string) metav1.ObjectMeta {
				return metav1.ObjectMeta{Name: name, Namespace: "team", UID: types.UID(name), Generation: 1}
			}
			c := &v1alpha1.Credential{ObjectMeta: meta("key"), Spec: v1alpha1.CredentialSpec{SecretRef: v1alpha1.SecretKeyReference{Name: "token", Key: "value"}}}
			pool := &v1alpha1.BackendPool{ObjectMeta: meta("mock")}
			entry := &v1alpha1.Entry{ObjectMeta: meta("chat"), Spec: v1alpha1.EntrySpec{AuthMode: "trusted", EntrySpec: adminv1.EntrySpec{MatchMode: "by_model"}}}
			switch tc {
			case "credential":
				c.Name = "other"
			case "secret":
				c.Spec.SecretRef.Name = "other"
			case "key":
				c.Spec.SecretRef.Key = "other"
			case "service":
				pool.Spec.Discovery = &adminv1.DiscoverySpec{Source: "service", ServiceName: "mock"}
			case "group":
				entry.Spec.ReleaseGroup = "other"
			case "inventory":
				api.registry["other"] = adminv1.ResourceSelection{Namespace: "other"}
			}
			kube := testKube(t, declaration(t, c, "Credential"), declaration(t, pool, "BackendPool"), declaration(t, entry, "Entry"))
			control := newController(config{watchNamespace: "team", releaseGroup: "default", grants: testGrants()}, kube, api.client, 25*time.Millisecond)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); control.Run(ctx) }()
			waitFor(t, func() bool {
				obj, err := kube.Resource(v1alpha1.GroupVersion.WithResource("credentials")).Namespace("team").Get(ctx, c.Name, metav1.GetOptions{})
				return err == nil && conditionMatches(t, obj, "Degraded", metav1.ConditionTrue, 1)
			})
			cancel()
			<-done
			for _, a := range kube.Actions() {
				if a.GetResource().Resource == "secrets" {
					t.Fatal("unauthorized Secret access")
				}
			}
			if len(api.objects) != 0 || len(api.releases) != 0 || api.base != "previous" || api.deletes.Load() != 0 {
				t.Fatal("scope failure changed Admin state")
			}
		})
	}
}
