package revocations

import (
	"context"
	"errors"
	"fmt"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/revocationref"
)

// ErrPlanVersionRevoked marks a plan that references a permanently revoked version.
var ErrPlanVersionRevoked = errors.New("release references a revoked version")

// CheckPlan checks references in a consistent snapshot. The returned watermark
// (including zero) must still match in the release transaction. A nil
// watermark means the plan has no revocable reference.
func (a *Authority) CheckPlan(ctx context.Context, group string, plan planv1.Plan) (*uint64, error) {
	refs := revocationref.PlanVersions(plan)
	if len(refs) == 0 {
		return nil, nil
	}
	snapshot, err := a.Snapshot(ctx, group)
	if err != nil {
		return nil, err
	}
	for _, record := range snapshot.Records {
		if _, exists := refs[revocationref.Ref{Kind: record.Kind, VersionID: record.VersionID}]; exists {
			return nil, fmt.Errorf("%w: %s %q", ErrPlanVersionRevoked, record.Kind, record.VersionID)
		}
	}
	return &snapshot.Watermark, nil
}
