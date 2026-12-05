// Package controller implements InferBraid Operator reconcile and release batching.
package controller

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/runtime"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	operatorv1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"
	"github.com/inferbraid/inferbraid/operator/internal/discovery"
	"github.com/inferbraid/inferbraid/operator/internal/translate"
)

// Kind names for mirrored declarations.
const (
	KindEntry         = "Entry"
	KindModelRoute    = "ModelRoute"
	KindBackendPool   = "BackendPool"
	KindPluginVersion = "PluginVersion"
	KindCredential    = "Credential"
)

// ObjectRef identifies one Kubernetes declaration generation.
type ObjectRef struct {
	Namespace  string
	Kind       string
	Name       string
	UID        string
	Generation int64
}

// DeclarationSnapshot is the translate+Admin input for one object.
type DeclarationSnapshot struct {
	Ref             ObjectRef
	ResourceVersion string
	Entry           *operatorv1alpha1.Entry
	ModelRoute      *operatorv1alpha1.ModelRoute
	BackendPool     *operatorv1alpha1.BackendPool
	PluginVersion   *operatorv1alpha1.PluginVersion
	Credential      *operatorv1alpha1.Credential
}

// Object returns the Kubernetes object and its declaration status.
func (s DeclarationSnapshot) Object() (runtime.Object, *operatorv1alpha1.DeclarationStatus) {
	switch s.Ref.Kind {
	case KindEntry:
		return s.Entry, &s.Entry.Status
	case KindModelRoute:
		return s.ModelRoute, &s.ModelRoute.Status
	case KindBackendPool:
		return s.BackendPool, &s.BackendPool.Status
	case KindPluginVersion:
		return s.PluginVersion, &s.PluginVersion.Status
	case KindCredential:
		return s.Credential, &s.Credential.Status
	default:
		return nil, nil
	}
}

// StatusWriter persists DeclarationStatus onto a CRD status subresource.
type StatusWriter interface {
	UpdateStatus(ctx context.Context, kind string, object any) error
}

// AdminMirror is the Admin surface used for declaration upsert and release.
type AdminMirror interface {
	PutEntryWithAuthMode(ctx context.Context, namespace, name, ifMatch string, spec adminv1.EntrySpec, authMode string) (adminv1.Entry, error)
	GetEntry(ctx context.Context, namespace, name string) (adminv1.Entry, error)
	DeleteEntry(ctx context.Context, namespace, name, ifMatch string) error

	PutRoute(ctx context.Context, namespace, entryID, routeKey, ifMatch string, spec adminv1.ModelRouteSpec) (adminv1.ModelRoute, error)
	GetRoute(ctx context.Context, namespace, entryID, routeKey string) (adminv1.ModelRoute, error)
	DeleteRoute(ctx context.Context, namespace, entryID, routeKey, ifMatch string) error

	PutPool(ctx context.Context, namespace, name, ifMatch string, spec adminv1.BackendPoolSpec) (adminv1.BackendPool, error)
	GetPool(ctx context.Context, namespace, name string) (adminv1.BackendPool, error)
	DeletePool(ctx context.Context, namespace, name, ifMatch string) error

	PutPluginVersion(ctx context.Context, namespace, name, version, ifMatch string, spec adminv1.PluginVersionSpec) (adminv1.PluginVersion, error)
	GetPluginVersion(ctx context.Context, namespace, name, version string) (adminv1.PluginVersion, error)
	DeletePluginVersion(ctx context.Context, namespace, name, version, ifMatch string) error

	PutCredential(ctx context.Context, namespace, name, ifMatch string, in adminv1.CredentialWrite) (adminv1.Credential, error)
	GetCredential(ctx context.Context, namespace, name string) (adminv1.Credential, error)
	DeleteCredential(ctx context.Context, namespace, name, ifMatch string) error

	CreateRelease(ctx context.Context, in adminv1.ReleaseRequest) (adminv1.Release, error)
	GetRelease(ctx context.Context, id string) (adminv1.Release, error)
}

// SecretMaterialReader reads authorized Secret bytes for Credential projection.
type SecretMaterialReader interface {
	translate.SecretReader
	translate.SecretAuthorizer
}

// EndpointObserver gathers Ready endpoints for a frozen discovery Source.
type EndpointObserver interface {
	Observe(ctx context.Context, source discovery.Source, static []adminv1.Endpoint) ([]discovery.ObservedEndpoint, error)
}

// Clock abstracts time for deterministic tests.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now().UTC() }
