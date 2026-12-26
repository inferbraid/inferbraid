package kubeclient

import (
	"context"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/watch"

	v1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"
	"github.com/inferbraid/inferbraid/operator/internal/controller"
)

var declarationKinds = []string{
	controller.KindCredential,
	controller.KindPluginVersion,
	controller.KindBackendPool,
	controller.KindEntry,
	controller.KindModelRoute,
}

func DeclarationKinds() []string {
	return append([]string(nil), declarationKinds...)
}

// ListDeclarations collects all pages. A failure never returns a partial set.
func (c *Client) ListDeclarations(ctx context.Context, namespace string) ([]controller.DeclarationSnapshot, error) {
	var snapshots []controller.DeclarationSnapshot
	for _, kind := range declarationKinds {
		options := metav1.ListOptions{Limit: 250}
		for {
			list, err := c.dynamic.Resource(resources[kind]).Namespace(namespace).List(ctx, options)
			if err != nil {
				return nil, fmt.Errorf("list %s in %s: %w", kind, namespace, err)
			}
			for i := range list.Items {
				item := &list.Items[i]
				if item.GetNamespace() != namespace || item.GetName() == "" || item.GetUID() == "" {
					return nil, fmt.Errorf("list returned an invalid %s identity", kind)
				}
				snapshot, err := declarationSnapshot(kind, item)
				if err != nil {
					return nil, fmt.Errorf("decode %s %s/%s: %w", kind, namespace, item.GetName(), err)
				}
				snapshots = append(snapshots, snapshot)
			}
			options.Continue = list.GetContinue()
			if options.Continue == "" {
				break
			}
		}
	}
	sort.SliceStable(snapshots, func(i, j int) bool {
		a, b := snapshots[i].Ref, snapshots[j].Ref
		return a.Kind < b.Kind || (a.Kind == b.Kind && a.Name < b.Name)
	})
	return snapshots, nil
}

// WatchDeclarations obtains a fresh Kubernetes resourceVersion before each
// watch. Callers also schedule a full repair whenever a watch reconnects.
func (c *Client) WatchDeclarations(ctx context.Context, namespace, kind string) (watch.Interface, error) {
	decls := c.dynamic.Resource(resources[kind]).Namespace(namespace)
	list, err := decls.List(ctx, metav1.ListOptions{Limit: 1})
	if err != nil {
		return nil, fmt.Errorf("list %s watch baseline: %w", kind, err)
	}
	stream, err := decls.Watch(ctx, metav1.ListOptions{
		ResourceVersion:     list.GetResourceVersion(),
		AllowWatchBookmarks: true,
	})
	if err != nil {
		return nil, fmt.Errorf("open %s watch: %w", kind, err)
	}
	return stream, nil
}

func declarationSnapshot(kind string, item *unstructured.Unstructured) (controller.DeclarationSnapshot, error) {
	snapshot := controller.DeclarationSnapshot{
		Ref: controller.ObjectRef{
			Namespace: item.GetNamespace(),
			Kind:      kind, Name: item.GetName(), UID: string(item.GetUID()), Generation: item.GetGeneration(),
		},
		ResourceVersion: item.GetResourceVersion(),
	}
	switch kind {
	case controller.KindEntry:
		snapshot.Entry = &v1alpha1.Entry{}
	case controller.KindModelRoute:
		snapshot.ModelRoute = &v1alpha1.ModelRoute{}
	case controller.KindBackendPool:
		snapshot.BackendPool = &v1alpha1.BackendPool{}
	case controller.KindPluginVersion:
		snapshot.PluginVersion = &v1alpha1.PluginVersion{}
	case controller.KindCredential:
		snapshot.Credential = &v1alpha1.Credential{}
	}
	object, _ := snapshot.Object()
	return snapshot, runtime.DefaultUnstructuredConverter.FromUnstructured(item.Object, object)
}

// DeclarationStatusWriter adapts the controller's writer to the CRD status subresource.
type DeclarationStatusWriter struct {
	Client *Client
}

func (w DeclarationStatusWriter) UpdateStatus(ctx context.Context, _ string, object any) error {
	value, ok := object.(runtime.Object)
	if !ok {
		return fmt.Errorf("status update requires a Kubernetes object")
	}
	return w.Client.UpdateStatus(ctx, value)
}

// SecretGrants binds each trusted Credential to one exact Secret key.
type SecretGrants map[string]v1alpha1.SecretKeyReference

func (g SecretGrants) Add(binding string) error {
	credential, ref, _ := strings.Cut(binding, "=")
	name, key, _ := strings.Cut(ref, ":")
	if len(validation.IsDNS1123Subdomain(credential)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 || len(validation.IsConfigMapKey(key)) != 0 || name == "inferbraid-operator-control-plane-identity" {
		return fmt.Errorf("expected Credential=Secret:key with a dedicated material Secret")
	}
	if _, ok := g[credential]; ok {
		return fmt.Errorf("duplicate Credential binding")
	}
	g[credential] = v1alpha1.SecretKeyReference{Name: name, Key: key}
	return nil
}

// SecretReader reads the one key named by a Credential without watching or
// listing plaintext Secrets. Its scope is the same single namespace as the CRDs.
type SecretReader struct {
	allowed   map[v1alpha1.SecretKeyReference]bool
	Client    *Client
	Namespace string
}

func NewSecretReader(client *Client, namespace string, grants SecretGrants) SecretReader {
	reader := SecretReader{Client: client, Namespace: namespace, allowed: make(map[v1alpha1.SecretKeyReference]bool, len(grants))}
	for _, ref := range grants {
		reader.allowed[ref] = true
	}
	return reader
}

func (s SecretReader) Authorized(namespace string) bool {
	return namespace != "" && namespace == s.Namespace
}

func (s SecretReader) Read(ctx context.Context, namespace, name, key string) ([]byte, error) {
	if !s.Authorized(namespace) {
		return nil, fmt.Errorf("cannot read Secret outside the Operator namespace")
	}
	if !s.allowed[v1alpha1.SecretKeyReference{Name: name, Key: key}] {
		return nil, fmt.Errorf("Secret key is outside the Operator grant")
	}
	secrets := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	secret, err := s.Client.dynamic.Resource(secrets).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if secret.GetNamespace() != namespace || secret.GetName() != name {
		return nil, fmt.Errorf("unexpected Secret identity")
	}
	encoded, exists, err := unstructured.NestedString(secret.Object, "data", key)
	if err != nil || !exists {
		return nil, fmt.Errorf("referenced Secret key is missing or invalid")
	}
	value, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		clear(value)
		return nil, fmt.Errorf("referenced Secret key has invalid encoding")
	}
	return value, nil
}
