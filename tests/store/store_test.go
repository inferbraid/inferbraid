package store_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/mysql"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	storev1 "github.com/inferbraid/inferbraid/sdk/go/store"
)

const (
	postgresDSNEnv = "INFERBRAID_TEST_POSTGRES_DSN"
	mysqlDSNEnv    = "INFERBRAID_TEST_MYSQL_DSN"
)

var uniqueSequence atomic.Uint64

type storeFactory struct {
	name   string
	shared bool
	open   func() (storev1.Store, error)
}

func TestSQLiteStoreConsistency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	runStoreSuite(t, storeFactory{
		name: "sqlite",
		open: func() (storev1.Store, error) {
			return sqlite.Open(path)
		},
	})
}

func TestPostgresStoreConsistency(t *testing.T) {
	dsn := os.Getenv(postgresDSNEnv)
	if dsn == "" {
		t.Skipf("SKIP postgres: %s is not set", postgresDSNEnv)
	}
	runStoreSuite(t, storeFactory{
		name:   "postgres",
		shared: true,
		open: func() (storev1.Store, error) {
			return postgres.Open(dsn)
		},
	})
}

func TestMySQLStoreConsistency(t *testing.T) {
	dsn := os.Getenv(mysqlDSNEnv)
	if dsn == "" {
		t.Skipf("SKIP mysql: %s is not set", mysqlDSNEnv)
	}
	runStoreSuite(t, storeFactory{
		name:   "mysql",
		shared: true,
		open: func() (storev1.Store, error) {
			return mysql.Open(dsn)
		},
	})
}

func runStoreSuite(t *testing.T, factory storeFactory) {
	t.Helper()
	ctx := context.Background()
	st, err := factory.open()
	if err != nil {
		t.Fatalf("open %s: %v", factory.name, err)
	}
	t.Cleanup(func() {
		if err := st.Close(context.Background()); err != nil {
			t.Errorf("close %s: %v", factory.name, err)
		}
	})

	t.Run("rollback_related_records", func(t *testing.T) {
		namespace := uniqueName(factory.name + "-atomic")
		keys := []storev1.Key{
			{Namespace: namespace, Kind: "release", Name: "release-1"},
			{Namespace: namespace, Kind: "member", Name: "dp-1"},
			{Namespace: namespace, Kind: "revocation", Name: "credential-1"},
			{Namespace: namespace, Kind: "generation", Name: "group-1"},
		}
		injected := errors.New("injected rollback")
		err := st.Txn(ctx, func(tx storev1.Txn) error {
			for i, key := range keys {
				if err := tx.Put(ctx, storev1.Object{
					Key:      key,
					Revision: "1",
					Payload:  []byte(fmt.Sprintf(`{"ordinal":%d}`, i)),
				}, ""); err != nil {
					return err
				}
			}
			return injected
		})
		if !errors.Is(err, injected) {
			t.Fatalf("rollback error = %v", err)
		}
		for _, key := range keys {
			if _, err := st.Snapshot(ctx, key); !errors.Is(err, storev1.ErrNotFound) {
				t.Fatalf("rolled-back key %+v: %v", key, err)
			}
		}

		if err := st.Txn(ctx, func(tx storev1.Txn) error {
			for _, key := range keys {
				if err := tx.Put(ctx, storev1.Object{
					Key: key, Revision: "1", Payload: []byte(key.Kind),
				}, ""); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, key := range keys {
			if _, err := st.Snapshot(ctx, key); err != nil {
				t.Fatalf("committed key %+v: %v", key, err)
			}
		}
	})

	t.Run("cas_and_restart", func(t *testing.T) {
		key := storev1.Key{
			Namespace: uniqueName(factory.name + "-restart"),
			Kind:      "member",
			Name:      "dp-1",
		}
		if err := st.Txn(ctx, func(tx storev1.Txn) error {
			return tx.Put(ctx, storev1.Object{
				Key: key, Revision: "1", Payload: []byte(`{"session":"one"}`),
			}, "")
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.Txn(ctx, func(tx storev1.Txn) error {
			return tx.Put(ctx, storev1.Object{
				Key: key, Revision: "2", Payload: []byte(`{"session":"two"}`),
			}, "stale")
		}); !errors.Is(err, storev1.ErrConflict) {
			t.Fatalf("stale CAS = %v", err)
		}
		reopened, err := factory.open()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reopened.Close(context.Background()) }()
		object, err := reopened.Snapshot(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if object.Revision != "1" || !bytes.Contains(object.Payload, []byte("one")) {
			t.Fatalf("reopened object = %+v", object)
		}
	})

	t.Run("disconnect_before_commit_does_not_publish", func(t *testing.T) {
		key := storev1.Key{
			Namespace: uniqueName(factory.name + "-disconnect"),
			Kind:      "release",
			Name:      "rel-1",
		}
		transactionContext, cancel := context.WithCancel(context.Background())
		err := st.Txn(transactionContext, func(tx storev1.Txn) error {
			if err := tx.Put(transactionContext, storev1.Object{
				Key: key, Revision: "1", Payload: []byte("candidate"),
			}, ""); err != nil {
				return err
			}
			cancel()
			return nil
		})
		cancel()
		if err == nil {
			t.Fatal("canceled commit unexpectedly reported success")
		}
		if _, err := st.Snapshot(context.Background(), key); !errors.Is(err, storev1.ErrNotFound) {
			t.Fatalf("canceled transaction became visible: %v", err)
		}
	})

	if !factory.shared {
		return
	}

	t.Run("independent_connections_cas", func(t *testing.T) {
		other, err := factory.open()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = other.Close(context.Background()) })

		key := storev1.Key{
			Namespace: uniqueName(factory.name + "-cas"),
			Kind:      "release_group",
			Name:      "default",
		}
		if err := st.Txn(ctx, func(tx storev1.Txn) error {
			return tx.Put(ctx, storev1.Object{
				Key: key, Revision: "1", Payload: []byte("base"),
			}, "")
		}); err != nil {
			t.Fatal(err)
		}

		start := make(chan struct{})
		results := make(chan error, 2)
		for i, candidate := range []storev1.Store{st, other} {
			go func() {
				<-start
				results <- candidate.Txn(ctx, func(tx storev1.Txn) error {
					return tx.Put(ctx, storev1.Object{
						Key:      key,
						Revision: fmt.Sprintf("%d", i+2),
						Payload:  []byte(fmt.Sprintf("candidate-%d", i)),
					}, "1")
				})
			}()
		}
		close(start)

		var successes, conflicts int
		for range 2 {
			switch err := <-results; {
			case err == nil:
				successes++
			case errors.Is(err, storev1.ErrConflict):
				conflicts++
			default:
				t.Fatalf("concurrent CAS: %v", err)
			}
		}
		if successes != 1 || conflicts != 1 {
			t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
		}
	})

	t.Run("notification_is_hint_and_lost_wakeup_recovers", func(t *testing.T) {
		notifier, ok := st.(storev1.Notifier)
		if !ok {
			t.Fatalf("%s does not implement store.Notifier", factory.name)
		}
		namespace := uniqueName(factory.name + "-notify")
		sub, err := notifier.Subscribe(ctx, "", storev1.NotifyFilter{
			Namespace: namespace,
			Kinds:     []string{"member"},
		})
		if err != nil {
			t.Fatal(err)
		}
		key := storev1.Key{Namespace: namespace, Kind: "member", Name: "dp-1"}
		if err := st.Txn(ctx, func(tx storev1.Txn) error {
			return tx.Put(ctx, storev1.Object{
				Key: key, Revision: "1", Payload: []byte(`{"generation":"1"}`),
			}, "")
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case event := <-sub.Events():
			if event.Key != key || event.Type != storev1.NotificationPut {
				t.Fatalf("notification = %+v", event)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("notification timeout")
		}
		if err := sub.Close(); err != nil {
			t.Fatal(err)
		}

		if err := st.Txn(ctx, func(tx storev1.Txn) error {
			return tx.Put(ctx, storev1.Object{
				Key: key, Revision: "2", Payload: []byte(`{"generation":"2"}`),
			}, "1")
		}); err != nil {
			t.Fatal(err)
		}
		obj, err := otherSnapshot(ctx, factory, key)
		if err != nil {
			t.Fatal(err)
		}
		if obj.Revision != "2" || !bytes.Contains(obj.Payload, []byte(`"2"`)) {
			t.Fatalf("authoritative read after lost wakeup = %+v", obj)
		}
	})

	t.Run("takeover_restores_candidate_and_original_deadline", func(t *testing.T) {
		group := uniqueName(factory.name + "-takeover")
		first, err := release.OpenCoordinator(ctx, group, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		session := bootstrapMember(ctx, t, first)
		deadline := time.Now().UTC().Add(20 * time.Minute).Round(0)
		request := release.ReleaseRequest{
			ReleaseID:         "rel-2",
			BaseRevision:      "rev-1",
			CandidateRevision: "rev-2",
			PlanDigest:        "sha256:two",
			Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-2"}`),
			WarmDeadline:      deadline,
		}
		if _, err := first.BeginRelease(ctx, request); err != nil {
			t.Fatal(err)
		}

		secondStore, err := factory.open()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = secondStore.Close(context.Background()) })
		takeover, err := release.OpenCoordinator(ctx, group, secondStore, nil)
		if err != nil {
			t.Fatal(err)
		}
		snapshot := takeover.Snapshot()
		record := snapshot.Releases["rel-2"]
		if snapshot.Warming == nil || snapshot.Warming.Prepare.ReleaseID != "rel-2" {
			t.Fatalf("warming candidate was not restored: %+v", snapshot.Warming)
		}
		if !record.WarmDeadline.Equal(deadline) {
			t.Fatalf("deadline = %s, want %s", record.WarmDeadline, deadline)
		}
		if !bytes.Equal(record.Plan, request.Plan) {
			t.Fatalf("candidate plan = %s", record.Plan)
		}

		gate := record.Gate["dp-1"]
		nack, err := takeover.HandlePrepared(ctx, "dp-1", syncv1.Prepared{
			ReleaseID:           record.ReleaseID,
			CandidateRevision:   record.CandidateRevision,
			PlanDigest:          record.PlanDigest,
			AdmissionGeneration: gate.AdmissionGeneration,
			SessionGeneration:   session,
		})
		if err != nil || nack != nil {
			t.Fatalf("prepared after takeover: nack=%+v err=%v", nack, err)
		}
		committed := takeover.Snapshot()
		if committed.CommittedRevision != "rev-2" {
			t.Fatalf("committed revision = %q", committed.CommittedRevision)
		}
		commitCount := len(committed.CommitRecords)
		if _, err := takeover.BeginRelease(ctx, request); err != nil {
			t.Fatalf("idempotent resubmit: %v", err)
		}
		if got := len(takeover.Snapshot().CommitRecords); got != commitCount {
			t.Fatalf("commit records grew from %d to %d", commitCount, got)
		}
	})
}

func otherSnapshot(ctx context.Context, factory storeFactory, key storev1.Key) (storev1.Object, error) {
	other, err := factory.open()
	if err != nil {
		return storev1.Object{}, err
	}
	defer func() { _ = other.Close(context.Background()) }()
	return other.Snapshot(ctx, key)
}

func bootstrapMember(ctx context.Context, t *testing.T, coordinator *release.Coordinator) string {
	t.Helper()
	record, err := coordinator.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-1",
		CandidateRevision: "rev-1",
		PlanDigest:        "sha256:one",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-1"}`),
		WarmDeadline:      time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != release.StatusConverged {
		t.Fatalf("bootstrap status = %q", record.Status)
	}
	hello, nack, err := coordinator.HandleHello(ctx, syncv1.Hello{
		InstanceID:   "dp-1",
		SyncVersions: []string{"sync/v1"},
	})
	if err != nil || nack != nil {
		t.Fatalf("hello: nack=%+v err=%v", nack, err)
	}
	activate := currentActivate(t, coordinator, "dp-1")
	if nack, err := coordinator.HandleAppliedForSession(ctx, "dp-1", syncv1.Applied{
		ReleaseID:         activate.ReleaseID,
		ReleaseGroup:      activate.ReleaseGroup,
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: hello.SessionGeneration,
	}); err != nil || nack != nil {
		t.Fatalf("apply: nack=%+v err=%v", nack, err)
	}
	grant, nack, err := coordinator.HandleRequestAdmissionForSession(ctx, "dp-1", syncv1.RequestAdmission{
		ReleaseID:         activate.ReleaseID,
		ReleaseGroup:      activate.ReleaseGroup,
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: hello.SessionGeneration,
	})
	if err != nil || nack != nil || grant == nil {
		t.Fatalf("admission: grant=%+v nack=%+v err=%v", grant, nack, err)
	}
	return hello.SessionGeneration
}

func currentActivate(t *testing.T, coordinator *release.Coordinator, instanceID string) syncv1.Activate {
	t.Helper()
	for _, message := range coordinator.CommandsForMember(instanceID) {
		if message.Activate != nil {
			return *message.Activate
		}
	}
	t.Fatal("missing Activate command")
	return syncv1.Activate{}
}

func uniqueName(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), uniqueSequence.Add(1))
}
