package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/cli"
)

func TestAdminSubcommandHelp(t *testing.T) {
	t.Parallel()

	for _, command := range []string{"apply", "preview", "publish", "status", "explain"} {
		for _, option := range []string{"-h", "--help"} {
			t.Run(command+"/"+option, func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				exit := cli.Run([]string{command, option}, &stdout, &stderr)
				if exit != 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "Usage of "+command+":") ||
					strings.Contains(stderr.String(), "flag: help requested") {
					t.Fatalf("exit = %d, stdout = %q, stderr = %q", exit, stdout.String(), stderr.String())
				}
			})
		}
	}

	var stdout, stderr bytes.Buffer
	if exit := cli.Run([]string{"status", "--unknown"}, &stdout, &stderr); exit != 2 || stdout.Len() != 0 {
		t.Fatalf("invalid flag: exit = %d, stdout = %q", exit, stdout.String())
	}
}

func TestVersionConflictDoesNotOverwrite(t *testing.T) {
	t.Parallel()

	fake := newFakeAdmin()
	t.Cleanup(fake.close)
	client := mustCLI(t, fake.url())

	first := client.ApplyEntry(context.Background(), "default", "chat", "", adminv1.EntrySpec{
		Listener: "public", Host: "api.example.com",
	})
	if first.Outcome != cli.OutcomeApplied {
		t.Fatalf("first apply = %#v", first)
	}
	original := fake.entrySpec("default", "chat")

	conflict := client.ApplyEntry(context.Background(), "default", "chat", "stale-rev", adminv1.EntrySpec{
		Listener: "other", Host: "evil.example.com",
	})
	if conflict.Outcome != cli.OutcomeConflict {
		t.Fatalf("conflict outcome = %#v", conflict)
	}
	if fake.entryRevision("default", "chat") != first.Revision {
		t.Fatalf("revision changed after conflict: %q", fake.entryRevision("default", "chat"))
	}
	got := fake.entrySpec("default", "chat")
	if got.Listener != original.Listener || got.Host != original.Host {
		t.Fatalf("declaration overwritten on conflict: %#v", got)
	}
}

func TestPreviewIsSideEffectFree(t *testing.T) {
	t.Parallel()

	fake := newFakeAdmin()
	t.Cleanup(fake.close)
	client := mustCLI(t, fake.url())

	before := fake.mutateCalls.Load()
	result := client.Preview(context.Background(), cli.PreviewOptions{
		ReleaseGroup: "local",
		BaseRevision: "base-0",
		Selections: []adminv1.ResourceSelection{
			{Namespace: "default", Kind: "Entry", Name: "chat", Revision: "rev-1"},
		},
	})
	if result.Outcome != cli.OutcomePreviewOK {
		t.Fatalf("preview = %#v", result)
	}
	if fake.previewCalls.Load() != 1 {
		t.Fatalf("previewCalls = %d", fake.previewCalls.Load())
	}
	if fake.mutateCalls.Load() != before {
		t.Fatalf("preview mutated Admin state: before=%d after=%d", before, fake.mutateCalls.Load())
	}
	if fake.releaseCount() != 0 {
		t.Fatalf("preview created releases: count=%d", fake.releaseCount())
	}
}

func TestPartialApplyIsNotReportedComplete(t *testing.T) {
	t.Parallel()

	fake := newFakeAdmin()
	t.Cleanup(fake.close)
	client := mustCLI(t, fake.url())

	published := client.Publish(context.Background(), cli.PublishOptions{
		ReleaseID:    "rel-partial",
		ReleaseGroup: "local",
		BaseRevision: "base-1",
		Selections: []adminv1.ResourceSelection{
			{Namespace: "default", Kind: "Entry", Name: "chat", Revision: "rev-1"},
		},
	})
	if published.Outcome != cli.OutcomePublished && published.Outcome != cli.OutcomeNotConverged {
		t.Fatalf("publish = %#v", published)
	}

	fake.setReleaseState("rel-partial", "Committed", []adminv1.ReleaseMemberStatus{
		{InstanceID: "dp-a", Prepared: true, AppliedRevision: "cand-rel-partial"},
		{InstanceID: "dp-b", Prepared: true, AppliedRevision: "old-revision"},
	})

	status := client.Status(context.Background(), cli.StatusOptions{ReleaseID: "rel-partial"})
	if status.Outcome == cli.OutcomeConverged {
		t.Fatalf("partial apply reported complete: %#v", status)
	}
	if status.Outcome != cli.OutcomeCommitted {
		t.Fatalf("partial apply outcome = %#v", status)
	}
}

func TestPublishTimeoutContinuesLookupByOriginalID(t *testing.T) {
	t.Parallel()

	fake := newFakeAdmin()
	t.Cleanup(fake.close)
	client := mustCLI(t, fake.url())

	result := client.Publish(context.Background(), cli.PublishOptions{
		ReleaseID:    "rel-timeout",
		ReleaseGroup: "local",
		BaseRevision: "base-1",
		WaitTimeout:  50 * time.Millisecond,
		PollInterval: 10 * time.Millisecond,
	})
	if result.Outcome != cli.OutcomeTimedOut {
		t.Fatalf("publish wait = %#v", result)
	}
	if result.ReleaseID != "rel-timeout" {
		t.Fatalf("timed out result missing original ID: %#v", result)
	}

	fake.setReleaseState("rel-timeout", "Converged", nil)
	status := client.Status(context.Background(), cli.StatusOptions{ReleaseID: result.ReleaseID})
	if status.Outcome != cli.OutcomeConverged {
		t.Fatalf("continued lookup = %#v", status)
	}
}

func TestSecretsAreNotEchoed(t *testing.T) {
	t.Parallel()

	fake := newFakeAdmin()
	t.Cleanup(fake.close)
	client := mustCLI(t, fake.url())

	secret := "super-secret-token-value"
	result := client.ApplyCredential(context.Background(), "default", "upstream", "", adminv1.CredentialWrite{
		Material: []byte(secret),
		Metadata: map[string]string{"owner": "cli-test"},
	})
	if result.Outcome != cli.OutcomeApplied {
		t.Fatalf("apply credential = %#v", result)
	}
	encoded, err := result.EncodeJSON()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte(secret)) {
		t.Fatalf("secret echoed in result JSON: %s", encoded)
	}
	if strings.Contains(string(encoded), "material") && bytes.Contains(encoded, []byte(secret)) {
		t.Fatalf("material leaked: %s", encoded)
	}
	if !fake.hasCredentialMaterial("default", "upstream") {
		t.Fatal("fake Admin did not retain write-only material server-side")
	}

	credential, err := client.Admin().GetCredential(context.Background(), "default", "upstream")
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(credential)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(secret)) {
		t.Fatalf("GetCredential echoed secret: %s", body)
	}
}

func TestExplainStubWhenAdminUnavailable(t *testing.T) {
	t.Parallel()

	fake := newFakeAdmin()
	t.Cleanup(fake.close)
	client := mustCLI(t, fake.url())

	result := client.Explain(context.Background(), cli.ExplainOptions{
		Namespace: "default",
		EntryID:   "chat",
		Path:      "/v1/chat/completions",
		Model:     "mock-gpt",
	})
	if result.Outcome != cli.OutcomeExplainStub {
		t.Fatalf("explain = %#v", result)
	}
	if !strings.Contains(result.Message, "I-03") {
		t.Fatalf("explain stub should reference I-03 residual: %#v", result)
	}
}

func TestQueryFailureIsMachineReadable(t *testing.T) {
	t.Parallel()

	fake := newFakeAdmin()
	t.Cleanup(fake.close)
	client := mustCLI(t, fake.url())

	result := client.Status(context.Background(), cli.StatusOptions{ReleaseID: "missing"})
	if result.Outcome != cli.OutcomeQueryFailed {
		t.Fatalf("status = %#v", result)
	}
	if result.ReleaseID != "missing" {
		t.Fatalf("release id lost on query failure: %#v", result)
	}
}

func mustCLI(t *testing.T, endpoint string) *cli.Client {
	t.Helper()
	client, err := cli.New(cli.Config{Endpoint: endpoint, BearerToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	return client
}
