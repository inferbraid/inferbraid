package app

import (
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

func TestFindExplainEntryRequiresNamespaceMatch(t *testing.T) {
	t.Parallel()
	entries := []planv1.EntryMatch{
		{EntryID: "chat", Namespace: "default", Listener: "default-listener"},
		{EntryID: "chat", Namespace: "team-a", Listener: "team-listener"},
	}
	for _, tc := range []struct {
		name      string
		namespace string
		entryID   string
		wantNS    string
		wantFound bool
	}{
		{name: "default when unset", namespace: "", entryID: "chat", wantNS: "default", wantFound: true},
		{name: "explicit default", namespace: "default", entryID: "chat", wantNS: "default", wantFound: true},
		{name: "explicit team", namespace: "team-a", entryID: "chat", wantNS: "team-a", wantFound: true},
		{name: "unknown namespace is not found", namespace: "team-b", entryID: "chat", wantFound: false},
		{name: "unknown entry is not found", namespace: "team-a", entryID: "other", wantFound: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry, found := findExplainEntry(entries, tc.namespace, tc.entryID)
			if found != tc.wantFound {
				t.Fatalf("found = %v, want %v", found, tc.wantFound)
			}
			if found && explainNamespace(entry.Namespace) != tc.wantNS {
				t.Fatalf("entry namespace = %q, want %q", entry.Namespace, tc.wantNS)
			}
		})
	}
}
