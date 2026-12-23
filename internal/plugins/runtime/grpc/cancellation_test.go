package grpccarrier

import (
	"context"
	"errors"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"testing"
)

func TestCancellationIsNotTimeout(t *testing.T) {
	err := mapRPCError(status.Error(codes.Canceled, "canceled"))
	if e, ok := errors.AsType[*plugin.Error](err); !ok || e.Kind == plugin.KindTimeout || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
