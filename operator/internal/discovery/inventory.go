package discovery

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

// PodView is the Ready-pod projection used by selector discovery.
type PodView struct {
	UID       string
	Name      string
	Namespace string
	Labels    map[string]string
	Ready     bool
	IP        string
	// Generation is an instance generation (for example Pod UID or restart stamp).
	Generation string
	Port       int32
}

// EndpointSliceView is one EndpointSlice member used by service discovery.
type EndpointSliceView struct {
	UID         string
	Name        string
	Namespace   string
	ServiceName string
	AddressType string
	Ready       bool
	Addresses   []string
	PortName    string
	PortNumber  int32
	// TargetRefIdentity distinguishes per-replica targets from proxy aggregates.
	TargetRefIdentity string
	Generation        string
}

// BuildFromPods imports Ready pods matching the frozen selector and optional PD roles.
func BuildFromPods(source Source, pods []PodView) ([]ObservedEndpoint, error) {
	if source.Kind != SourceKindSelector {
		return nil, fmt.Errorf("BuildFromPods requires selector source")
	}
	out := make([]ObservedEndpoint, 0, len(pods))
	for _, pod := range pods {
		if !pod.Ready || pod.IP == "" {
			continue
		}
		if !labelsMatch(pod.Labels, source.Selector) {
			continue
		}
		role := pdRole(pod.Labels, source)
		capabilities := map[string]string{}
		if role != "" {
			capabilities["inferbraid.com/pdRole"] = role
			if source.PDGroupKey != "" {
				if group := pod.Labels[source.PDGroupKey]; group != "" {
					capabilities["inferbraid.com/pdGroup"] = group
				}
			}
		}
		generation := pod.Generation
		if generation == "" {
			generation = pod.UID
		}
		port := pod.Port
		if port <= 0 {
			port = source.PortNumber
		}
		address := pod.IP
		if port > 0 {
			address = net.JoinHostPort(pod.IP, strconv.Itoa(int(port)))
		}
		if source.Scheme != "" && !strings.Contains(address, "://") {
			address = source.Scheme + "://" + address
		}
		out = append(out, ObservedEndpoint{
			ID:           "pod:" + pod.UID,
			Generation:   generation,
			Address:      address,
			Selectable:   true,
			AddressMode:  source.AddressMode,
			Identity:     pod.UID,
			Capabilities: capabilities,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// BuildFromEndpointSlices imports Ready EndpointSlice addresses for a Service.
// TargetRefIdentity present => per-replica addressing; otherwise aggregated proxy.
func BuildFromEndpointSlices(source Source, slices []EndpointSliceView) ([]ObservedEndpoint, error) {
	if source.Kind != SourceKindService {
		return nil, fmt.Errorf("BuildFromEndpointSlices requires service source")
	}
	out := make([]ObservedEndpoint, 0)
	for _, slice := range slices {
		if slice.Namespace != source.Namespace || slice.ServiceName != source.ServiceName {
			continue
		}
		if !slice.Ready {
			continue
		}
		if source.PortName != "" && slice.PortName != "" && slice.PortName != source.PortName {
			continue
		}
		if source.PortNumber > 0 && slice.PortNumber > 0 && slice.PortNumber != source.PortNumber {
			continue
		}
		mode := source.AddressMode
		if slice.TargetRefIdentity == "" && mode == AddressModePerReplica {
			mode = AddressModeAggregatedProxy
		}
		if slice.TargetRefIdentity != "" {
			mode = AddressModePerReplica
		}
		port := slice.PortNumber
		if source.PortNumber > 0 {
			port = source.PortNumber
		}
		for index, raw := range slice.Addresses {
			address := raw
			if port > 0 && !hasPort(raw) {
				address = net.JoinHostPort(raw, strconv.Itoa(int(port)))
			}
			identity := slice.TargetRefIdentity
			if identity == "" {
				identity = slice.UID + ":" + strconv.Itoa(index)
			}
			generation := slice.Generation
			if generation == "" {
				generation = identity
			}
			out = append(out, ObservedEndpoint{
				ID:          "eps:" + slice.UID + ":" + strconv.Itoa(index),
				Generation:  generation,
				Address:     address,
				Selectable:  true,
				AddressMode: mode,
				Identity:    identity,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func pdRole(labels map[string]string, source Source) string {
	if len(source.Prefill) > 0 && labelsMatch(labels, source.Prefill) {
		return "prefill"
	}
	if len(source.Decode) > 0 && labelsMatch(labels, source.Decode) {
		return "decode"
	}
	return ""
}

func labelsMatch(labels, want map[string]string) bool {
	if len(want) == 0 {
		return false
	}
	for key, value := range want {
		if labels[key] != value {
			return false
		}
	}
	return true
}

func hasPort(address string) bool {
	_, _, err := net.SplitHostPort(address)
	return err == nil || strings.Count(address, ":") > 1 && strings.HasPrefix(address, "[")
}
