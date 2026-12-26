package app

import (
	"testing"
	"testing/synctest"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

func TestSplitLatePreparedReplyKeepsAuthorizedStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, proof := ingressFixture(t, 0)
		d.ingress.update(&proof, time.Now())
		pin, err := d.client.PinForRequest()
		if err != nil {
			t.Fatal(err)
		}
		defer pin.Release()
		stream, finish := d.ingress.track(t.Context())
		defer finish()
		prepare := func(id string) syncv1.Activate {
			t.Helper()
			p, err := (planv1.Plan{SchemaVersion: planv1.SchemaVersion, ReleaseGroup: "group", Revision: id}).WithDigest()
			if err != nil {
				t.Fatal(err)
			}
			d.plans[id] = p
			replies, err := d.process(t.Context(), []syncv1.ControlMessage{{Prepare: &syncv1.Prepare{ReleaseID: id, ReleaseGroup: "group", CandidateRevision: id, PlanDigest: p.Digest, SessionGeneration: "s", AdmissionGeneration: "a"}}})
			if err != nil || len(replies) != 1 || replies[0].Prepared == nil {
				t.Fatalf("prepare: %+v %v", replies, err)
			}
			return syncv1.Activate{ReleaseID: id, ReleaseGroup: "group", Revision: id, PlanDigest: p.Digest, SessionGeneration: "s"}
		}
		late := func(id, reason string) syncv1.ControlMessage {
			return syncv1.ControlMessage{Nack: &syncv1.Nack{Stage: "prepare", ReleaseID: id, Reason: reason}}
		}
		failed := prepare("failed")
		if replies, err := d.process(t.Context(), []syncv1.ControlMessage{late("failed", "no_active_warming")}); err != nil || len(replies) != 0 || !d.client.IsAdmitted() {
			t.Fatalf("late failure disturbed active plan: %+v %v", replies, err)
		}
		if reply := d.session.Activate(failed); !needsCommittedPlan(reply) {
			t.Fatal("failed candidate still staged")
		}
		next := prepare("next")
		replies, err := d.process(t.Context(), []syncv1.ControlMessage{late("failed", "release_id_mismatch"), late("next", "no_active_warming"), {Activate: &next}})
		if err != nil || len(replies) != 1 || replies[0].Applied == nil || replies[0].Applied.Revision != "next" {
			t.Fatalf("committed activation: %+v %v", replies, err)
		}
		if d.client.IsAdmitted() {
			t.Fatal("old proof admitted a new revision")
		}
		proof.Grant.Revision, proof.Grant.PlanDigest = next.Revision, next.PlanDigest
		d.ingress.update(&proof, time.Now())
		if pin.Identity().Revision != "a" || stream.Err() != nil || !d.client.IsAdmitted() {
			t.Fatal("lost old pin or failed new admission")
		}
		if _, err := d.process(t.Context(), []syncv1.ControlMessage{late("next", "stale_session")}); err == nil {
			t.Fatal("stale session ignored")
		}
		time.Sleep(2800 * time.Millisecond)
		synctest.Wait()
		if stream.Err() == nil || d.client.IsAdmitted() {
			t.Fatal("late reply extended revocation coverage")
		}
	})
}
