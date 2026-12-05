package transport

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

// IsEventStream reports whether the response declares the SSE media type.
func IsEventStream(header http.Header) bool {
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	return err == nil && strings.EqualFold(mediaType, "text/event-stream")
}

func doWithStreamBudget(client *http.Client, req *http.Request, firstResponseTimeout time.Duration) (*http.Response, error) {
	totalTimeout := client.Timeout
	client.Timeout = 0

	ctx, cancel := context.WithCancelCause(req.Context())
	ctxTimeout := func() { cancel(context.DeadlineExceeded) }
	start := time.Now()
	headerTimeout := firstResponseTimeout
	if totalTimeout > 0 {
		headerTimeout = min(headerTimeout, totalTimeout)
	}
	timer := time.AfterFunc(headerTimeout, ctxTimeout)
	resp, err := client.Do(req.WithContext(ctx)) //nolint:gosec // G704: same host-validated request as roundTrip
	if !timer.Stop() {
		ctxTimeout()
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, context.DeadlineExceeded
	}
	if err != nil {
		cancel(nil)
		return resp, err
	}

	// The whole-request budget also covers SSE bodies. First-content and idle
	// deadlines are enforced by the proxy; this is the hard outer lifetime.
	var bodyTimer *time.Timer
	if totalTimeout > 0 {
		remaining := totalTimeout - time.Since(start)
		if remaining <= 0 {
			_ = resp.Body.Close()
			cancel(nil)
			return nil, context.DeadlineExceeded
		}
		bodyTimer = time.AfterFunc(remaining, ctxTimeout)
	}
	resp.Body = &budgetBody{
		ReadCloser: resp.Body, ctx: ctx,
		closeBudget: func() {
			if bodyTimer != nil {
				bodyTimer.Stop()
			}
			cancel(nil)
		},
	}
	return resp, nil
}

type budgetBody struct {
	io.ReadCloser
	ctx         context.Context
	closeBudget func()
}

func (b *budgetBody) Read(p []byte) (int, error) {
	if cause := context.Cause(b.ctx); cause != nil {
		return 0, cause
	}
	n, err := b.ReadCloser.Read(p)
	if cause := context.Cause(b.ctx); err != nil && cause != nil && !errors.Is(err, cause) {
		return n, cause
	}
	return n, err
}

func (b *budgetBody) Close() error {
	b.closeBudget()
	return b.ReadCloser.Close()
}
