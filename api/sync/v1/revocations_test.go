package syncv1_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

func TestRevocationSnapshotUsesStableContractFields(t *testing.T) {
	t.Parallel()
	snapshot := syncv1.RevocationSnapshot{
		ReleaseGroup: "group-a",
		Watermark:    7,
		Records: []syncv1.RevocationRecord{{
			RequestID:      "request-1",
			ReleaseGroup:   "group-a",
			Kind:           syncv1.RevocationKindCredential,
			VersionID:      "default/upstream@v1",
			Watermark:      7,
			RevokedAt:      time.Unix(1_000, 0).UTC(),
			CancelInFlight: true,
			HardDeadline:   time.Unix(1_200, 0).UTC(),
		}},
	}
	payload, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	text := string(payload)
	for _, field := range []string{
		`"releaseGroup":"group-a"`, `"watermark":7`, `"requestId":"request-1"`,
		`"kind":"credential"`, `"versionId":"default/upstream@v1"`,
		`"cancelInFlight":true`, `"hardDeadline":"1970-01-01T00:20:00Z"`,
	} {
		if !strings.Contains(text, field) {
			t.Fatalf("snapshot %s is missing %s", text, field)
		}
	}
	if got := syncv1.Digest(payload); !strings.HasPrefix(got, "sha256:") || len(got) != 71 {
		t.Fatalf("digest = %q", got)
	}
}
