package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
	v1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"
)

func TestControllerWithLocalAPIServerAndCore(t *testing.T) {
	kubeconfig, binary := os.Getenv("INFERBRAID_TEST_KUBECONFIG"), os.Getenv("INFERBRAID_TEST_CORE_BINARY")
	if kubeconfig == "" || binary == "" {
		t.Skip("requires a disposable local envtest kubeconfig and locally built Core binary")
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := url.Parse(cfg.Host)
	if err != nil || !net.ParseIP(endpoint.Hostname()).IsLoopback() {
		t.Fatal("only a loopback envtest API server is allowed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cfg.QPS, cfg.Burst = 50, 100
	kube, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	installLocalCRDs(ctx, t, kube)
	create := func(group, resource string, value *unstructured.Unstructured) {
		t.Helper()
		if _, err := kube.Resource(schema.GroupVersionResource{Group: group, Version: "v1", Resource: resource}).
			Namespace(value.GetNamespace()).Create(ctx, value, metav1.CreateOptions{}); err != nil {
			t.Fatalf("create %s: %v", resource, err)
		}
	}
	const namespace = adminv1.DefaultNamespace
	if _, err := kube.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).Get(ctx, namespace, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		create("", "namespaces", &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": namespace},
		}})
	} else if err != nil {
		t.Fatal(err)
	}
	installLocalRBAC(t, namespace, create)
	operatorConfig := rest.CopyConfig(cfg)
	operatorConfig.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:" + namespace + ":inferbraid-operator",
		Groups:   []string{"system:authenticated", "system:serviceaccounts", "system:serviceaccounts:" + namespace},
	}
	operatorKube, err := dynamic.NewForConfig(operatorConfig)
	if err != nil {
		t.Fatal(err)
	}
	secretResource := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	if _, err := operatorKube.Resource(secretResource).Namespace(namespace).List(ctx, metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("Operator must not be able to list Secrets: %v", err)
	}
	exerciseCore(t, binary, namespace, kube, operatorKube, false)
}

// TestOfflineCore uses a fake watch API and a real local production-mode Core.
func TestOfflineCore(t *testing.T) {
	binary := os.Getenv("INFERBRAID_TEST_CORE_BINARY")
	if binary == "" {
		t.Skip("requires a locally built Core binary")
	}
	kube := testKubeWithPods(t)
	exerciseCore(t, binary, adminv1.DefaultNamespace, kube, kube, true)
}

// Drop a successful response only after Core has handled the request.
type loseFirstRelease struct {
	posts atomic.Int32
	lost  atomic.Bool
}

func (l *loseFirstRelease) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if req.Method == http.MethodPost && req.URL.Path == "/admin/v1/releases" && l.posts.Add(1) == 1 && err == nil && resp.StatusCode/100 == 2 {
		_ = resp.Body.Close()
		l.lost.Store(true)
		return nil, io.ErrUnexpectedEOF
	}
	return resp, err
}

func exerciseCore(t *testing.T, binary, namespace string, kube, operatorKube dynamic.Interface, simulated bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	secretResource := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	_, err := kube.Resource(secretResource).Namespace(namespace).Create(ctx, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "token", "namespace": namespace},
		"data": map[string]any{"value": base64.StdEncoding.EncodeToString([]byte("Bearer fake-old"))},
	}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	var upstreamCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected upstream path", http.StatusBadRequest)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer fake-old":
			w.Header().Set("X-Local-Credential", "old")
		case "Bearer fake-new":
			w.Header().Set("X-Local-Credential", "new")
		default:
			http.Error(w, "unexpected upstream authorization", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"id":"mock","object":"chat.completion","model":"mock","choices":[]}`)
	}))
	defer mock.Close()
	m := func(name string) metav1.ObjectMeta {
		meta := metav1.ObjectMeta{Name: name, Namespace: namespace}
		if simulated {
			meta.UID = types.UID("fixture-" + name)
			meta.Generation = 1
		}
		return meta
	}
	protocol := adminv1.PluginMount{Active: "openai-chat@builtin"}
	for _, value := range []struct {
		resource, kind string
		object         runtime.Object
	}{
		{"entries", "Entry", &v1alpha1.Entry{ObjectMeta: m("chat"), Spec: v1alpha1.EntrySpec{
			AuthMode: v1alpha1.EntryAuthModePublic,
			EntrySpec: adminv1.EntrySpec{
				ReleaseGroup: namespace, Listener: "data", Host: "operator.example.com", PathPrefix: "/", MatchMode: "by_model",
				Protocol: protocol, PrimaryAuth: &adminv1.PluginMount{
					Active: "api-key@builtin", Config: []byte(`{"keys":{"caller-test-key":"local-test"}}`),
				},
			},
		}}},
		{"modelroutes", "ModelRoute", &v1alpha1.ModelRoute{ObjectMeta: m("model"), Spec: v1alpha1.ModelRouteSpec{
			EntryRef: "chat", ModelRouteSpec: adminv1.ModelRouteSpec{
				Model: "mock", OperationID: "openai.chat", Targets: []adminv1.RouteTarget{{Pool: "mock", Weight: 100}},
			},
		}}},
		{"backendpools", "BackendPool", &v1alpha1.BackendPool{ObjectMeta: m("mock"), Spec: adminv1.BackendPoolSpec{
			Kind: "self_hosted", Protocol: protocol, CredentialRef: "key", UpstreamModel: "mock",
			Capabilities:    map[string]string{"operation": "openai.chat"},
			StaticEndpoints: []adminv1.Endpoint{{ID: "mock", Generation: "one", Address: mock.URL, Selectable: true}},
		}}},
		{"pluginversions", "PluginVersion", &v1alpha1.PluginVersion{ObjectMeta: m("unused"), Spec: adminv1.PluginVersionSpec{
			Version: "v1", Category: "observer", Carrier: "builtin", ImplementationID: "unused", Stages: []string{"Observe"},
		}}},
		{"credentials", "Credential", &v1alpha1.Credential{ObjectMeta: m("key"), Spec: v1alpha1.CredentialSpec{
			SecretRef: v1alpha1.SecretKeyReference{Name: "token", Key: "value"},
		}}},
	} {
		if _, err := kube.Resource(v1alpha1.GroupVersion.WithResource(value.resource)).Namespace(namespace).
			Create(ctx, declaration(t, value.object, value.kind), metav1.CreateOptions{}); err != nil {
			t.Fatalf("create %s: %v", value.kind, err)
		}
	}

	adminAddr, dataAddr := reserveLoopback(t), reserveLoopback(t)
	dir := t.TempDir()
	const operatorToken = "fixture-local-operator-token"
	tokenPath := filepath.Join(dir, "operator.token")
	adminTokenPath := filepath.Join(dir, "admin.token")
	if err := os.WriteFile(tokenPath, []byte(operatorToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adminTokenPath, []byte("fixture-local-admin-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// #nosec G702 -- The integration test explicitly opts in to a locally built Core executable.
	core := exec.CommandContext(ctx, binary, "serve", "--mode=merged", "--production",
		"--admin-listen="+adminAddr, "--listen="+dataAddr,
		"--store=sqlite://"+filepath.Join(dir, "local.db"), "--release-group="+namespace,
		"--admin-token-file="+adminTokenPath, "--operator-token-file="+tokenPath, "--allow-loopback")
	core.Stderr = os.Stderr
	if err := core.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = core.Wait() }()
	token, err := readToken(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: time.Second}
	fault := &loseFirstRelease{}
	if simulated {
		client.Transport = fault
	}
	admin, err := adminclient.New(adminclient.Config{
		Endpoint: "http://" + adminAddr, BearerToken: token, HTTPClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	control := newController(config{watchNamespace: namespace, releaseGroup: namespace}, operatorKube, admin, 100*time.Millisecond)
	done := make(chan struct{})
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { defer close(done); control.Run(runCtx) }()
	defer func() { cancel(); <-done }()
	entry := kube.Resource(v1alpha1.GroupVersion.WithResource("entries")).Namespace(namespace)
	if err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 10*time.Second, true, func(ctx context.Context) (bool, error) {
		value, _ := entry.Get(ctx, "chat", metav1.GetOptions{})
		return control.Ready() && conditionMatches(t, value, "Programmed", metav1.ConditionTrue, 1), nil
	}); err != nil {
		value, getErr := entry.Get(ctx, "chat", metav1.GetOptions{})
		view, viewErr := admin.GetReleaseGroup(ctx, namespace)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+adminAddr+"/admin/v1/release-groups/"+namespace+"/status", nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+token)
			groupResponse, err := http.DefaultClient.Do(req)
			if err == nil {
				defer groupResponse.Body.Close()
				var snapshot struct {
					Commits []struct {
						ID string `json:"releaseId"`
					} `json:"commitRecords"`
				}
				if json.NewDecoder(groupResponse.Body).Decode(&snapshot) == nil && len(snapshot.Commits) > 0 {
					release, err := admin.GetRelease(ctx, snapshot.Commits[len(snapshot.Commits)-1].ID)
					t.Logf("current release: %+v (%v)", release, err)
				}
			}
		}
		var entryStatus any
		if value != nil {
			entryStatus = value.Object["status"]
		}
		t.Fatalf("entry not programmed: ready=%v status=%v (%v) release group=%+v (%v)",
			control.Ready(), entryStatus, getErr, view, viewErr)
	}
	if simulated && (!fault.lost.Load() || fault.posts.Load() != 1) {
		t.Fatalf("expected recovery from one lost POST response, posts=%d", fault.posts.Load())
	}
	callGateway := func(ctx context.Context, callerToken string, wantStatus int) string {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+dataAddr+"/v1/chat/completions",
			strings.NewReader(`{"model":"mock","messages":[{"role":"user","content":"hello"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "operator.example.com"
		req.Header.Set("Content-Type", "application/json")
		if callerToken != "" {
			req.Header.Set("Authorization", "Bearer "+callerToken)
		}
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != wantStatus {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
			t.Fatalf("gateway returned %d, want %d: %s", response.StatusCode, wantStatus, body)
		}
		return response.Header.Get("X-Local-Credential")
	}
	callGateway(ctx, "", http.StatusUnauthorized)
	if got := upstreamCalls.Load(); got != 0 {
		t.Fatalf("unauthenticated public request reached upstream: %d calls", got)
	}
	const callerToken = "caller-test-key"
	if got := callGateway(ctx, callerToken, http.StatusOK); got != "old" {
		t.Fatalf("expected the initial upstream credential, got marker %q", got)
	}
	first, err := admin.GetReleaseGroup(ctx, namespace)
	if err != nil {
		t.Fatal(err)
	}
	secrets := kube.Resource(secretResource).Namespace(namespace)
	secret, err := secrets.Get(ctx, "token", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(secret.Object, base64.StdEncoding.EncodeToString([]byte("Bearer fake-new")), "data", "value"); err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 10*time.Second, true, func(ctx context.Context) (bool, error) {
		view, err := admin.GetReleaseGroup(ctx, namespace)
		if err != nil || view.CommittedRevision == "" || view.CommittedRevision == first.CommittedRevision {
			return false, err
		}
		for _, member := range view.Members {
			if member.State == "Ready" && member.AdmissionRevision == view.CommittedRevision &&
				member.AppliedRevision == view.CommittedRevision {
				return callGateway(ctx, callerToken, http.StatusOK) == "new", nil
			}
		}
		return false, nil
	}); err != nil {
		t.Fatalf("new Secret did not reach the mock upstream: %v", err)
	}
	previous, err := admin.GetReleaseGroup(ctx, namespace)
	if err != nil {
		t.Fatal(err)
	}
	plugins := kube.Resource(v1alpha1.GroupVersion.WithResource("pluginversions")).Namespace(namespace)
	if err := plugins.Delete(ctx, "unused", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		view, err := admin.GetReleaseGroup(ctx, namespace)
		return err == nil && view.CommittedRevision != "" && view.CommittedRevision != previous.CommittedRevision && control.Ready()
	})
	if _, err := admin.GetPluginVersion(ctx, namespace, "unused", "v1"); err != nil {
		t.Fatalf("removed draft was not retained: %v", err)
	}
	stop()
	<-done
	if simulated {
		restarted := newController(config{watchNamespace: namespace, releaseGroup: namespace}, operatorKube, admin, 100*time.Millisecond)
		restartCtx, halt := context.WithCancel(ctx)
		stopped := make(chan struct{})
		go func() { defer close(stopped); restarted.Run(restartCtx) }()
		defer func() { halt(); <-stopped }()
		waitFor(t, restarted.Ready)
		checkRejectedChanges(t, ctx, admin, entry, namespace)
		halt()
		<-stopped
	}
	before := upstreamCalls.Load()
	if callGateway(ctx, callerToken, http.StatusOK) != "new" || upstreamCalls.Load() != before+1 {
		t.Fatal("stopping reconciliation disrupted the committed plan")
	}
}

// Exercise the current A2.G grant without any administrative fallback.
func checkRejectedChanges(t *testing.T, ctx context.Context, admin *adminclient.Client, entries dynamic.ResourceInterface, ns string) {
	t.Helper()
	view, err := admin.GetReleaseGroup(ctx, ns)
	if err != nil || view.CommittedRevision == "" {
		t.Fatalf("missing committed plan: %v", err)
	}
	draft, err := admin.GetEntry(ctx, ns, "chat")
	if err != nil || draft.Meta.Source.ExternalID != "fixture-chat" {
		t.Fatalf("missing draft: %v", err)
	}
	forbidden := func(operation string, err error) {
		t.Helper()
		var apiErr *adminv1.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
			t.Fatalf("%s: expected HTTP 403, got %v", operation, err)
		}
	}
	inventory, err := admin.GetReleaseInventory(ctx, ns)
	if err != nil || len(inventory.Objects) != 5 {
		t.Fatalf("expected all five registered drafts after restart: %v", err)
	}
	_, err = admin.CreateInventoryRelease(ctx, adminclient.InventoryReleaseRequest{
		ReleaseRequest: adminv1.ReleaseRequest{RequestID: "partial", ReleaseGroup: ns, BaseRevision: view.CommittedRevision, Selections: []adminv1.ResourceSelection{{Kind: "Entry", Namespace: ns, Name: "chat", Revision: draft.Meta.Revision}}},
		Inventory:      adminclient.InventoryChange{WriterGeneration: inventory.WriterGeneration, Removed: []adminv1.ResourceSelection{}},
	})
	forbidden("partial release", err)
	for _, tc := range []struct{ uid, group string }{{"another-uid", ns}, {"fixture-chat", "outside"}} {
		spec := draft.Spec
		spec.ReleaseGroup = tc.group
		_, err = admin.PutEntryWithAuthMode(adminclient.WithCRDSource(ctx, tc.uid, "2"), ns, "chat", draft.Meta.Revision, spec, draft.AuthMode)
		forbidden("conflicting draft", err)
	}
	item, err := entries.Get(ctx, "chat", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	item.SetGeneration(2)
	unstructured.RemoveNestedField(item.Object, "spec", "primaryAuth")
	if _, err := entries.Update(ctx, item, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		obj, err := entries.Get(ctx, "chat", metav1.GetOptions{})
		if err != nil || !conditionMatches(t, obj, "Degraded", metav1.ConditionTrue, 2) {
			return false
		}
		checkCondition(t, obj, "Accepted", metav1.ConditionFalse, 2)
		checkCondition(t, obj, "Programmed", metav1.ConditionFalse, 2)
		receipt, _, _ := unstructured.NestedString(obj.Object, "status", "adminRevision")
		if receipt != draft.Meta.Revision {
			t.Fatal("rejection lost the prior receipt")
		}
		return true
	})
	current, err := admin.GetEntry(ctx, ns, "chat")
	if err != nil || current.Meta != draft.Meta {
		t.Fatalf("rejection changed the draft: %v", err)
	}
	after, err := admin.GetReleaseGroup(ctx, ns)
	if err != nil || after.CommittedRevision != view.CommittedRevision || after.CommittedDigest != view.CommittedDigest {
		t.Fatalf("rejection changed the committed plan: %v", err)
	}
}

func installLocalRBAC(t *testing.T, namespace string, create func(group, resource string, value *unstructured.Unstructured)) {
	t.Helper()
	file, err := os.Open("../../config/rbac/operator.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := yaml.NewYAMLOrJSONDecoder(file, 4096)
	for {
		value := &unstructured.Unstructured{}
		err := decoder.Decode(&value.Object)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		value.SetNamespace(namespace)
		switch value.GetKind() {
		case "Role":
			create("rbac.authorization.k8s.io", "roles", value)
		case "RoleBinding":
			subjects, ok, err := unstructured.NestedSlice(value.Object, "subjects")
			if err != nil || !ok || len(subjects) != 1 {
				t.Fatal("expected a single Operator subject")
			}
			subjects[0].(map[string]any)["namespace"] = namespace
			value.Object["subjects"] = subjects
			create("rbac.authorization.k8s.io", "rolebindings", value)
		case "ServiceAccount":
			create("", "serviceaccounts", value)
		default:
			t.Fatalf("unexpected RBAC resource %q", value.GetKind())
		}
	}
}

func installLocalCRDs(ctx context.Context, t *testing.T, kube dynamic.Interface) {
	t.Helper()
	file, err := os.Open("../../config/crd/bases/inferbraid.com_resources.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	crds := kube.Resource(schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"})
	decoder := yaml.NewYAMLOrJSONDecoder(file, 4096)
	var names []string
	for {
		value := &unstructured.Unstructured{}
		err := decoder.Decode(&value.Object)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := crds.Create(ctx, value, metav1.CreateOptions{}); err != nil {
			t.Fatalf("install CRD into disposable API server: %v", err)
		}
		names = append(names, value.GetName())
	}
	waitFor(t, func() bool {
		for _, name := range names {
			value, err := crds.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false
			}
			conditions, _, _ := unstructured.NestedSlice(value.Object, "status", "conditions")
			established := false
			for _, entry := range conditions {
				condition, ok := entry.(map[string]any)
				if ok && condition["type"] == "Established" && condition["status"] == "True" {
					established = true
				}
			}
			if !established {
				return false
			}
		}
		return true
	})
}

func reserveLoopback(t *testing.T) string {
	t.Helper()
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}
