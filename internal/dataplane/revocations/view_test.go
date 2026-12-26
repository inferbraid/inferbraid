package revocations_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/revocations"
	"github.com/inferbraid/inferbraid/internal/testutil"
)

func TestOrdinaryRevocationAppliesImmediatelyWithoutExtendingFreshness(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(7_000, 0))
	view := revocations.NewView("group-a", clock, time.Minute)
	view.BeginSession("session-1")

	record := syncv1.RevocationRecord{
		ReleaseGroup: "group-a", Kind: syncv1.RevocationKindCredential,
		VersionID: "credential-v1", Watermark: 1,
	}
	if err := view.ApplyPush(syncv1.RevocationSnapshot{
		ReleaseGroup: "group-a", Watermark: 1, Records: []syncv1.RevocationRecord{record},
	}); err != nil {
		t.Fatal(err)
	}
	if !view.IsRevoked(syncv1.RevocationKindCredential, "credential-v1") {
		t.Fatal("ordinary push did not revoke new use")
	}
	if !view.ValidUntil().IsZero() {
		t.Fatal("ordinary push extended freshness")
	}
	if err := view.CheckNewUse(syncv1.RevocationKindCredential, "credential-v1"); !errors.Is(err, revocations.ErrRevoked) {
		t.Fatalf("revoked new use = %v", err)
	}

	if err := view.ApplyPush(syncv1.RevocationSnapshot{
		ReleaseGroup: "group-a", Watermark: 1, Records: []syncv1.RevocationRecord{record},
	}); err != nil {
		t.Fatalf("duplicate push: %v", err)
	}
	if err := view.ApplyPush(syncv1.RevocationSnapshot{
		ReleaseGroup: "group-a", Watermark: 0, Records: []syncv1.RevocationRecord{},
	}); !errors.Is(err, revocations.ErrStaleWatermark) {
		t.Fatalf("regressing push = %v", err)
	}
}

func TestNeedsRefreshBeforeExpiry(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(8_000, 0))
	view := revocations.NewView("group-a", clock, time.Minute)
	view.BeginSession("session-1")
	if !view.NeedsRefresh(0) {
		t.Fatal("unknown view should need refresh")
	}
	refresh, err := view.BeginRefresh("refresh-1")
	if err != nil {
		t.Fatal(err)
	}
	if view.NeedsRefresh(0) {
		t.Fatal("pending refresh should suppress another start")
	}
	snapshot := syncv1.RevocationSnapshot{ReleaseGroup: "group-a", Records: []syncv1.RevocationRecord{}}
	if err := view.ApplyRefresh(refreshResult(t, refresh, snapshot)); err != nil {
		t.Fatal(err)
	}
	if view.NeedsRefresh(10 * time.Second) {
		t.Fatal("fresh view should not refresh early")
	}
	clock.Advance(55 * time.Second)
	if !view.NeedsRefresh(10 * time.Second) {
		t.Fatal("view near expiry should refresh")
	}
}

func TestMissingOrExpiredRevocationViewStopsNewUseWithoutCancelingStream(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(7_500, 0))
	view := revocations.NewView("group-a", clock, 5*time.Second)
	view.BeginSession("session-1")
	if err := view.CheckNewUse(syncv1.RevocationKindPlugin, "plugin-v1"); !errors.Is(err, revocations.ErrExpired) {
		t.Fatalf("missing view = %v", err)
	}
	refresh, err := view.BeginRefresh("refresh-1")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := syncv1.RevocationSnapshot{ReleaseGroup: "group-a", Records: []syncv1.RevocationRecord{}}
	if err := view.ApplyRefresh(refreshResult(t, refresh, snapshot)); err != nil {
		t.Fatal(err)
	}
	stream, release := view.Track(context.Background(), syncv1.RevocationKindPlugin, "plugin-v1")
	defer release()
	clock.Advance(6 * time.Second)
	if err := view.CheckNewUse(syncv1.RevocationKindPlugin, "plugin-v1"); !errors.Is(err, revocations.ErrExpired) {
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
	snapshot := syncv1.RevocationSnapshot{ReleaseGroup: "group-a", Records: []syncv1.RevocationRecord{}}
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

func TestRejectedAndLostRefreshDoNotRenewOrBlockRetries(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(8_500, 0))
	view := revocations.NewView("group-a", clock, time.Minute)
	view.BeginSession("first")
	first, err := view.BeginRefresh("first-read")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := syncv1.RevocationSnapshot{ReleaseGroup: "group-a", Records: []syncv1.RevocationRecord{}}
	if err := view.ApplyRefresh(refreshResult(t, first, snapshot)); err != nil {
		t.Fatal(err)
	}
	deadline := view.ValidUntil()
	view.BeginSession("second")
	if !view.Fresh() || view.FreshForSession("second") || !view.NeedsRefresh(0) {
		t.Fatal("reconnect changed request freshness or allowed warmup without a new refresh")
	}
	if err := view.CheckNewUse(syncv1.RevocationKindPlugin, "default/healthy@builtin-v1"); err != nil {
		t.Fatalf("reconnect blocked running request use of a still-fresh view: %v", err)
	}
	failed, err := view.BeginRefresh("rejected")
	if err != nil {
		t.Fatal(err)
	}
	view.RejectRefresh("second")
	if view.NeedsRefresh(0) {
		t.Fatal("rejected refresh retried without backoff")
	}
	if err := view.ApplyRefresh(refreshResult(t, failed, snapshot)); !errors.Is(err, revocations.ErrStaleSession) {
		t.Fatalf("rejected result = %v", err)
	}
	clock.Advance(time.Second)
	if !view.NeedsRefresh(0) || !view.ValidUntil().Equal(deadline) {
		t.Fatal("NACK blocked retry or extended the existing deadline")
	}
	lost, err := view.BeginRefresh("lost")
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(10 * time.Second)
	if !view.NeedsRefresh(0) {
		t.Fatal("lost refresh indefinitely blocked retry")
	}
	retry, err := view.BeginRefresh("retry")
	if err != nil {
		t.Fatal(err)
	}
	if err := view.ApplyRefresh(refreshResult(t, lost, snapshot)); !errors.Is(err, revocations.ErrStaleSession) {
		t.Fatalf("late result = %v", err)
	}
	if err := view.ApplyRefresh(refreshResult(t, retry, snapshot)); err != nil {
		t.Fatal(err)
	}
	if !view.FreshForSession("second") || !view.ValidUntil().After(deadline) {
		t.Fatal("matching authoritative retry did not enable the second session")
	}
}

func TestHardRevocationDeadlineCancelsOnlyAssociatedStreams(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(9_000, 0))
	view := revocations.NewView("group-a", clock, time.Minute)
	target, releaseTarget := view.Track(
		context.Background(), syncv1.RevocationKindPlugin, "plugin-v1",
	)
	defer releaseTarget()
	other, releaseOther := view.Track(
		context.Background(), syncv1.RevocationKindPlugin, "plugin-v2",
	)
	defer releaseOther()

	if err := view.ApplyPush(syncv1.RevocationSnapshot{
		ReleaseGroup: "group-a", Watermark: 1,
		Records: []syncv1.RevocationRecord{{
			ReleaseGroup: "group-a", Kind: syncv1.RevocationKindPlugin,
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
	snapshot syncv1.RevocationSnapshot,
) syncv1.RefreshResult {
	t.Helper()
	payload, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return syncv1.RefreshResult{
		RefreshID: refresh.RefreshID, Scope: refresh.Scope,
		Version: strconv.FormatUint(snapshot.Watermark, 10),
		Digest:  syncv1.Digest(payload), Snapshot: payload,
		SessionGeneration: refresh.SessionGeneration,
	}
}

func TestSplitStrictRevocationDoesNotAssumeGrace(t *testing.T) {
	for _, hard := range []bool{true, false} {
		view := revocations.NewStrictView("group", nil, 5*time.Second)
		view.BeginSession("s")
		kind := syncv1.RevocationKindCredential
		old, finish := view.Track(t.Context(), kind, "k1")
		other, end := view.Track(t.Context(), kind, "k2")
		record := syncv1.RevocationRecord{Kind: kind, VersionID: "k1", Watermark: 1, CancelInFlight: hard, HardDeadline: time.Now().Add(time.Minute)}
		if err := view.ApplyPushForSession(syncv1.RevocationSnapshot{ReleaseGroup: "group", Watermark: 1, Records: []syncv1.RevocationRecord{record}}, "s"); err != nil {
			t.Fatal(err)
		}
		late, release := view.Track(t.Context(), kind, "k1")
		if !errors.Is(context.Cause(old), revocations.ErrRevoked) || !errors.Is(context.Cause(late), revocations.ErrRevoked) || other.Err() != nil {
			t.Fatalf("hard=%v old=%v late=%v other=%v", hard, old.Err(), late.Err(), other.Err())
		}
		release()
		finish()
		end()
	}
}
