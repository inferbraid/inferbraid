// Package proxy provides thin reverse-proxy helpers for the data plane.
package proxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	dptransport "github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// AttemptOptions describes a validated, single-endpoint proxy attempt.
type AttemptOptions struct {
	// ValidateFrame receives a bounded SSE frame or "" at EOF. A final
	// frame ends the stream as soon as it has been flushed downstream.
	ValidateFrame func(string) (final bool, err error)
	// ValidateJSON checks complete success bodies within the capture budget.
	// Larger responses pass through without full validation or usage capture.
	ValidateJSON func([]byte) error
	// TransformJSON validates a bounded success body before downstream commitment.
	TransformJSON       func([]byte) ([]byte, error)
	TargetURL           string
	TargetID            string
	TargetGeneration    string
	RequireHTTPS        bool
	Revalidate          func(targetID, generation string) bool
	Credential          *dptransport.Credential
	CallerAuthFields    []string
	HostRequestID       string
	FirstContentTimeout time.Duration
	StreamIdleTimeout   time.Duration
	MaxFrameBytes       int
	Replayable          bool
	TotalTimeout        time.Duration
	// UsageSink receives bounded capture after the response ends. Validated
	// streams account per frame and pass a nil payload instead.
	UsageSink func(payload []byte, stream bool)
}

// Result records response commitment and transport evidence.
type Result struct {
	Committed bool
	Evidence  attempt.Evidence
	// StatusCode is the upstream status once response headers were received.
	StatusCode int
	// BusinessRejected marks a 4xx model rejection, which is not a pool fault.
	BusinessRejected bool
	// StreamAborted marks a committed SSE response that ended before its
	// protocol terminator or natural EOF. Client cancellation does not
	// count as an upstream fault.
	StreamAborted bool
	// FirstContentLatency is measured from the start of the attempt to the
	// first downstream write for both JSON and SSE responses.
	FirstContentLatency time.Duration
	// Stream reports whether the upstream selected an event stream.
	Stream bool
}

const (
	defaultFirstContentTimeout = 30 * time.Second
	defaultStreamIdleTimeout   = 30 * time.Second
)

// Forward copies an inbound request to targetURL and writes the upstream response to w.
// It returns upstream send evidence from the controlled transport.
func Forward(ctx context.Context, client *dptransport.HTTPClient, w http.ResponseWriter, in *http.Request, targetURL string) (plugin.SendState, error) {
	if client == nil {
		return plugin.SendStateNotSent, errors.New("proxy: nil HTTP client")
	}
	out, err := http.NewRequestWithContext(ctx, in.Method, targetURL, in.Body)
	if err != nil {
		return plugin.SendStateNotSent, err
	}
	out.Header = forwardedHeaders(in.Header, nil)

	firstDeadline := time.Now().Add(defaultFirstContentTimeout)
	resp, state, err := client.RoundTripStreaming(ctx, out, defaultFirstContentTimeout)
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		if resp != nil {
			// Upstream returned a response despite transport noise; treat as proxied.
			copyResponse(w, resp)
			return state, nil
		}
		return state, err
	}
	if dptransport.IsEventStream(resp.Header) {
		_, err := copySSE(ctx, w, resp, AttemptOptions{StreamIdleTimeout: defaultStreamIdleTimeout}, firstDeadline)
		return state, err
	}
	copyResponse(w, resp)
	return state, nil
}

// ForwardAttempt proxies one host-selected endpoint without redirects or replay.
// It delays commitment until real first content so a pre-commit timeout can be
// returned as 504 by the caller.
func ForwardAttempt(ctx context.Context, client *dptransport.HTTPClient, w http.ResponseWriter, in *http.Request, options AttemptOptions) (Result, error) {
	if client == nil {
		return Result{}, errors.New("proxy: nil HTTP client")
	}
	if options.TotalTimeout > 0 {
		client = client.WithRequestTimeout(options.TotalTimeout)
	}
	out, err := http.NewRequestWithContext(ctx, in.Method, options.TargetURL, in.Body)
	if err != nil {
		return Result{Evidence: attempt.Classify(false, err)}, err
	}
	out.Header = forwardedHeaders(in.Header, options.CallerAuthFields)
	if options.TransformJSON != nil {
		out.Header.Set("Accept-Encoding", "identity")
	} else if options.ValidateFrame != nil || options.ValidateJSON != nil {
		// Let net/http negotiate and decode gzip. Forwarding the caller's
		// header disables transparent decoding for both SSE and JSON.
		out.Header.Del("Accept-Encoding")
	}
	if requestID := strings.TrimSpace(options.HostRequestID); requestID != "" {
		out.Header.Set("X-Request-Id", requestID)
	}

	if options.FirstContentTimeout == 0 {
		options.FirstContentTimeout = defaultFirstContentTimeout
	}
	if options.StreamIdleTimeout == 0 {
		options.StreamIdleTimeout = defaultStreamIdleTimeout
	}
	start := time.Now()
	firstDeadline := deadlineFromTimeout(options.FirstContentTimeout)
	// A transformed response cannot commit until the complete body is validated.
	if options.TransformJSON != nil && !firstDeadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, firstDeadline)
		defer cancel()
		out = out.WithContext(ctx)
	}
	resp, evidence, err := client.Execute(ctx, dptransport.Attempt{
		Request: out, TargetID: options.TargetID, TargetGeneration: options.TargetGeneration,
		RequireHTTPS: options.RequireHTTPS, Revalidate: options.Revalidate, Credential: options.Credential,
		CallerAuthFields:     options.CallerAuthFields,
		FirstResponseTimeout: options.FirstContentTimeout,
	})
	result := Result{Evidence: evidence}
	if resp != nil && resp.Body != nil {
		defer func(body io.Closer) { _ = body.Close() }(resp.Body)
	}
	if err != nil {
		return result, err
	}
	if resp == nil {
		return result, errors.New("proxy: nil upstream response")
	}
	result.StatusCode = resp.StatusCode
	result.BusinessRejected = resp.StatusCode >= 400 && resp.StatusCode < 500
	stream := dptransport.IsEventStream(resp.Header)
	result.Stream = stream
	// Account once even if validation fails before downstream commitment.
	var usagePayload []byte
	if options.UsageSink != nil {
		defer func() { options.UsageSink(usagePayload, stream) }()
	}
	success := resp.StatusCode >= 200 && resp.StatusCode < 300
	if success && (options.ValidateFrame != nil || options.ValidateJSON != nil) {
		if coding := resp.Header.Get("Content-Encoding"); coding != "" && !strings.EqualFold(coding, "identity") {
			return result, errors.New("proxy: unsupported upstream content encoding")
		}
	}
	switch {
	case !success:
		options.ValidateFrame = nil
	case options.ValidateFrame != nil:
		if !stream {
			return result, errors.New("proxy: expected event stream")
		}
		// A fixed length can hide an abort after the last upstream byte
		// but before the required terminal event.
		resp.Header.Del("Content-Length")
	case options.ValidateJSON != nil:
		if stream {
			return result, errors.New("proxy: expected JSON response")
		}
		raw, readErr := readJSONPrefix(ctx, resp.Body, remaining(firstDeadline))
		if len(raw) <= captureLimit {
			// A truncated transport may still have delivered a complete usage object.
			usagePayload = raw
		}
		if readErr != nil {
			return result, fmt.Errorf("proxy: read JSON: %w", readErr)
		}
		firstDeadline = time.Time{}
		if len(raw) > captureLimit {
			// Send the consumed prefix downstream and then read directly
			// from the original body under the transport's total request budget.
			resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), resp.Body))
		} else {
			if err := options.ValidateJSON(raw); err != nil {
				return result, fmt.Errorf("proxy: validate JSON: %w", err)
			}
			resp.Body = io.NopCloser(bytes.NewReader(raw))
		}
		resp.Header.Set("Content-Type", "application/json")
	case options.TransformJSON != nil:
		if stream {
			return result, errors.New("proxy: expected JSON response")
		}
		const limit = 4 << 20
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if readErr != nil {
			return result, fmt.Errorf("proxy: read JSON: %w", readErr)
		}
		if len(raw) > limit {
			return result, errors.New("proxy: response exceeds JSON limit")
		}
		transformed, transformErr := options.TransformJSON(raw)
		if transformErr != nil {
			return result, fmt.Errorf("proxy: transform JSON: %w", transformErr)
		}
		resp.Header.Del("Content-Length")
		resp.Header.Del("ETag")
		resp.Header.Set("Content-Type", "application/json")
		resp.Body = io.NopCloser(bytes.NewReader(transformed))
	}

	capture := &captureWriter{ResponseWriter: w, started: start}
	if options.UsageSink != nil && (!success || options.ValidateJSON == nil) && (!stream || options.ValidateFrame == nil) {
		capture.maxBytes = captureLimit
	}
	sink := http.ResponseWriter(capture)
	if stream {
		result.Committed, err = copySSE(ctx, sink, resp, options, firstDeadline)
	} else {
		result.Committed, err = copyBody(ctx, sink, resp, remaining(firstDeadline))
	}
	if !capture.firstAt.IsZero() {
		result.FirstContentLatency = capture.firstAt.Sub(start)
	}
	if stream && result.Committed && err != nil && !errors.Is(err, context.Canceled) {
		result.StreamAborted = true
	}
	if capture.maxBytes > 0 {
		usagePayload = capture.bytes()
	}
	return result, err
}

const captureLimit = 4 << 20

// readJSONPrefix only times the first upstream read. The transport enforces
// cancellation and the total deadline during all subsequent reads. One extra
// byte distinguishes a complete body at the limit from a larger response.
func readJSONPrefix(ctx context.Context, body io.Reader, timeout time.Duration) ([]byte, error) {
	buf := make([]byte, 32<<10)
	n, err := readWithTimeout(ctx, body, buf, timeout)
	for err == nil && n < captureLimit+1 {
		if n == len(buf) {
			next := make([]byte, min(2*n+1, captureLimit+1))
			copy(next, buf)
			buf = next
		}
		var count int
		count, err = body.Read(buf[n:])
		n += count
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return buf[:n], err
}

func copyResponse(w http.ResponseWriter, resp *http.Response) {
	if resp == nil {
		return
	}
	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if resp.Body != nil {
		_, _ = io.Copy(w, resp.Body)
	}
}

func copyBody(ctx context.Context, w http.ResponseWriter, resp *http.Response, firstTimeout time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if resp.Body == nil {
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		return true, nil
	}
	buffer := make([]byte, 32*1024)
	n, err := readWithTimeout(ctx, resp.Body, buffer, firstTimeout)
	if cancelErr := ctx.Err(); cancelErr != nil {
		return false, cancelErr
	}
	if err != nil && n == 0 {
		if errors.Is(err, io.EOF) {
			copyHeaders(w.Header(), resp.Header)
			w.WriteHeader(resp.StatusCode)
			return true, nil
		}
		return false, err
	}
	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	committed := true
	if n > 0 {
		if _, writeErr := w.Write(buffer[:n]); writeErr != nil {
			return committed, writeErr
		}
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			return committed, nil
		}
		return committed, err
	}
	_, err = io.Copy(w, resp.Body)
	return committed, err
}

func copySSE(ctx context.Context, w http.ResponseWriter, resp *http.Response, options AttemptOptions, contentDeadline time.Time) (bool, error) {
	maxFrame := options.MaxFrameBytes
	if maxFrame <= 0 {
		maxFrame = 1 << 20
	}
	guarded := attempt.Guarded(ctx)
	if guarded {
		maxFrame = min(maxFrame, 1<<20)
	}
	reader := bufio.NewReaderSize(resp.Body, 32*1024)
	var pending strings.Builder
	committed := false
	for {
		if !contentDeadline.IsZero() && !time.Now().Before(contentDeadline) {
			return committed, fmt.Errorf("proxy: stream content timeout: %w", context.DeadlineExceeded)
		}
		timeout := remaining(contentDeadline)
		remainingBytes := maxFrame
		if guarded {
			remainingBytes -= pending.Len()
		}
		frame, err := readSSEFrame(ctx, reader, timeout, remainingBytes)
		if (!committed || guarded) && ctx.Err() != nil {
			return committed, ctx.Err()
		}
		if frame != "" {
			var final bool
			if options.ValidateFrame != nil {
				var validateErr error
				if final, validateErr = options.ValidateFrame(frame); validateErr != nil {
					return committed, validateErr
				}
			}
			content := isContentFrame(frame)
			if !committed && !content {
				if pending.Len()+len(frame) > maxFrame {
					return false, errors.New("proxy: pre-content SSE buffer exceeded")
				}
				pending.WriteString(frame)
			} else {
				if !committed {
					copyHeaders(w.Header(), resp.Header)
					w.WriteHeader(resp.StatusCode)
					committed = true
					if pending.Len() > 0 {
						if _, writeErr := io.WriteString(w, pending.String()); writeErr != nil {
							return true, writeErr
						}
						pending.Reset()
					}
				}
				if _, writeErr := io.WriteString(w, frame); writeErr != nil {
					return committed, writeErr
				}
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				if final {
					return committed, nil
				}
				if content {
					contentDeadline = deadlineFromTimeout(options.StreamIdleTimeout)
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if options.ValidateFrame != nil {
					if _, validateErr := options.ValidateFrame(""); validateErr != nil {
						return committed, validateErr
					}
				}
				if !committed {
					copyHeaders(w.Header(), resp.Header)
					w.WriteHeader(resp.StatusCode)
					committed = true
				}
				return committed, nil
			}
			return committed, err
		}
	}
}

func deadlineFromTimeout(timeout time.Duration) time.Time {
	if timeout <= 0 {
		return time.Time{}
	}
	return time.Now().Add(timeout)
}

func remaining(deadline time.Time) time.Duration {
	if deadline.IsZero() {
		return 0
	}
	left := time.Until(deadline)
	if left <= 0 {
		return time.Nanosecond
	}
	return left
}

func readSSEFrame(ctx context.Context, reader *bufio.Reader, timeout time.Duration, maxBytes int) (string, error) {
	type outcome struct {
		frame string
		err   error
	}
	result := make(chan outcome, 1)
	go func() {
		frame, err := readBoundedSSEFrame(reader, maxBytes)
		result <- outcome{frame: frame, err: err}
	}()
	var deadline <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		deadline = timer.C
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-deadline:
		return "", fmt.Errorf("proxy: stream content timeout: %w", context.DeadlineExceeded)
	case got := <-result:
		return got.frame, got.err
	}
}

func readBoundedSSEFrame(reader *bufio.Reader, maxBytes int) (string, error) {
	var frame strings.Builder
	continued := false
	for {
		line, err := reader.ReadSlice('\n')
		if frame.Len()+len(line) > maxBytes {
			return "", errors.New("proxy: SSE frame exceeded limit")
		}
		frame.Write(line)
		if errors.Is(err, bufio.ErrBufferFull) {
			continued = true
			continue
		}
		if !continued && (string(line) == "\n" || string(line) == "\r\n") {
			return frame.String(), err
		}
		if err != nil {
			if errors.Is(err, io.EOF) && frame.Len() > 0 {
				return "", io.ErrUnexpectedEOF
			}
			return "", err
		}
		continued = false
	}
}

func isContentFrame(frame string) bool {
	for line := range strings.SplitSeq(frame, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data:") && strings.TrimSpace(strings.TrimPrefix(line, "data:")) != "" {
			return true
		}
	}
	return false
}

func readWithTimeout(ctx context.Context, reader io.Reader, buffer []byte, timeout time.Duration) (int, error) {
	type outcome struct {
		n   int
		err error
	}
	result := make(chan outcome, 1)
	go func() {
		n, err := reader.Read(buffer)
		result <- outcome{n: n, err: err}
	}()
	if timeout <= 0 {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case got := <-result:
			return got.n, got.err
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-timer.C:
		return 0, fmt.Errorf("proxy: first content timeout: %w", context.DeadlineExceeded)
	case got := <-result:
		return got.n, got.err
	}
}

func forwardedHeaders(source http.Header, callerAuthFields []string) http.Header {
	allowed := map[string]struct{}{
		"Accept":            {},
		"Accept-Encoding":   {},
		"Accept-Language":   {},
		"Content-Encoding":  {},
		"Content-Type":      {},
		"Anthropic-Version": {},
		"Openai-Beta":       {},
		"User-Agent":        {},
	}
	credentials := map[string]struct{}{
		http.CanonicalHeaderKey("Authorization"):       {},
		http.CanonicalHeaderKey("Proxy-Authorization"): {},
		http.CanonicalHeaderKey("Cookie"):              {},
	}
	for _, field := range callerAuthFields {
		if field = strings.TrimSpace(field); field != "" {
			credentials[http.CanonicalHeaderKey(field)] = struct{}{}
		}
	}
	result := make(http.Header)
	for name, values := range source {
		canonical := http.CanonicalHeaderKey(name)
		if _, credential := credentials[canonical]; credential {
			continue
		}
		if _, ok := allowed[canonical]; !ok {
			continue
		}
		for _, value := range values {
			result.Add(canonical, value)
		}
	}
	return result
}

type captureWriter struct {
	http.ResponseWriter
	started   time.Time
	firstAt   time.Time
	maxBytes  int
	buf       bytes.Buffer
	truncated bool
}

func (w *captureWriter) WriteHeader(code int) { w.ResponseWriter.WriteHeader(code) }

func (w *captureWriter) Write(data []byte) (int, error) {
	if w.firstAt.IsZero() {
		w.firstAt = time.Now()
	}
	if w.maxBytes > 0 && !w.truncated {
		if w.buf.Len()+len(data) > w.maxBytes {
			w.truncated = true
			w.buf.Reset()
		} else {
			_, _ = w.buf.Write(data)
		}
	}
	return w.ResponseWriter.Write(data)
}

func (w *captureWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *captureWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *captureWriter) bytes() []byte {
	if w.truncated {
		return nil
	}
	return w.buf.Bytes()
}

func copyHeaders(destination, source http.Header) {
	for key, values := range source {
		if strings.EqualFold(key, "X-Request-ID") || strings.EqualFold(key, "Trailer") || strings.EqualFold(key, "Connection") || strings.EqualFold(key, "Transfer-Encoding") {
			continue
		}
		for _, value := range values {
			destination.Add(key, value)
		}
	}
}
