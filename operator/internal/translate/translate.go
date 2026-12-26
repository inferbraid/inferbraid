// Package translate maps Kubernetes declarations to the public Admin DTOs.
package translate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	operatorv1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const SourceKind = "crd"

var ErrSecretScopeDenied = errors.New("secret scope is not authorized")

type SecretReader interface {
	Read(ctx context.Context, namespace, name, key string) ([]byte, error)
}

type SecretAuthorizer interface {
	Authorized(namespace string) bool
}

type CredentialTranslator struct {
	Secrets    SecretReader
	Authorizer SecretAuthorizer
}

func Entry(object *operatorv1alpha1.Entry) adminv1.Entry {
	return adminv1.Entry{
		Meta:     resourceMeta(object.ObjectMeta),
		Spec:     object.Spec.EntrySpec,
		AuthMode: string(object.Spec.AuthMode),
	}
}

func ModelRoute(object *operatorv1alpha1.ModelRoute) adminv1.ModelRoute {
	return adminv1.ModelRoute{
		Meta:    resourceMeta(object.ObjectMeta),
		EntryID: object.Spec.EntryRef,
		Spec:    object.Spec.ModelRouteSpec,
	}
}

func BackendPool(object *operatorv1alpha1.BackendPool) adminv1.BackendPool {
	return adminv1.BackendPool{Meta: resourceMeta(object.ObjectMeta), Spec: object.Spec}
}

func PluginVersion(object *operatorv1alpha1.PluginVersion) adminv1.PluginVersion {
	return adminv1.PluginVersion{Meta: resourceMeta(object.ObjectMeta), Spec: object.Spec}
}

func (t CredentialTranslator) Translate(
	ctx context.Context,
	object *operatorv1alpha1.Credential,
) (adminv1.CredentialWrite, error) {
	if t.Authorizer == nil || !t.Authorizer.Authorized(object.Namespace) {
		return adminv1.CredentialWrite{}, fmt.Errorf(
			"%w: namespace %q",
			ErrSecretScopeDenied,
			object.Namespace,
		)
	}
	if t.Secrets == nil {
		return adminv1.CredentialWrite{}, errors.New("secret reader is not configured")
	}
	ref := object.Spec.SecretRef
	if ref.Name == "" || ref.Key == "" {
		return adminv1.CredentialWrite{}, errors.New("credential requires a secret name and key")
	}
	material, err := t.Secrets.Read(ctx, object.Namespace, ref.Name, ref.Key)
	if err != nil {
		return adminv1.CredentialWrite{}, fmt.Errorf("read credential secret: %w", err)
	}
	return adminv1.CredentialWrite{
		Material: material,
		Metadata: cloneMap(object.Spec.Metadata),
	}, nil
}

func resourceMeta(meta metav1.ObjectMeta) adminv1.ResourceMeta {
	return adminv1.ResourceMeta{
		Namespace: meta.Namespace,
		Name:      meta.Name,
		UID:       string(meta.UID),
		Source: adminv1.Source{
			Kind:       SourceKind,
			ExternalID: string(meta.UID),
			Generation: strconv.FormatInt(meta.Generation, 10),
		},
	}
}

func cloneMap(input map[string]string) map[string]string {
	return maps.Clone(input)
}
