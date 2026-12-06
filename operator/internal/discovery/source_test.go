package discovery_test

import (
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/internal/discovery"
)

func TestParseSourceStaticAndSelector(t *testing.T) {
	static, err := discovery.ParseSource("ns", []adminv1.Endpoint{{
		ID: "a", Generation: "1", Address: "10.0.0.1:80", Selectable: true,
	}}, nil, "def-1")
	if err != nil || static.Kind != discovery.SourceKindStatic {
		t.Fatalf("static ParseSource() = %#v err=%v", static, err)
	}

	selector, err := discovery.ParseSource("ns", nil, map[string]string{
		discovery.AnnotationSource:      discovery.SourceKindSelector,
		discovery.AnnotationSelector:    "app=demo,tier=prod",
		discovery.AnnotationAddressMode: discovery.AddressModePerReplica,
		discovery.AnnotationPrefill:     "role=prefill",
		discovery.AnnotationDecode:      "role=decode",
		discovery.AnnotationPDGroupKey:  "pd-group",
	}, "def-2")
	if err != nil {
		t.Fatalf("selector ParseSource() error: %v", err)
	}
	if selector.Selector["app"] != "demo" || selector.Prefill["role"] != "prefill" {
		t.Fatalf("selector ParseSource() = %#v", selector)
	}
}

func TestBuildFromPodsAndEndpointSlicesDistinguishAddressModes(t *testing.T) {
	source := discovery.Source{
		Kind:        discovery.SourceKindSelector,
		Namespace:   "ai",
		Selector:    map[string]string{"app": "model"},
		AddressMode: discovery.AddressModePerReplica,
		PDGroupKey:  "pd-group",
		Prefill:     map[string]string{"role": "prefill"},
	}
	pods, err := discovery.BuildFromPods(source, []discovery.PodView{
		{UID: "pod-1", Ready: true, IP: "10.0.0.1", Port: 8080, Labels: map[string]string{"app": "model", "role": "prefill", "pd-group": "g1"}, Generation: "gen-1"},
		{UID: "pod-2", Ready: false, IP: "10.0.0.2", Labels: map[string]string{"app": "model"}},
	})
	if err != nil || len(pods) != 1 || pods[0].AddressMode != discovery.AddressModePerReplica {
		t.Fatalf("BuildFromPods() = %#v err=%v", pods, err)
	}
	if pods[0].Capabilities["inferbraid.com/pdRole"] != "prefill" {
		t.Fatalf("missing pd role: %#v", pods[0])
	}

	service := discovery.Source{
		Kind:        discovery.SourceKindService,
		Namespace:   "ai",
		ServiceName: "model",
		PortName:    "http",
		AddressMode: discovery.AddressModePerReplica,
	}
	slices, err := discovery.BuildFromEndpointSlices(service, []discovery.EndpointSliceView{
		{
			UID: "slice-1", Namespace: "ai", ServiceName: "model", Ready: true,
			PortName: "http", PortNumber: 80, Addresses: []string{"10.0.0.9"},
		},
		{
			UID: "slice-2", Namespace: "ai", ServiceName: "model", Ready: true,
			PortName: "http", PortNumber: 80, Addresses: []string{"10.0.0.10"},
			TargetRefIdentity: "pod-10", Generation: "g10",
		},
	})
	if err != nil || len(slices) != 2 {
		t.Fatalf("BuildFromEndpointSlices() = %#v err=%v", slices, err)
	}
	modes := map[string]string{}
	for _, endpoint := range slices {
		modes[endpoint.ID] = endpoint.AddressMode
	}
	if modes["eps:slice-1:0"] != discovery.AddressModeAggregatedProxy {
		t.Fatalf("expected aggregated proxy for service VIP member, got %#v", modes)
	}
	if modes["eps:slice-2:0"] != discovery.AddressModePerReplica {
		t.Fatalf("expected per-replica for targetRef member, got %#v", modes)
	}
}
