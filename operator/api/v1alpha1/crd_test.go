package v1alpha1_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
)

func TestCRDsHaveStructuralSchemaAndStatusSubresource(t *testing.T) {
	path := filepath.Join("..", "..", "config", "crd", "bases", "inferbraid.com_resources.yaml")
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open CRDs: %v", err)
	}
	defer file.Close()

	decoder := yaml.NewYAMLOrJSONDecoder(file, 64<<10)
	found := map[string]bool{}
	for {
		var object unstructured.Unstructured
		err := decoder.Decode(&object)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode CRD: %v", err)
		}
		kind, _, _ := unstructured.NestedString(
			object.Object,
			"spec", "names", "kind",
		)
		found[kind] = true
		versions, ok, err := unstructured.NestedSlice(object.Object, "spec", "versions")
		if err != nil || !ok || len(versions) != 1 {
			t.Fatalf("%s versions are invalid: %v", kind, err)
		}
		version := versions[0].(map[string]any)
		if _, ok := version["schema"]; !ok {
			t.Errorf("%s has no structural schema", kind)
		}
		subresources, ok := version["subresources"].(map[string]any)
		if !ok {
			t.Errorf("%s has no subresources", kind)
			continue
		}
		if _, ok := subresources["status"]; !ok {
			t.Errorf("%s has no status subresource", kind)
		}
	}

	for _, kind := range []string{"Entry", "ModelRoute", "BackendPool", "PluginVersion", "Credential"} {
		if !found[kind] {
			t.Errorf("missing %s CRD", kind)
		}
	}
}

func TestEntryCRDSpecSchema(t *testing.T) {
	path := filepath.Join("..", "..", "config", "crd", "bases", "inferbraid.com_resources.yaml")
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open CRDs: %v", err)
	}
	defer file.Close()

	decoder := yaml.NewYAMLOrJSONDecoder(file, 64<<10)
	var object unstructured.Unstructured
	if err := decoder.Decode(&object); err != nil {
		t.Fatalf("decode Entry CRD: %v", err)
	}
	versions, _, _ := unstructured.NestedSlice(object.Object, "spec", "versions")
	version := versions[0].(map[string]any)
	schema := version["schema"].(map[string]any)
	openAPI := schema["openAPIV3Schema"].(map[string]any)
	properties := openAPI["properties"].(map[string]any)
	spec := properties["spec"].(map[string]any)
	specProperties := spec["properties"].(map[string]any)
	releaseGroup := specProperties["releaseGroup"].(map[string]any)
	if got := releaseGroup["default"]; got != "default" {
		t.Fatalf("releaseGroup default = %#v", got)
	}
	mode, ok := specProperties["authMode"].(map[string]any)
	if !ok {
		t.Fatal("Entry CRD is missing spec.authMode")
	}
	if mode["type"] != "string" {
		t.Errorf("authMode type = %v, want string", mode["type"])
	}
	enum, _, err := unstructured.NestedStringSlice(mode, "enum")
	if err != nil || !slices.Equal(enum, []string{"public", "trusted"}) {
		t.Errorf("authMode enum = %v, want [public trusted] (%v)", enum, err)
	}
	required, _, err := unstructured.NestedStringSlice(spec, "required")
	if err != nil || slices.Contains(required, "authMode") {
		t.Errorf("authMode must remain optional, required = %v (%v)", required, err)
	}
	if _, defaulted := mode["default"]; defaulted {
		t.Error("authMode must not have a default")
	}
}

func TestRBACCannotManageModelWorkloads(t *testing.T) {
	path := filepath.Join("..", "..", "config", "rbac", "operator.yaml")
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open RBAC: %v", err)
	}
	defer file.Close()

	decoder := yaml.NewYAMLOrJSONDecoder(file, 64<<10)
	for {
		var object unstructured.Unstructured
		err := decoder.Decode(&object)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode RBAC: %v", err)
		}
		if object.GetKind() != "Role" {
			continue
		}
		rules, _, _ := unstructured.NestedSlice(object.Object, "rules")
		for _, rawRule := range rules {
			rule := rawRule.(map[string]any)
			apiGroups, _, _ := unstructured.NestedStringSlice(rule, "apiGroups")
			resources, _, _ := unstructured.NestedStringSlice(rule, "resources")
			verbs, _, _ := unstructured.NestedStringSlice(rule, "verbs")
			if contains(apiGroups, "apps") || contains(resources, "deployments") {
				t.Fatalf("Operator RBAC grants workload access: %#v", rule)
			}
			if contains(resources, "pods") {
				for _, verb := range verbs {
					if verb != "get" && verb != "list" && verb != "watch" {
						t.Fatalf("Operator RBAC grants non-read pod verb %q: %#v", verb, rule)
					}
				}
			}
		}
	}
}

func contains(values []string, target string) bool {
	return slices.Contains(values, target)
}
