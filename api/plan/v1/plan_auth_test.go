package planv1

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEntryMatchAuthModeRoundTripsAndAffectsDigest(t *testing.T) {
	t.Parallel()

	var public Plan
	if err := json.Unmarshal([]byte(`{
		"entryMatches": [{
			"entryId": "chat",
			"authMode": "public",
			"authMountId": "entry-chat-auth"
		}]
	}`), &public); err != nil {
		t.Fatal(err)
	}
	encoded, err := public.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"authMode":"public"`) {
		t.Fatalf("canonical plan lost entry authMode: %s", encoded)
	}

	var trusted Plan
	if err := json.Unmarshal([]byte(`{
		"entryMatches": [{
			"entryId": "chat",
			"authMode": "trusted",
			"authMountId": "entry-chat-auth"
		}]
	}`), &trusted); err != nil {
		t.Fatal(err)
	}
	publicDigest, err := public.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	trustedDigest, err := trusted.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	if publicDigest == trustedDigest {
		t.Fatalf("authMode did not affect digest: %s", publicDigest)
	}
}
