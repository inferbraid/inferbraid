package attempt_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestClassifySendEvidence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		wrote       bool
		err         error
		wantState   plugin.SendState
		wantReason  attempt.NotSentReason
		wantAllNone bool
	}{
		{name: "validation", err: attempt.ErrTargetRejected, wantState: plugin.SendStateNotSent, wantReason: attempt.NotSentTargetRejected, wantAllNone: true},
		{name: "canceled before write", err: context.Canceled, wantState: plugin.SendStateNotSent, wantReason: attempt.NotSentCanceled, wantAllNone: true},
		{name: "canceled after write", wrote: true, err: context.Canceled, wantState: plugin.SendStateUnknown},
		{name: "response", wrote: true, wantState: plugin.SendStateSent},
		{name: "dial failure", err: errors.New("dial failed"), wantState: plugin.SendStateNotSent, wantReason: attempt.NotSentConnectFailed, wantAllNone: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := attempt.Classify(tt.wrote, tt.err)
			if got.State != tt.wantState || got.NotSentReason != tt.wantReason || got.AllStepsNotSent != tt.wantAllNone {
				t.Fatalf("Classify(%v, %v) = %#v", tt.wrote, tt.err, got)
			}
		})
	}
}

func TestClassifyWithConnectionTreatsEarlyPeerCloseAsUnknown(t *testing.T) {
	t.Parallel()
	got := attempt.ClassifyWithConnection(false, true, io.EOF)
	if got.State != plugin.SendStateUnknown {
		t.Fatalf("connected early close = %#v, want unknown send", got)
	}
	dial := attempt.ClassifyWithConnection(false, false, errors.New("dial failed"))
	if dial.State != plugin.SendStateNotSent || !dial.AllStepsNotSent {
		t.Fatalf("failed dial = %#v, want proven not sent", dial)
	}
}
