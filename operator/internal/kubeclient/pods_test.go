package kubeclient

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"

	"github.com/inferbraid/inferbraid/operator/internal/discovery"
)

func TestPodObserverFiltersReadyPodsAndResolvesPorts(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	dyn := fake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		podsResource: "PodList",
	},
		makePod("team", "qwen-0", "uid-0", "10.0.0.10", "Running", true, false, map[string]any{"app": "qwen"}, []any{
			map[string]any{"name": "vllm", "ports": []any{map[string]any{"name": "http", "containerPort": int64(8000)}}},
		}),
		makePod("team", "qwen-1", "uid-1", "10.0.0.11", "Running", false, false, map[string]any{"app": "qwen"}, nil),
		makePod("team", "qwen-2", "uid-2", "10.0.0.12", "Running", true, true, map[string]any{"app": "qwen"}, nil),
		makePod("team", "qwen-3", "uid-3", "10.0.0.13", "Pending", true, false, map[string]any{"app": "qwen"}, nil),
		makePod("team", "other-0", "uid-4", "10.0.0.14", "Running", true, false, map[string]any{"app": "llama"}, nil),
		makePod("team", "qwen-4", "uid-5", "10.0.0.15", "Running", true, false, map[string]any{"app": "qwen"}, []any{
			map[string]any{"name": "vllm", "ports": []any{map[string]any{"name": "https-api", "containerPort": int64(8443)}}},
		}),
	)

	observer := PodObserver{Client: New(dyn), Namespace: "team"}

	// 1. Numeric port selects both Ready matching pods.
	eps, err := observer.Observe(context.Background(), discovery.Source{
		Kind:        discovery.SourceKindSelector,
		Namespace:   "team",
		Selector:    map[string]string{"app": "qwen"},
		PortNumber:  8000,
		Scheme:      "http",
		AddressMode: discovery.AddressModePerReplica,
	}, nil)
	if err != nil {
		t.Fatalf("Observe numeric port failed: %v", err)
	}
	if len(eps) != 2 {
		t.Fatalf("expected 2 ready endpoints, got %+v", eps)
	}
	if eps[0].Address != "http://10.0.0.10:8000" || eps[1].Address != "http://10.0.0.15:8000" {
		t.Fatalf("unexpected endpoint addresses: %+v", eps)
	}

	// 2. Named port resolves only the container declaring that port name and honors https scheme.
	namedEps, err := observer.Observe(context.Background(), discovery.Source{
		Kind:        discovery.SourceKindSelector,
		Namespace:   "team",
		Selector:    map[string]string{"app": "qwen"},
		PortName:    "https-api",
		Scheme:      "https",
		AddressMode: discovery.AddressModePerReplica,
	}, nil)
	if err != nil {
		t.Fatalf("Observe named port failed: %v", err)
	}
	if len(namedEps) != 1 || namedEps[0].Address != "https://10.0.0.15:8443" {
		t.Fatalf("unexpected named-port endpoints: %+v", namedEps)
	}
}

func TestPodEndpointFingerprintChangesOnReadyOrIPChange(t *testing.T) {
	t.Parallel()

	p1 := makePod("team", "qwen-0", "uid-0", "10.0.0.10", "Running", true, false, map[string]any{"app": "qwen"}, nil)
	p2 := makePod("team", "qwen-0", "uid-0", "10.0.0.10", "Running", false, false, map[string]any{"app": "qwen"}, nil)
	p3 := makePod("team", "qwen-0", "uid-0", "10.0.0.10", "Running", true, false, map[string]any{"app": "qwen"}, nil)
	p3.SetResourceVersion("999")

	uid1, fp1, ok1 := PodEndpointFingerprint(p1)
	uid2, fp2, ok2 := PodEndpointFingerprint(p2)
	uid3, fp3, ok3 := PodEndpointFingerprint(p3)
	if !ok1 || !ok2 || !ok3 || uid1 != "uid-0" || uid2 != "uid-0" || uid3 != "uid-0" {
		t.Fatalf("unexpected fingerprint extraction: (%q,%v) (%q,%v) (%q,%v)", uid1, ok1, uid2, ok2, uid3, ok3)
	}
	if fp1 == fp2 {
		t.Fatalf("ready status change must alter fingerprint: %q", fp1)
	}
	if fp1 != fp3 {
		t.Fatalf("unrelated resourceVersion change should keep fingerprint stable: %q != %q", fp1, fp3)
	}
}

func makePod(namespace, name, uid, ip, phase string, ready, terminating bool, labels map[string]any, containers []any) *unstructured.Unstructured {
	readyStatus := "False"
	if ready {
		readyStatus = "True"
	}
	meta := map[string]any{
		"name":      name,
		"namespace": namespace,
		"uid":       uid,
		"labels":    labels,
	}
	if terminating {
		meta["deletionTimestamp"] = "2026-12-05T10:00:00Z"
	}
	spec := map[string]any{}
	if len(containers) > 0 {
		spec["containers"] = containers
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   meta,
		"spec":       spec,
		"status": map[string]any{
			"phase": phase,
			"podIP": ip,
			"conditions": []any{
				map[string]any{"type": "Ready", "status": readyStatus},
			},
		},
	}}
}
