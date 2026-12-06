package kubeclient

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/internal/discovery"
)

var podsResource = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

// WatchPods watches Pods within a single authorized namespace.
func (c *Client) WatchPods(ctx context.Context, namespace string) (watch.Interface, error) {
	pods := c.dynamic.Resource(podsResource).Namespace(namespace)
	list, err := pods.List(ctx, metav1.ListOptions{Limit: 1})
	if err != nil {
		return nil, fmt.Errorf("list pods watch baseline in %s: %w", namespace, err)
	}
	stream, err := pods.Watch(ctx, metav1.ListOptions{
		ResourceVersion:     list.GetResourceVersion(),
		AllowWatchBookmarks: true,
	})
	if err != nil {
		return nil, fmt.Errorf("open pods watch in %s: %w", namespace, err)
	}
	return stream, nil
}

// PodObserver reads Ready Pods matching a BackendPool's label selector within
// the single authorized namespace.
type PodObserver struct {
	Client    *Client
	Namespace string
}

// Observe lists matching Pods and projects Ready, non-terminating Pods into
// normalized ObservedEndpoints.
func (o PodObserver) Observe(
	ctx context.Context,
	source discovery.Source,
	_ []adminv1.Endpoint,
) ([]discovery.ObservedEndpoint, error) {
	if o.Client == nil || o.Client.dynamic == nil {
		return nil, fmt.Errorf("pod observer client is not configured")
	}
	if source.Kind != discovery.SourceKindSelector {
		return nil, fmt.Errorf("pod observer does not support discovery source %q", source.Kind)
	}
	if source.Namespace != o.Namespace || o.Namespace == "" {
		return nil, fmt.Errorf("pod discovery namespace %q is outside authorized namespace %q", source.Namespace, o.Namespace)
	}
	selector := formatLabelSelector(source.Selector)
	if selector == "" {
		return nil, fmt.Errorf("pod discovery requires a non-empty label selector")
	}
	if source.PortNumber <= 0 && strings.TrimSpace(source.PortName) == "" {
		return nil, fmt.Errorf("pod discovery requires port or portName")
	}

	pods := o.Client.dynamic.Resource(podsResource).Namespace(o.Namespace)
	options := metav1.ListOptions{LabelSelector: selector, Limit: 250}
	var views []discovery.PodView
	for {
		list, err := pods.List(ctx, options)
		if err != nil {
			return nil, fmt.Errorf("list pods matching %q in %s: %w", selector, o.Namespace, err)
		}
		for i := range list.Items {
			view, ok := podViewFromUnstructured(&list.Items[i], source)
			if !ok {
				continue
			}
			views = append(views, view)
		}
		options.Continue = list.GetContinue()
		if options.Continue == "" {
			break
		}
	}
	if source.Scheme == "" {
		source.Scheme = "http"
	}
	return discovery.BuildFromPods(source, views)
}

func podViewFromUnstructured(item *unstructured.Unstructured, source discovery.Source) (discovery.PodView, bool) {
	if item == nil || item.GetDeletionTimestamp() != nil {
		return discovery.PodView{}, false
	}
	phase, _, _ := unstructured.NestedString(item.Object, "status", "phase")
	if phase != "Running" {
		return discovery.PodView{}, false
	}
	ip, _, _ := unstructured.NestedString(item.Object, "status", "podIP")
	if strings.TrimSpace(ip) == "" {
		return discovery.PodView{}, false
	}
	if !podReady(item) {
		return discovery.PodView{}, false
	}
	port := source.PortNumber
	if port <= 0 {
		port = namedContainerPort(item, source.PortName)
	}
	if port <= 0 {
		return discovery.PodView{}, false
	}
	uid := string(item.GetUID())
	if uid == "" {
		uid = item.GetName()
	}
	return discovery.PodView{
		UID:        uid,
		Name:       item.GetName(),
		Namespace:  item.GetNamespace(),
		Labels:     item.GetLabels(),
		Ready:      true,
		IP:         strings.TrimSpace(ip),
		Generation: uid,
		Port:       port,
	}, true
}

func podReady(item *unstructured.Unstructured) bool {
	conditions, found, err := unstructured.NestedSlice(item.Object, "status", "conditions")
	if err != nil || !found {
		return false
	}
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		condType, _ := cond["type"].(string)
		condStatus, _ := cond["status"].(string)
		if condType == "Ready" {
			return condStatus == "True"
		}
	}
	return false
}

func namedContainerPort(item *unstructured.Unstructured, portName string) int32 {
	portName = strings.TrimSpace(portName)
	if portName == "" {
		return 0
	}
	containers, found, err := unstructured.NestedSlice(item.Object, "spec", "containers")
	if err != nil || !found {
		return 0
	}
	for _, rawContainer := range containers {
		container, ok := rawContainer.(map[string]any)
		if !ok {
			continue
		}
		ports, ok := container["ports"].([]any)
		if !ok {
			continue
		}
		for _, rawPort := range ports {
			portMap, ok := rawPort.(map[string]any)
			if !ok {
				continue
			}
			if name, _ := portMap["name"].(string); name != portName {
				continue
			}
			switch v := portMap["containerPort"].(type) {
			case int64:
				if v > 0 && v <= 65535 {
					return int32(v)
				}
			case float64:
				if v > 0 && v <= 65535 {
					return int32(v)
				}
			}
		}
	}
	return 0
}

func formatLabelSelector(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, ",")
}

// PodEndpointFingerprint summarizes only the fields that affect endpoint
// discovery so unrelated Pod status updates do not trigger resync storms.
func PodEndpointFingerprint(obj runtime.Object) (uid string, fingerprint string, ok bool) {
	item, isUnstructured := obj.(*unstructured.Unstructured)
	if !isUnstructured || item == nil {
		return "", "", false
	}
	uid = string(item.GetUID())
	if uid == "" {
		uid = item.GetName()
	}
	phase, _, _ := unstructured.NestedString(item.Object, "status", "phase")
	ip, _, _ := unstructured.NestedString(item.Object, "status", "podIP")
	deleting := item.GetDeletionTimestamp() != nil
	ready := podReady(item)
	var b strings.Builder
	b.WriteString(phase)
	b.WriteByte('|')
	b.WriteString(ip)
	b.WriteByte('|')
	b.WriteString(strconv.FormatBool(ready))
	b.WriteByte('|')
	b.WriteString(strconv.FormatBool(deleting))
	b.WriteByte('|')
	b.WriteString(formatLabelSelector(item.GetLabels()))
	return uid, b.String(), true
}
