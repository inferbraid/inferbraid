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
	"slices"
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
	if _, err := operatorKube.Resource(secretResource).Namespace(namespace).Get(ctx, "inferbraid-operator-control-plane-identity", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatal("Operator must not read the identity Secret via Kubernetes")
	}
	exerciseCore(t, binary, namespace, kube, operatorKube, false, false)
}

// TestOfflineCore uses a fake watch API and a real local production-mode Core.
func TestOfflineCore(t *testing.T) {
	binary := os.Getenv("INFERBRAID_TEST_CORE_BINARY")
	if binary == "" {
		t.Skip("requires a locally built Core binary")
	}
	for _, mode := range []string{"merged", "split"} {
		t.Run(mode, func(t *testing.T) {
			kube := testKubeWithPods(t)
			exerciseCore(t, binary, adminv1.DefaultNamespace, kube, kube, true, mode == "split")
		})
	}
}

// Drop the initial and removal acknowledgments after Core has handled each POST.
type releaseFaults struct {
	base  http.RoundTripper
	posts atomic.Int32
	lost  atomic.Int32
	last  atomic.Pointer[adminclient.InventoryReleaseRequest]
}

func (l *releaseFaults) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := l.base.RoundTrip(req)
	if req.Method == http.MethodPost && req.URL.Path == "/admin/v1/releases" {
		n := l.posts.Add(1)
		if err == nil && resp.StatusCode/100 == 2 {
			body, readErr := req.GetBody()
			if readErr != nil {
				_ = resp.Body.Close()
				return nil, readErr
			}
			defer body.Close()
			var request adminclient.InventoryReleaseRequest
			if readErr := json.NewDecoder(body).Decode(&request); readErr != nil {
				_ = resp.Body.Close()
				return nil, readErr
			}
			l.last.Store(&request)
			if n == 1 || n == 3 {
				_ = resp.Body.Close()
				l.lost.Add(1)
				return nil, io.ErrUnexpectedEOF
			}
		}
	}
	return resp, err
}

func exerciseCore(t *testing.T, binary, namespace string, kube, operatorKube dynamic.Interface, simulated, split bool) {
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
	endpoint := "http://" + adminAddr
	client := &http.Client{Transport: http.DefaultTransport}
	args := []string{"serve", "--production", "--admin-listen=" + adminAddr,
		"--store=sqlite://" + filepath.Join(dir, "local.db"), "--release-group=" + namespace,
		"--admin-token-file=" + adminTokenPath, "--operator-token-file=" + tokenPath, "--allow-loopback"}
	var dpArgs []string
	if split {
		endpoint = "https://" + adminAddr
		controlAddr := reserveLoopback(t)
		cpTLS, dpTLS, mtls := splitIdentities(t, dir, namespace)
		client = mtls
		args = append(args, "--mode=cp", "--service-id=cp-1", "--control-listen="+controlAddr)
		args = append(args, cpTLS...)
		dpArgs = append([]string{"serve", "--production", "--mode=dp", "--service-id=dp-1", "--control-url=https://" + controlAddr, "--release-group=" + namespace, "--listen=" + dataAddr, "--allow-loopback", "--store=sqlite://" + filepath.Join(dir, "dp-unused.db")}, dpTLS...)
	} else {
		args = append(args, "--mode=merged", "--listen="+dataAddr)
	}
	launch := func(argv []string) func() {
		procCtx, terminate := context.WithCancel(ctx)
		// #nosec G702 -- Opt-in test-owned binary and loopback flags.
		proc := exec.CommandContext(procCtx, binary, argv...)
		proc.Stderr = os.Stderr
		if err := proc.Start(); err != nil {
			terminate()
			t.Fatal(err)
		}
		return func() { terminate(); _ = proc.Wait() }
	}
	stopCore := launch(args)
	defer func() { stopCore() }()
	if split {
		stopDP := launch(dpArgs)
		defer stopDP()
	}
	token, err := readToken(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	client.Timeout = 2 * time.Second
	fault := &releaseFaults{base: client.Transport}
	if simulated {
		client.Transport = fault
	}
	admin, err := adminclient.New(adminclient.Config{
		Endpoint: endpoint, BearerToken: token, HTTPClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, err := admin.GetReleaseGroup(ctx, namespace); return err == nil })
	control := newController(config{grants: testGrants(), watchNamespace: namespace, releaseGroup: namespace}, operatorKube, admin, 100*time.Millisecond)
	done := make(chan struct{})
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { defer close(done); control.Run(runCtx) }()
	defer func() { cancel(); <-done }()
	entry := kube.Resource(v1alpha1.GroupVersion.WithResource("entries")).Namespace(namespace)
	waitFor(t, func() bool {
		value, err := entry.Get(ctx, "chat", metav1.GetOptions{})
		if err != nil || !control.Ready() || !conditionMatches(t, value, "Accepted", metav1.ConditionTrue, 1) {
			return false
		}
		view, err := admin.GetReleaseGroup(ctx, namespace)
		if err != nil || view.CommittedRevision == "" {
			return false
		}
		if view.Admission.AdmittedMembers == 0 {
			// Scoped status may omit all members. Commit alone cannot prove admission.
			return conditionMatches(t, value, "Programmed", metav1.ConditionFalse, 1)
		}
		return conditionMatches(t, value, "Programmed", metav1.ConditionTrue, 1)
	})
	if simulated && (fault.lost.Load() != 1 || fault.posts.Load() != 1) {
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
	waitReady := func() {
		waitFor(t, func() bool {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+dataAddr+"/readyz", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				return false
			}
			defer response.Body.Close()
			return response.StatusCode == http.StatusOK
		})
	}
	waitReady()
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
		if view.Admission.AdmittedMembers == 0 {
			waitReady()
			return callGateway(ctx, callerToken, http.StatusOK) == "new", nil
		}
		if view.Admission.AppliedMembers == view.Admission.AdmittedMembers {
			return callGateway(ctx, callerToken, http.StatusOK) == "new", nil
		}
		return false, nil
	}); err != nil {
		t.Fatalf("new Secret did not reach the mock upstream: %v", err)
	}
	cred, err := operatorKube.Resource(v1alpha1.GroupVersion.WithResource("credentials")).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil || len(cred.Items) != 1 {
		t.Fatal("expected one Credential")
	}
	encoded, err := json.Marshal(cred.Items[0].Object["status"])
	if err != nil {
		t.Fatal(err)
	}
	for _, material := range []string{"Bearer fake-old", "Bearer fake-new", operatorToken} {
		if strings.Contains(string(encoded), material) || strings.Contains(string(encoded), base64.StdEncoding.EncodeToString([]byte(material))) {
			t.Fatal("Credential status leaked material")
		}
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
		removal := fault.last.Load()
		if fault.posts.Load() != 3 || fault.lost.Load() != 2 || removal == nil || len(removal.Selections) != 4 || len(removal.Inventory.Removed) != 1 || removal.Inventory.Removed[0].Name != "unused@v1" {
			t.Fatalf("expected one explicit removal without duplicate POST, got %d POSTs and %+v", fault.posts.Load(), removal)
		}
		original, err := admin.GetReleaseByRequest(ctx, namespace, removal.RequestID)
		if err != nil || original.ID == "" {
			t.Fatalf("missing removal receipt: %v", err)
		}
		beforeRestart, err := admin.GetReleaseInventory(ctx, namespace)
		if err != nil || beforeRestart.BaseRevision != original.CandidateRevision || len(beforeRestart.Objects) != 5 {
			t.Fatalf("invalid removal inventory: %v", err)
		}
		// Reopen the same test-owned database with no process-local state.
		stopCore()
		oldAdmin := admin
		const rotated = "fixture-rotated-operator-token"
		if err := os.WriteFile(tokenPath, []byte(rotated), 0600); err != nil {
			t.Fatal(err)
		}
		admin, err = adminclient.New(adminclient.Config{Endpoint: endpoint, BearerToken: rotated, HTTPClient: client})
		if err != nil {
			t.Fatal(err)
		}
		if split {
			flags := offlineWitness(t, ctx, binary, dir, namespace)
			stopCore = launch(args)
			checkCPReady(t, ctx, client, endpoint, http.StatusServiceUnavailable)
			_, err = admin.GetReleaseByRequest(ctx, namespace, removal.RequestID)
			var rejected *adminv1.APIError
			if !errors.As(err, &rejected) || rejected.Status != http.StatusUnauthorized {
				t.Fatalf("expected unwitnessed Operator rejection, got %v", err)
			}
			stopCore()
			args = append(args, flags...)
		}
		stopCore = launch(args)
		if split {
			checkCPReady(t, ctx, client, endpoint, http.StatusOK)
		}
		waitFor(t, func() bool {
			found, err := admin.GetReleaseByRequest(ctx, namespace, removal.RequestID)
			if err != nil || found.ID != original.ID || found.PlanDigest != original.PlanDigest || found.CandidateRevision != original.CandidateRevision {
				return false
			}
			inventory, err := admin.GetReleaseInventory(ctx, namespace)
			return err == nil && inventory.BaseRevision == original.CandidateRevision && slices.Equal(inventory.Objects, beforeRestart.Objects)
		})
		_, err = oldAdmin.GetReleaseInventory(ctx, namespace)
		var denied *adminv1.APIError
		if !errors.As(err, &denied) || (denied.Status != 401 && denied.Status != 403) {
			t.Fatalf("old token not denied: %v", err)
		}
		draft, err := admin.GetEntry(ctx, namespace, "chat")
		if err != nil {
			t.Fatal(err)
		}
		_, err = oldAdmin.PutEntryWithAuthMode(adminclient.WithCRDSource(ctx, "fixture-chat", "2"), namespace, "chat", draft.Meta.Revision, draft.Spec, draft.AuthMode)
		if !errors.As(err, &denied) || (denied.Status != 401 && denied.Status != 403) {
			t.Fatal("old writer was not rejected")
		}
		current, err := admin.GetEntry(ctx, namespace, "chat")
		if err != nil || current.Meta.Revision != draft.Meta.Revision {
			t.Fatal("revoked writer changed draft")
		}
		waitReady()
		restarted := newController(config{grants: testGrants(), watchNamespace: namespace, releaseGroup: namespace}, operatorKube, admin, 100*time.Millisecond)
		restartCtx, halt := context.WithCancel(ctx)
		stopped := make(chan struct{})
		go func() { defer close(stopped); restarted.Run(restartCtx) }()
		defer func() { halt(); <-stopped }()
		waitFor(t, func() bool {
			if !restarted.Ready() {
				return false
			}
			latest := fault.last.Load()
			view, err := admin.GetReleaseGroup(ctx, namespace)
			if err != nil || view.CommittedRevision == original.CandidateRevision || latest == nil || latest.RequestID == removal.RequestID {
				return false
			}
			receipt, err := admin.GetReleaseByRequest(ctx, namespace, latest.RequestID)
			return err == nil && receipt.CandidateRevision == view.CommittedRevision && receipt.PlanDigest == view.CommittedDigest
		})
		latest := fault.last.Load()
		if fault.posts.Load() != 4 || len(latest.Selections) != 4 || len(latest.Inventory.Removed) != 1 || latest.Inventory.Removed[0] != removal.Inventory.Removed[0] {
			t.Fatal("restarted Operator did not preserve the explicit removal")
		}
		checkRejectedChanges(t, ctx, admin, entry, namespace)
		halt()
		<-stopped
	}
	waitReady()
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
	_, err = admin.GetReleaseInventory(ctx, "outside")
	forbidden("outside group", err)
	_, err = admin.GetEntry(ctx, "outside", "chat")
	forbidden("outside namespace", err)
	forbidden("delete", admin.DeleteEntry(ctx, ns, "chat", draft.Meta.Revision))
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

func TestOperatorRoleBoundary(t *testing.T) {
	var roles int
	installLocalRBAC(t, "default", func(_, resource string, obj *unstructured.Unstructured) {
		if resource != "roles" {
			return
		}
		roles++
		rules, ok, err := unstructured.NestedSlice(obj.Object, "rules")
		if !ok || err != nil {
			t.Fatal("missing Role rules")
		}
		var secrets, status int
		for _, raw := range rules {
			rule := raw.(map[string]any)
			resources, _, _ := unstructured.NestedStringSlice(rule, "resources")
			verbs, _, _ := unstructured.NestedStringSlice(rule, "verbs")
			for _, r := range resources {
				switch r {
				case "secrets":
					secrets++
					names, _, _ := unstructured.NestedStringSlice(rule, "resourceNames")
					if len(names) != 1 || names[0] != "token" || len(verbs) != 1 || verbs[0] != "get" {
						t.Fatal("Secret grant widened")
					}
				case "entries/status", "modelroutes/status", "backendpools/status", "pluginversions/status", "credentials/status":
					status++
					if len(verbs) != 1 || verbs[0] != "update" {
						t.Fatal("unexpected status privileges")
					}
				case "entries", "modelroutes", "backendpools", "pluginversions", "credentials", "pods":
					for _, v := range verbs {
						if v != "list" && v != "watch" {
							t.Fatal("Operator may mutate declarations or workloads")
						}
					}
				default:
					t.Fatalf("unexpected Operator resource %s", r)
				}
			}
		}
		if secrets != 1 || status != 5 {
			t.Fatal("incomplete Role")
		}
	})
	if roles != 1 {
		t.Fatal("expected one Operator role")
	}
}
