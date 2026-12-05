package k8se2e_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestNativeCRDAdminDataPlaneRealCluster is the required native Kubernetes
// gate. It delegates to the Operator's real API-server + local Core suite and
// fails on missing inputs, skips, zero execution, or any child failure. Plain
// `go test ./tests/k8s-e2e/...` skips it; make test-k8s-e2e sets the opt-in
// marker and run-required-go-test.sh treats that skip as a failure.
func TestNativeCRDAdminDataPlaneRealCluster(t *testing.T) {
	if os.Getenv("INFERBRAID_REQUIRE_K8S_E2E") != "1" {
		t.Skip("SKIP: real-cluster gate runs only under make test-k8s-e2e")
	}

	kubeconfig := os.Getenv("INFERBRAID_TEST_KUBECONFIG")
	coreBinary := os.Getenv("INFERBRAID_TEST_CORE_BINARY")
	if kubeconfig == "" || coreBinary == "" {
		t.Fatal("INFERBRAID_TEST_KUBECONFIG and INFERBRAID_TEST_CORE_BINARY are required")
	}
	kubeconfig, err := filepath.Abs(kubeconfig)
	if err != nil {
		t.Fatalf("resolve kubeconfig path: %v", err)
	}
	coreBinary, err = filepath.Abs(coreBinary)
	if err != nil {
		t.Fatalf("resolve Core binary path: %v", err)
	}
	for _, item := range []struct {
		path       string
		executable bool
	}{
		{kubeconfig, false},
		{coreBinary, true},
	} {
		info, statErr := os.Stat(item.path)
		if statErr != nil {
			t.Fatalf("required path %q is unavailable: %v", item.path, statErr)
		}
		if info.IsDir() || (item.executable && info.Mode()&0o111 == 0) {
			t.Fatalf("required path %q is not a usable file", item.path)
		}
	}
	operatorDir, err := filepath.Abs(filepath.Join("..", "..", "operator"))
	if err != nil {
		t.Fatalf("resolve operator module path: %v", err)
	}

	goBin := os.Getenv("GO")
	if goBin == "" {
		goBin = "go"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	// #nosec G702 -- The required gate explicitly opts in to a locally built
	// Core binary and a disposable loopback kubeconfig supplied by the caller.
	cmd := exec.CommandContext(ctx, goBin, "test", "-count=1", "-v", "./cmd/operator",
		"-run", "^TestControllerWithLocalAPIServerAndCore$")
	cmd.Dir = operatorDir
	cmd.Env = append(os.Environ(),
		"INFERBRAID_TEST_KUBECONFIG="+kubeconfig,
		"INFERBRAID_TEST_CORE_BINARY="+coreBinary,
	)
	output, err := cmd.CombinedOutput()
	text := string(output)
	if err != nil {
		t.Fatalf("required real-cluster suite failed: %v\n%s", err, text)
	}
	if strings.Contains(text, "testing: warning: no tests to run") ||
		!regexp.MustCompile(`(?m)^--- PASS: TestControllerWithLocalAPIServerAndCore\b`).MatchString(text) {
		t.Fatalf("required real-cluster suite did not execute successfully\n%s", text)
	}
	if regexp.MustCompile(`(?m)^\s*--- SKIP:`).MatchString(text) {
		t.Fatalf("required real-cluster suite contains a skipped case\n%s", text)
	}
}

// TestK8sE2ESuite documents the I-03 Kubernetes acceptance surface with
// Gateway API / EPP explicitly deferred by user scope cut.
func TestK8sE2ESuite(t *testing.T) {
	t.Run("native_CRD_Admin_mapping_without_Gateway", func(t *testing.T) {
		if os.Getenv("INFERBRAID_REQUIRE_KIND") == "1" {
			t.Skip("SKIP: kind cluster required by INFERBRAID_REQUIRE_KIND=1; Operator envtest/fake Admin suites live under operator/tests (make test-operator)")
		}
		t.Skip("SKIP: full kind/apiserver watch of five CRDs is heavy for default CI; Operator native CRD→Admin mapping and Programmed consistency are covered by make test-operator (fake Admin / reconcile suite). Gateway API Inference Extension and EPP/ext_proc remain deferred (O-03).")
	})

	t.Run("GatewayAPI_InferenceExtension", func(t *testing.T) {
		t.Skip("SKIP: Gateway API / Inference Extension resource translation is explicitly deferred from I-03 (O-03); do not expand operator/internal/gatewayapi")
	})

	t.Run("EPP_ext_proc", func(t *testing.T) {
		t.Skip("SKIP: EPP/ext_proc dataplane delegation is explicitly deferred from I-03; internal/dataplane/epp is not in scope")
	})

	t.Run("partial_apply_Programmed_vs_Admin", func(t *testing.T) {
		t.Skip("SKIP: live Programmed vs Admin/CLI consistency against kind remains residual; Operator reconcile suite asserts partial release apply against fake Admin")
	})
}
