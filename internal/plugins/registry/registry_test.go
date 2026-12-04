package registry_test

import (
	"context"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type stubFactory struct {
	m plugin.Manifest
}

func (s stubFactory) Manifest() plugin.Manifest { return s.m }
func (s stubFactory) Create(context.Context, []byte) (plugin.Instance, error) {
	return stubInstance{}, nil
}

type stubInstance struct{}

func (stubInstance) Close(context.Context) error { return nil }

type statefulFactory struct {
	stubFactory
	format     string
	compatible []string
}

func (s statefulFactory) StateFormat() string              { return s.format }
func (s statefulFactory) CompatibleStateFormats() []string { return s.compatible }

func TestRegisterAndGet(t *testing.T) {
	t.Parallel()
	r := registry.New()
	f := stubFactory{m: plugin.Manifest{
		Name:     "api-key",
		Version:  "builtin",
		Category: plugin.CategoryAuth,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageAuthenticate},
	}}
	if err := r.Register(f); err != nil {
		t.Fatal(err)
	}
	got, ok := r.Get("api-key@builtin")
	if !ok {
		t.Fatal("expected factory")
	}
	if got.Manifest().Name != "api-key" {
		t.Fatalf("name = %s", got.Manifest().Name)
	}
	if err := r.Register(f); err == nil {
		t.Fatal("expected duplicate error")
	}
}

func TestRegisterValidatesCategoryStagesAndSchema(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		manifest plugin.Manifest
		want     string
	}{
		{
			name:     "unknown category",
			manifest: plugin.Manifest{Name: "x", Version: "v1", Category: "unknown", Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageAuthenticate}},
			want:     "category",
		},
		{
			name:     "stage does not belong to category",
			manifest: plugin.Manifest{Name: "x", Version: "v1", Category: plugin.CategoryAuth, Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageSelect}},
			want:     "stage",
		},
		{
			name:     "malformed config schema",
			manifest: plugin.Manifest{Name: "x", Version: "v1", Category: plugin.CategoryAuth, Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageAuthenticate}, ConfigSchema: `{`},
			want:     "schema",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := registry.New().Register(stubFactory{m: tt.manifest})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Register() error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestValidateConfigUsesDeclaredSchema(t *testing.T) {
	t.Parallel()

	r := registry.New()
	f := stubFactory{m: plugin.Manifest{
		Name:         "schema",
		Version:      "v1",
		Category:     plugin.CategoryAuth,
		Runtime:      plugin.RuntimeBuiltin,
		Stages:       []string{plugin.StageAuthenticate},
		ConfigSchema: `{"type":"object","properties":{"key":{"type":"string"}},"required":["key"],"additionalProperties":false}`,
	}}
	if err := r.Register(f); err != nil {
		t.Fatal(err)
	}
	if err := r.ValidateConfig(f.m.Key(), []byte(`{"key":"ok"}`)); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	if err := r.ValidateConfig(f.m.Key(), []byte(`{"other":true}`)); err == nil {
		t.Fatal("expected invalid config error")
	}
}

func TestStateCompatibilityIsDeclaredByReplacement(t *testing.T) {
	t.Parallel()

	r := registry.New()
	base := plugin.Manifest{
		Name:     "stateful",
		Category: plugin.CategoryAuth,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageAuthenticate},
	}
	old := statefulFactory{stubFactory: stubFactory{m: base}, format: "quota/v1"}
	old.m.Version = "v1"
	next := statefulFactory{stubFactory: stubFactory{m: base}, format: "quota/v2", compatible: []string{"quota/v1"}}
	next.m.Version = "v2"
	incompatible := statefulFactory{stubFactory: stubFactory{m: base}, format: "quota/v3"}
	incompatible.m.Version = "v3"
	for _, factory := range []plugin.Factory{old, next, incompatible} {
		if err := r.Register(factory); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.ValidateStateCompatibility("stateful@v1", "stateful@v2"); err != nil {
		t.Fatalf("compatible transition rejected: %v", err)
	}
	if err := r.ValidateStateCompatibility("stateful@v2", "stateful@v3"); err == nil {
		t.Fatal("expected incompatible state transition to fail")
	}
}
