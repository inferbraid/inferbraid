// Package kubeclient provides the Operator's Kubernetes declaration client.
package kubeclient

import (
	"context"
	"fmt"
	"strings"

	operatorv1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var resources = map[string]schema.GroupVersionResource{
	"Entry":         operatorv1alpha1.GroupVersion.WithResource("entries"),
	"ModelRoute":    operatorv1alpha1.GroupVersion.WithResource("modelroutes"),
	"BackendPool":   operatorv1alpha1.GroupVersion.WithResource("backendpools"),
	"PluginVersion": operatorv1alpha1.GroupVersion.WithResource("pluginversions"),
	"Credential":    operatorv1alpha1.GroupVersion.WithResource("credentials"),
}

type Client struct {
	dynamic dynamic.Interface
}

func New(client dynamic.Interface) *Client {
	return &Client{dynamic: client}
}

func (c *Client) Create(ctx context.Context, object runtime.Object) error {
	value, resource, namespace, err := prepare(object)
	if err != nil {
		return err
	}
	created, err := c.dynamic.Resource(resource).Namespace(namespace).Create(
		ctx,
		value,
		metav1.CreateOptions{},
	)
	if err != nil {
		return fmt.Errorf("create %s %s/%s: %w", value.GetKind(), namespace, value.GetName(), err)
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(created.Object, object); err != nil {
		return fmt.Errorf("decode created %s: %w", value.GetKind(), err)
	}
	return nil
}

func (c *Client) Get(
	ctx context.Context,
	namespace, kind, name string,
	output runtime.Object,
) error {
	resource, err := resourceFor(kind)
	if err != nil {
		return err
	}
	value, err := c.dynamic.Resource(resource).Namespace(namespace).Get(
		ctx,
		name,
		metav1.GetOptions{},
	)
	if err != nil {
		return fmt.Errorf("get %s %s/%s: %w", kind, namespace, name, err)
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(value.Object, output); err != nil {
		return fmt.Errorf("decode %s %s/%s: %w", kind, namespace, name, err)
	}
	return nil
}

func (c *Client) UpdateStatus(ctx context.Context, object runtime.Object) error {
	value, resource, namespace, err := prepare(object)
	if err != nil {
		return err
	}
	updated, err := c.dynamic.Resource(resource).Namespace(namespace).UpdateStatus(
		ctx,
		value,
		metav1.UpdateOptions{},
	)
	if err != nil {
		return fmt.Errorf("update %s status %s/%s: %w", value.GetKind(), namespace, value.GetName(), err)
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(updated.Object, object); err != nil {
		return fmt.Errorf("decode updated %s status: %w", value.GetKind(), err)
	}
	return nil
}

func prepare(
	object runtime.Object,
) (*unstructured.Unstructured, schema.GroupVersionResource, string, error) {
	accessor, err := meta.Accessor(object)
	if err != nil {
		return nil, schema.GroupVersionResource{}, "", fmt.Errorf("read object metadata: %w", err)
	}
	kind := object.GetObjectKind().GroupVersionKind().Kind
	if kind == "" {
		kind = strings.TrimPrefix(fmt.Sprintf("%T", object), "*v1alpha1.")
	}
	resource, err := resourceFor(kind)
	if err != nil {
		return nil, schema.GroupVersionResource{}, "", err
	}
	value, err := runtime.DefaultUnstructuredConverter.ToUnstructured(object)
	if err != nil {
		return nil, schema.GroupVersionResource{}, "", fmt.Errorf("encode %s: %w", kind, err)
	}
	value["apiVersion"] = operatorv1alpha1.GroupVersion.String()
	value["kind"] = kind
	return &unstructured.Unstructured{Object: value}, resource, accessor.GetNamespace(), nil
}

func resourceFor(kind string) (schema.GroupVersionResource, error) {
	resource, ok := resources[kind]
	if !ok {
		return schema.GroupVersionResource{}, fmt.Errorf("unsupported InferBraid kind %q", kind)
	}
	return resource, nil
}
