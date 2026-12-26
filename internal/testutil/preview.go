package testutil

import (
	"encoding/json"
	"net/http"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
)

// PreviewSubmission pairs a test publication with a real preview. Negative
// fixtures still exercise the create endpoint if the preview was rejected.
func PreviewSubmission(t *testing.T, c *http.Client, target string, r adminv1.ReleaseRequest, send func(*testing.T, *http.Client, string, string, string, any) *http.Response) adminv1.ReleaseRequest {
	t.Helper()
	resp := send(t, c, http.MethodPost, target+"/preview", "", adminv1.PreviewRequest{RequestID: r.RequestID, ReleaseGroup: r.ReleaseGroup, BaseRevision: r.BaseRevision, Selections: r.Selections})
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		var p adminv1.PreviewResponse
		if err := json.NewDecoder(resp.Body).Decode(&p); err != nil || p.PreviewRef == "" {
			t.Fatalf("missing preview reference: %v", err)
		}
		r.PreviewRef = p.PreviewRef
	}
	return r
}
