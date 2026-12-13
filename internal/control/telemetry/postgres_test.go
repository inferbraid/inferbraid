package telemetry

import "testing"

func TestPostgresPlaceholdersRebindSharedQueries(t *testing.T) {
	t.Parallel()
	if got := postgresPlaceholders("SELECT ? , ? , ?"); got != "SELECT $1 , $2 , $3" {
		t.Fatalf("rebound query = %q", got)
	}
	if got := prepare("SELECT ?", nil); got != "SELECT ?" {
		t.Fatalf("sqlite query = %q", got)
	}
	if _, err := OpenPostgres(t.Context(), PostgresOptions{}); err == nil {
		t.Fatal("empty postgres DSN must be rejected before any path handling")
	}
}
