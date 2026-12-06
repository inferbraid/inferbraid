package translate_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	operatorv1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"
	"github.com/inferbraid/inferbraid/operator/internal/translate"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestEntryMatchesAdminDeclaration(t *testing.T) {
	spec := adminv1.EntrySpec{
		ReleaseGroup: "production",
		Listener:     "public",
		Host:         "api.example.com",
		PathPrefix:   "/v1",
		MatchMode:    "prefix",
		Protocol:     adminv1.PluginMount{Active: "openai@v1"},
		PrimaryAuth:  &adminv1.PluginMount{Active: "api-key@builtin"},
	}
	object := &operatorv1alpha1.Entry{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:  "team-a",
			Name:       "chat",
			UID:        types.UID("entry-uid"),
			Generation: 7,
		},
		Spec: operatorv1alpha1.EntrySpec{EntrySpec: spec, AuthMode: operatorv1alpha1.EntryAuthModePublic},
	}

	got := translate.Entry(object)
	want := adminv1.Entry{
		Meta: adminv1.ResourceMeta{
			Namespace: "team-a",
			Name:      "chat",
			UID:       "entry-uid",
			Source: adminv1.Source{
				Kind:       translate.SourceKind,
				ExternalID: "entry-uid",
				Generation: "7",
			},
		},
		Spec:     spec,
		AuthMode: "public",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Entry() mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func TestModelRouteCarriesEntryIdentity(t *testing.T) {
	spec := adminv1.ModelRouteSpec{
		Model:       "chat",
		OperationID: "chat.v1",
		Targets:     []adminv1.RouteTarget{{Pool: "primary", Weight: 100}},
	}
	object := &operatorv1alpha1.ModelRoute{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "chat", UID: "route-uid", Generation: 3},
		Spec: operatorv1alpha1.ModelRouteSpec{
			EntryRef:       "gateway",
			ModelRouteSpec: spec,
		},
	}

	got := translate.ModelRoute(object)
	if got.EntryID != "gateway" || !reflect.DeepEqual(got.Spec, spec) {
		t.Fatalf("ModelRoute() lost logical identity or spec: %#v", got)
	}
}

func TestPoolAndPluginVersionMatchAdminDeclarations(t *testing.T) {
	poolSpec := adminv1.BackendPoolSpec{
		Kind:     "external",
		Protocol: adminv1.PluginMount{Active: "openai@v1"},
		Capabilities: map[string]string{
			"operation": "chat.v1",
		},
	}
	pool := &operatorv1alpha1.BackendPool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:  "team-a",
			Name:       "external",
			UID:        "pool-uid",
			Generation: 4,
		},
		Spec: poolSpec,
	}
	if got := translate.BackendPool(pool); !reflect.DeepEqual(got.Spec, poolSpec) {
		t.Fatalf("BackendPool() spec = %#v", got.Spec)
	}

	pluginSpec := adminv1.PluginVersionSpec{
		Version:          "v1",
		Category:         "protocol",
		Carrier:          "builtin",
		ImplementationID: "openai",
		Stages:           []string{"decode", "encode"},
	}
	plugin := &operatorv1alpha1.PluginVersion{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:  "team-a",
			Name:       "openai",
			UID:        "plugin-uid",
			Generation: 2,
		},
		Spec: pluginSpec,
	}
	if got := translate.PluginVersion(plugin); !reflect.DeepEqual(got.Spec, pluginSpec) {
		t.Fatalf("PluginVersion() spec = %#v", got.Spec)
	}
}

func TestCredentialReadsOnlyAuthorizedSameNamespaceSecret(t *testing.T) {
	reader := &recordingSecretReader{material: []byte("secret-value")}
	translator := translate.CredentialTranslator{
		Secrets:    reader,
		Authorizer: namespaceAuthorizer{"team-a": true},
	}
	object := &operatorv1alpha1.Credential{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "upstream"},
		Spec: operatorv1alpha1.CredentialSpec{
			SecretRef: operatorv1alpha1.SecretKeyReference{Name: "upstream-secret", Key: "token"},
			Metadata:  map[string]string{"provider": "example"},
		},
	}

	got, err := translator.Translate(context.Background(), object)
	if err != nil {
		t.Fatalf("Translate() error: %v", err)
	}
	if string(got.Material) != "secret-value" || !reflect.DeepEqual(got.Metadata, object.Spec.Metadata) {
		t.Fatalf("Translate() = %#v", got)
	}
	if reader.namespace != "team-a" || reader.name != "upstream-secret" || reader.key != "token" {
		t.Fatalf("secret read escaped object scope: %#v", reader)
	}
}

func TestCredentialRejectsUnauthorizedNamespaceWithoutReadingSecret(t *testing.T) {
	reader := &recordingSecretReader{material: []byte("must-not-be-read")}
	translator := translate.CredentialTranslator{
		Secrets:    reader,
		Authorizer: namespaceAuthorizer{},
	}
	object := &operatorv1alpha1.Credential{
		ObjectMeta: metav1.ObjectMeta{Namespace: "forbidden", Name: "upstream"},
		Spec: operatorv1alpha1.CredentialSpec{
			SecretRef: operatorv1alpha1.SecretKeyReference{Name: "secret", Key: "token"},
		},
	}

	_, err := translator.Translate(context.Background(), object)
	if !errors.Is(err, translate.ErrSecretScopeDenied) {
		t.Fatalf("Translate() error = %v, want ErrSecretScopeDenied", err)
	}
	if reader.calls != 0 {
		t.Fatalf("unauthorized secret was read %d times", reader.calls)
	}
}

type namespaceAuthorizer map[string]bool

func (a namespaceAuthorizer) Authorized(namespace string) bool {
	return a[namespace]
}

type recordingSecretReader struct {
	calls                int
	namespace, name, key string
	material             []byte
}

func (r *recordingSecretReader) Read(
	_ context.Context,
	namespace, name, key string,
) ([]byte, error) {
	r.calls++
	r.namespace, r.name, r.key = namespace, name, key
	return append([]byte(nil), r.material...), nil
}
