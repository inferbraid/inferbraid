// Package attempt records per-attempt transport evidence and failure classes.
package attempt

import (
	"context"
	"errors"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// NotSentReason explains why the host knows no upstream request was sent.
type NotSentReason string

const (
	NotSentCanceled       NotSentReason = "canceled_before_send"
	NotSentConnectFailed  NotSentReason = "connect_failed"
	NotSentTargetRejected NotSentReason = "target_rejected"
	NotSentAddressDenied  NotSentReason = "address_denied"
	NotSentTargetChanged  NotSentReason = "target_changed"
)

var (
	// ErrTargetRejected means host validation rejected a target before transport.
	ErrTargetRejected = errors.New("attempt: target rejected")
	// ErrAddressDenied means the target is outside the configured egress boundary.
	ErrAddressDenied = errors.New("attempt: target address denied")
	// ErrTargetChanged means the selected endpoint identity or generation is stale.
	ErrTargetChanged = errors.New("attempt: target identity changed")
)

// Evidence extends the public send evidence with a host reason code.
type Evidence struct {
	plugin.SendEvidence
	NotSentReason NotSentReason `json:"upstreamNotSentReason,omitempty"`
}

// Classify returns conservative send evidence. Any write followed by an error is
// unknown because the host cannot prove whether the upstream processed bytes.
func Classify(wrote bool, err error) Evidence {
	if err == nil {
		state := plugin.SendStateNotSent
		if wrote {
			state = plugin.SendStateSent
		}
		return Evidence{SendEvidence: plugin.SendEvidence{
			State: state, AllStepsNotSent: !wrote,
		}}
	}
	if wrote {
		return Evidence{SendEvidence: plugin.SendEvidence{State: plugin.SendStateUnknown}}
	}
	reason := NotSentConnectFailed
	switch {
	case errors.Is(err, ErrAddressDenied):
		reason = NotSentAddressDenied
	case errors.Is(err, ErrTargetChanged):
		reason = NotSentTargetChanged
	case errors.Is(err, ErrTargetRejected):
		reason = NotSentTargetRejected
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		reason = NotSentCanceled
	}
	return Evidence{
		SendEvidence: plugin.SendEvidence{
			State:           plugin.SendStateNotSent,
			AllStepsNotSent: true,
		},
		NotSentReason: reason,
	}
}

// ClassifyWithConnection is the transport-facing classifier. A connection may
// have reached the upstream before httptrace reports the full request write;
// such a failure is uncertain and must not be replayed by default.
func ClassifyWithConnection(wrote, connected bool, err error) Evidence {
	if err == nil {
		return Classify(wrote, nil)
	}
	if wrote || connected {
		return Evidence{SendEvidence: plugin.SendEvidence{State: plugin.SendStateUnknown}}
	}
	return Classify(false, err)
}
