package revocations_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/dataplane/discovery"
	"github.com/inferbraid/inferbraid/internal/dataplane/revocations"
	"github.com/inferbraid/inferbraid/internal/testutil"
)

func TestOrdinaryRevocationAppliesImmediatelyWithoutExtendingFreshness(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(7_000, 0))
	view := revocations.NewView("group-a", clock, time.Minute)
	view.BeginSession("session-1")

	record := controlrev.Record{
		ReleaseGroup: "group-a", Kind: controlrev.KindCredential,
		VersionID: "credential-v1", Watermark: 1,
	}
	if err := view.ApplyPush(controlrev.Snapshot{
		ReleaseGroup: "group-a", Watermark: 1, Records: []controlrev.Record{record},
	}); err != nil {
		t.Fatal(err)
	}
	if !view.IsRevoked(controlrev.KindCredential, "credential-v1") {
		t.Fatal("ordinary push did not revoke new use")
	}
	if !view.ValidUntil().IsZero() {
		t.Fatal("ordinary push extended freshness")
	}
	if err := view.CheckNewUse(controlrev.KindCredential, "credential-v1"); !errors.Is(err, revocations.ErrRevoked) {
		t.Fatalf("revoked new use = %v", err)
	}

	if err := view.ApplyPush(controlrev.Snapshot{
		ReleaseGroup: "group-a", Watermark: 1, Records: []controlrev.Record{record},
	}); err != nil {
		t.Fatalf("duplicate push: %v", err)
	}
	if err := view.ApplyPush(controlrev.Snapshot{
		ReleaseGroup: "group-a", Watermark: 0, Records: []controlrev.Record{},
	}); !errors.Is(err, controlrev.ErrStaleWatermark) {
		t.Fatalf("regressing push = %v", err)
	}
}

func TestMissingOrExpiredRevocationViewStopsNewUseWithoutCancelingStream(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(7_500, 0))
	view := revocations.NewView("group-a", clock, 5*time.Second)
	view.BeginSession("session-1")
	if err := view.CheckNewUse(controlrev.KindPlugin, "plugin-v1"); !errors.Is(err, revocations.ErrExpired) {
		t.Fatalf("missing view = %v", err)
	}
	refresh, err := view.BeginRefresh("refresh-1")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := controlrev.Snapshot{ReleaseGroup: "group-a", Records: []controlrev.Record{}}
	if err := view.ApplyRefresh(refreshResult(t, refresh, snapshot)); err != nil {
		t.Fatal(err)
	}
	stream, release := view.Track(context.Background(), controlrev.KindPlugin, "plugin-v1")
	defer release()
	clock.Advance(6 * time.Second)
	if err := view.CheckNewUse(controlrev.KindPlugin, "plugin-v1"); !errors.Is(err, revocations.ErrExpired) {
		t.Fatalf("expired view = %v", err)
	}
	select {
	case <-stream.Done():
		t.Fatal("revocation-view expiry canceled an established stream")
	default:
	}
}

func TestRefreshRequiresCurrentSessionAndUsesLocalAnchor(t *testing.T) {
	start := time.Unix(8_000, 0)
	clock := testutil.NewVirtualClock(start)
	view := revocations.NewView("group-a", clock, 20*time.Second)
	view.BeginSession("session-1")

	refresh, err := view.BeginRefresh("refresh-1")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := controlrev.Snapshot{ReleaseGroup: "group-a", Records: []controlrev.Record{}}
	result := refreshResult(t, refresh, snapshot)
	clock.Advance(5 * time.Second)
	if err := view.ApplyRefresh(result); err != nil {
		t.Fatal(err)
	}
	if got, want := view.ValidUntil(), start.Add(20*time.Second); !got.Equal(want) {
		t.Fatalf("valid until = %v, want %v", got, want)
	}

	old, err := view.BeginRefresh("refresh-old")
	if err != nil {
		t.Fatal(err)
	}
	view.BeginSession("session-2")
	if err := view.ApplyRefresh(refreshResult(t, old, snapshot)); !errors.Is(err, revocations.ErrStaleSession) {
		t.Fatalf("old session refresh = %v", err)
	}

	late, err := view.BeginRefresh("refresh-late")
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(21 * time.Second)
	if err := view.ApplyRefresh(refreshResult(t, late, snapshot)); err != nil {
		t.Fatal(err)
	}
	if view.Fresh() {
		t.Fatal("late result extended from receipt time")
	}
}

func TestHardRevocationDeadlineCancelsOnlyAssociatedStreams(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(9_000, 0))
	view := revocations.NewView("group-a", clock, time.Minute)
	target, releaseTarget := view.Track(
		context.Background(), controlrev.KindPlugin, "plugin-v1",
	)
	defer releaseTarget()
	other, releaseOther := view.Track(
		context.Background(), controlrev.KindPlugin, "plugin-v2",
	)
	defer releaseOther()

	if err := view.ApplyPush(controlrev.Snapshot{
		ReleaseGroup: "group-a", Watermark: 1,
		Records: []controlrev.Record{{
			ReleaseGroup: "group-a", Kind: controlrev.KindPlugin,
			VersionID: "plugin-v1", Watermark: 1, CancelInFlight: true,
			HardDeadline: clock.Now().Add(5 * time.Second),
		}},
	}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(4 * time.Second)
	select {
	case <-target.Done():
		t.Fatal("target canceled before hard deadline")
	default:
	}
	clock.Advance(time.Second)
	select {
	case <-target.Done():
	case <-time.After(time.Second):
		t.Fatal("target was not canceled at hard deadline")
	}
	select {
	case <-other.Done():
		t.Fatal("unrelated stream was canceled")
	default:
	}
}

func refreshResult(
	t *testing.T,
	refresh syncv1.Refresh,
	snapshot controlrev.Snapshot,
) syncv1.RefreshResult {
	t.Helper()
	payload, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return syncv1.RefreshResult{
		RefreshID: refresh.RefreshID, Scope: refresh.Scope,
		Version: strconv.FormatUint(snapshot.Watermark, 10),
		Digest:  discovery.Digest(payload), Snapshot: payload,
		SessionGeneration: refresh.SessionGeneration,
	}
}
