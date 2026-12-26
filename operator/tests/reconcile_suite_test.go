package tests_test

import (
	"context"
	"os"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	operatorv1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"
	"github.com/inferbraid/inferbraid/operator/internal/controller"
	"github.com/inferbraid/inferbraid/operator/internal/status"
)

// TestReconcileStateMachineWithFakes exercises O-02 core reconcile logic without
// a Kubernetes apiserver. Full kind-based coverage remains for I-03.
func TestReconcileStateMachineWithFakes(t *testing.T) {
	if os.Getenv("INFERBRAID_REQUIRE_KIND") == "1" {
		t.Skip("INFERBRAID_REQUIRE_KIND=1 requests kind e2e; deferred to I-03")
	}

	admin := newSuiteAdmin()
	rec := controller.NewReconciler(admin, controller.Config{
		WriterID:        "operator-test",
		ReleaseGroup:    "default",
		FullRepairEvery: time.Minute,
	})
	rec.Clock = fixedClock{at: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}

	entry := &operatorv1alpha1.Entry{
		ObjectMeta: metav1.ObjectMeta{Namespace: "demo", Name: "edge", UID: types.UID("uid-entry"), Generation: 1},
		Spec: operatorv1alpha1.EntrySpec{AuthMode: "trusted", EntrySpec: adminv1.EntrySpec{
			ReleaseGroup: "default",
			Listener:     "public",
			Host:         "demo.example.com",
			PathPrefix:   "/v1",
			MatchMode:    "by_model",
			Protocol:     adminv1.PluginMount{Active: "openai@v1"},
		}},
	}
	ref := controller.ObjectRef{Namespace: "demo", Kind: controller.KindEntry, Name: "edge", UID: "uid-entry", Generation: 1}
	eval, err := rec.ReconcileDeclaration(context.Background(), controller.DeclarationSnapshot{Ref: ref, Entry: entry})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if eval.Programmed {
		t.Fatal("mirror accept must not mark Programmed")
	}

	release, err := rec.PublishReadyBatch(t.Context(), []controller.ObjectRef{ref}, "", func() error { return nil })
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	eval = status.Evaluate(controller.ReleaseFacts(1, true, "rev-1", release))
	if release.State != "Converged" && eval.Programmed {
		t.Fatalf("non-converged release must not look programmed: release=%#v eval=%#v", release, eval)
	}

	// Member apply acknowledgments alone do not prove traffic admission.
	admin.mu.Lock()
	stored := admin.releases[release.ID]
	for i := range stored.Members {
		stored.Members[i].AppliedRevision = stored.CandidateRevision
	}
	stored.State = "Converged"
	admin.releases[release.ID] = stored
	admin.mu.Unlock()

	refreshed, err := admin.GetReleaseByRequest(t.Context(), "default", release.RequestID)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	facts := controller.ReleaseFacts(ref.Generation, true, "rev-1", refreshed)
	facts.Now = rec.Clock.Now()
	got := status.Evaluate(facts)
	if got.Programmed {
		t.Fatalf("release members do not prove traffic admission: %#v", got)
	}
}

type fixedClock struct{ at time.Time }

func (c fixedClock) Now() time.Time { return c.at }
