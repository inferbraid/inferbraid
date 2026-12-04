package plugin

import "fmt"

// Kind classifies plugin outcomes for host policy.
type Kind int

const (
	// KindOK indicates a successful stage result.
	KindOK Kind = iota
	// KindBusinessReject is an intentional business denial (for example 429/403).
	KindBusinessReject
	// KindNoCapacity indicates temporary capacity exhaustion.
	KindNoCapacity
	// KindUnavailable indicates the plugin runtime is unavailable.
	KindUnavailable
	// KindInvalidOutput indicates a contract violation in plugin output.
	KindInvalidOutput
	// KindTimeout indicates the stage deadline was exceeded.
	KindTimeout
	// KindInternal is an unexpected plugin failure.
	KindInternal
)

// Error is a structured plugin failure.
type Error struct {
	Kind    Kind
	Code    string
	Message string
	Cause   error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// NewError constructs a structured plugin error.
func NewError(kind Kind, code, message string) *Error {
	return &Error{Kind: kind, Code: code, Message: message}
}

// WrapError attaches a cause to a structured plugin error.
func WrapError(kind Kind, code, message string, cause error) *Error {
	return &Error{Kind: kind, Code: code, Message: message, Cause: cause}
}
