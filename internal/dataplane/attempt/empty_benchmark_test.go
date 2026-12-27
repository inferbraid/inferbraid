package attempt

import (
	"context"
	"testing"
)

func BenchmarkMaintainWithoutLeases(b *testing.B) {
	b.ReportAllocs()
	ctx := b.Context()
	for b.Loop() {
		c := NewCoordinator(ctx, "request", nil, Authorization{})
		c.Maintain(ctx)
		if err := c.Finish(ctx, ""); err != nil {
			b.Fatal(err)
		}
	}
}

func TestMaintainWithoutLeasesPreservesCancellation(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := NewCoordinator(parent, "empty", nil, Authorization{})
	ctx := c.Maintain(parent)
	if c.renewing {
		t.Fatal("empty coordinator started renewal")
	}
	cancel()
	if ctx.Err() != context.Canceled {
		t.Fatal("parent cancellation lost")
	}
	if err := c.Finish(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestMaintainRacingFinish(t *testing.T) {
	for range 100 {
		c := NewCoordinator(t.Context(), "empty", nil, Authorization{})
		done := make(chan context.Context, 1)
		go func() { done <- c.Maintain(t.Context()) }()
		if err := c.Finish(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if ctx := <-done; ctx.Err() == nil {
			t.Fatal("maintenance outlived Finish")
		}
	}
}
