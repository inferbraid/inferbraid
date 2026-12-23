package grpccarrier

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestCancellationIsNotTimeout(t *testing.T) {
	err := mapRPCError(status.Error(codes.Canceled, "canceled"))
	if e, ok := errors.AsType[*plugin.Error](err); !ok || e.Kind == plugin.KindTimeout || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type ackClient struct {
	ack   *pluginv1.EventAck
	calls int
}

func (c *ackClient) ConsumeEvents(context.Context, *pluginv1.EventBatch, ...grpc.CallOption) (*pluginv1.EventAck, error) {
	c.calls++
	return c.ack, nil
}

func TestObserverWireAck(t *testing.T) {
	for _, valid := range []bool{false, true} {
		c := &ackClient{ack: &pluginv1.EventAck{Dropped: 1}}
		if !valid {
			c.ack.Accepted = 1
		}
		obs := protobufObserver{&protobufInstance{observer: c, slots: make(chan struct{}, 1), limits: Limits{DefaultDeadline: time.Second}}}
		ack, err := obs.ConsumeEvents(plugin.WithCall(t.Context(), plugin.CallContext{Mode: plugin.CallModeLive}), plugin.EventBatch{Events: []plugin.Event{{}}})
		e, ok := errors.AsType[*plugin.Error](err)
		if c.calls != 1 || valid && (err != nil || ack.Dropped != 1) || !valid && (!ok || e.Code != "invalid_event_ack") {
			t.Fatalf("valid=%t calls=%d ack=%v err=%v", valid, c.calls, ack, err)
		}
	}
}
