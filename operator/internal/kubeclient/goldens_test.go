package kubeclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
	"github.com/inferbraid/inferbraid/operator/internal/controller"
)

type fixtureSecret struct{ t *testing.T }

func (fixtureSecret) Authorized(ns string) bool { return ns == "team" }
func (s fixtureSecret) Read(_ context.Context, ns, name, key string) ([]byte, error) {
	if ns != "team" || name != "token" || key != "value" {
		s.t.Error("unexpected secret read")
	}
	return []byte("fake"), nil
}

// Literal inputs and expected HTTP bodies keep the contract independent of Go tags.
func TestDeclarationWireGoldens(t *testing.T) {
	const entry = `{"releaseGroup":"default","listener":"data","host":"example.com","pathPrefix":"/","matchMode":"by_model","protocol":{"active":"openai-chat@builtin"},"authMode":"public","primaryAuth":{"active":"api-key@builtin","config":{"flag":true}}}`
	const plugin = `{"version":"v1","category":"observer","carrier":"builtin","implementationId":"audit","stages":["Observe"]}`
	for _, tc := range []struct {
		kind, path, spec, want string
		invalid                []string
	}{
		{"Entry", "entries/x", entry, entry, []string{
			strings.Replace(entry, "by_model", "prefix", 1), strings.Replace(entry, "by_model", "exact", 1),
			strings.Replace(entry, `"authMode":"public",`, "", 1),
			strings.Split(entry, `,"primaryAuth"`)[0] + "}",
			strings.Replace(entry, "api-key@builtin", " ", 1),
		}},
		{"ModelRoute", "entries/chat/routes/x", `{"entryRef":"chat","operationId":"openai.chat","targets":[{"pool":"pool","weight":1}]}`, `{"operationId":"openai.chat","targets":[{"pool":"pool","weight":1}],"l1Pipeline":{}}`, []string{`{"operationId":"openai.chat","targets":[{"pool":"pool","weight":1}]}`}},
		{"BackendPool", "pools/x", `{"kind":"external","protocol":{"active":"openai-chat@builtin"}}`, `{"kind":"external","protocol":{"active":"openai-chat@builtin"},"l2Pipeline":{}}`, []string{`{"kind":"unknown","protocol":{"active":"openai-chat@builtin"}}`}},
		{"PluginVersion", "plugins/x/versions/v1", plugin, plugin, []string{strings.Replace(plugin, `"version":"v1",`, "", 1)}},
		{"Credential", "credentials/x", `{"secretRef":{"name":"token","key":"value"},"metadata":{"label":"test"}}`, `{"material":"ZmFrZQ==","metadata":{"label":"test"}}`, []string{`{"secretRef":{"name":"token"}}`}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			var calls atomic.Int32
			var wrongSource atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != "/admin/v1/namespaces/team/"+tc.path {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				if r.Method == http.MethodGet {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"code":"not_found"}`))
					return
				}
				if r.Method != http.MethodPut || r.Header.Get(adminv1.HeaderSourceKind) != "crd" || r.Header.Get(adminv1.HeaderSourceExternalID) != "uid" || r.Header.Get(adminv1.HeaderSourceGeneration) != "2" {
					t.Error("incorrect write provenance")
				}
				var got, want any
				if json.NewDecoder(r.Body).Decode(&got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("unexpected Admin body %#v", got)
				}
				if wrongSource.Load() {
					_, _ = w.Write([]byte(`{"meta":{"revision":"r3","source":{"kind":"crd","externalId":"another","generation":"2"}}}`))
					return
				}
				_, _ = w.Write([]byte(`{"meta":{"revision":"r2","source":{"kind":"crd","externalId":"uid","generation":"2"}}}`))
			}))
			defer server.Close()
			client, err := adminclient.New(adminclient.Config{Endpoint: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			rec := controller.NewReconciler(client, controller.Config{})
			rec.Secrets = fixtureSecret{t}
			decode := func(spec string) controller.DeclarationSnapshot {
				obj := &unstructured.Unstructured{}
				if err := obj.UnmarshalJSON([]byte(`{"apiVersion":"inferbraid.com/v1alpha1","kind":"` + tc.kind + `","metadata":{"namespace":"team","name":"x","uid":"uid","generation":2},"spec":` + spec + `}`)); err != nil {
					t.Fatal(err)
				}
				snapshot, err := declarationSnapshot(tc.kind, obj)
				if err != nil {
					t.Fatal(err)
				}
				return snapshot
			}
			good := decode(tc.spec)
			ev, err := rec.ReconcileDeclaration(t.Context(), good)
			if err != nil || ev.AdminRevision != "r2" || ev.Programmed || calls.Load() != 2 {
				t.Fatalf("receipt %+v: %v", ev, err)
			}
			for _, bad := range tc.invalid {
				ev, err := rec.ReconcileDeclaration(t.Context(), decode(bad))
				if err == nil || ev.Programmed || ev.AdminRevision != "" || calls.Load() != 2 {
					t.Fatalf("accepted invalid input %s: %v", bad, err)
				}
				if _, err := rec.PublishReadyBatch(t.Context(), []controller.ObjectRef{good.Ref}, "", func() error { return nil }); err == nil || calls.Load() != 2 {
					t.Fatal("rejected declaration remained publishable")
				}
			}
			wrongSource.Store(true)
			ev, err = rec.ReconcileDeclaration(t.Context(), good)
			if err == nil || ev.AdminRevision != "" || calls.Load() != 4 {
				t.Fatalf("invalid write acknowledgment: %+v (%v)", ev, err)
			}

		})
	}
}
