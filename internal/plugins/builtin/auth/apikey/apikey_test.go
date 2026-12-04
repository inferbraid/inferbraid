package apikey_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/apikey"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestAuthenticate(t *testing.T) {
	t.Parallel()
	inst, err := apikey.Factory{}.Create(context.Background(), []byte(`{"keys":{"k1":"user-1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	auth := inst.(plugin.Authenticator)
	res, err := auth.Authenticate(context.Background(), plugin.AuthInput{Headers: map[string]string{"Authorization": "Bearer k1"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rejected || res.Subject.ID != "user-1" {
		t.Fatalf("unexpected result: %+v", res)
	}
	res, err = auth.Authenticate(context.Background(), plugin.AuthInput{Headers: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Rejected {
		t.Fatal("expected rejection")
	}
}

func TestCreateRejectsInvalidConfig(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{
		`{"keys":{}}`,
		`{"keys":{"k1":""}}`,
		`{"keys":{"k1":"user"},"unknown":true}`,
	} {
		if _, err := (apikey.Factory{}).Create(context.Background(), []byte(raw)); err == nil {
			t.Fatalf("expected invalid config rejection for %s", raw)
		}
	}
}

func TestEmptyAllowedModelsAndEnrichAttrs(t *testing.T) {
	t.Parallel()
	inst, err := apikey.Factory{}.Create(context.Background(), []byte(`{
		"mode":"enrich",
		"allowedAttrKeys":["tier"],
		"keys":{"k1":{"subject":"user-1","attrs":{"tier":"gold","secret":"nope"},"allowedModels":[]}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.Authenticator).Authenticate(context.Background(), plugin.AuthInput{
		Headers: map[string]string{"Authorization": "k1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rejected {
		t.Fatalf("unexpected reject: %+v", res)
	}
	if res.AllowedModels == nil || len(*res.AllowedModels) != 0 {
		t.Fatalf("empty model list must be explicit empty, got %#v", res.AllowedModels)
	}
	if res.Attrs["tier"] != "gold" {
		t.Fatalf("expected allowed attr, got %#v", res.Attrs)
	}
	if _, ok := res.Attrs["secret"]; ok {
		t.Fatal("disallowed attr must not be returned")
	}
}
