package upgrade_test

import (
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/deploy/upgrade"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
)

func TestDefaultRollingPlanValidatesWatermarks(t *testing.T) {
	t.Parallel()
	plan := upgrade.DefaultRollingPlan("rev-compat", 9, "20")
	if err := plan.Validate(9, "20"); err != nil {
		t.Fatal(err)
	}
	if err := plan.Validate(8, "20"); err == nil {
		t.Fatal("expected revocation watermark regression to fail")
	}
}

func TestSchemaWindowBlocksEarlyContract(t *testing.T) {
	t.Parallel()
	window := upgrade.SchemaWindow{
		Component: "store", ExpandFrom: "1", ExpandTo: "2",
		RollbackUntil: time.Now().UTC().Add(time.Hour),
	}
	if err := window.MayContract(time.Now().UTC(), nil); err == nil {
		t.Fatal("expected rollback window to block contract")
	}
	_ = withdrawal.SchemaExpand
}
