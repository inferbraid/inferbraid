// Package transport provides controlled outbound networking for the data plane.
package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Options configures host-controlled outbound HTTP.
type Options struct {
	ConnectTimeout        time.Duration
	ResponseHeaderTimeout time.Duration
	RequestTimeout        time.Duration
	AllowLoopback         bool
	AllowedCIDRs          []netip.Prefix
	AllowedHosts          []string
	Resolver              *net.Resolver
}

// Credential is injected only after the target passes host validation.
type Credential struct {
	Header string
	Value  string
}

// Attempt describes one already-scheduled, single-endpoint send.
type Attempt struct {
	Request          *http.Request
	TargetID         string
	TargetGeneration string
	RequireHTTPS     bool
	Revalidate       func(targetID, generation string) bool
	Credential       *Credential
	CallerAuthFields []string
	// FirstResponseTimeout opts into SSE responses with a caller-managed body
	// deadline while bounding how long it takes to obtain response headers.
	FirstResponseTimeout time.Duration
}

// HTTPClient performs context-aware HTTP round trips and reports upstream send evidence.
type HTTPClient struct {
	Client  *http.Client
	options Options
}

// NewHTTPClient returns a client with the given timeout when c is nil.
func NewHTTPClient(timeout time.Duration) *HTTPClient {
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	return NewHTTPClientWithOptions(Options{RequestTimeout: timeout})
}

// WithConnectTimeout returns a shallow client copy with a bounded dial timeout.
// It does not mutate the shared client used by other requests.
func (c *HTTPClient) WithConnectTimeout(timeout time.Duration) *HTTPClient {
	if c == nil || c.Client == nil || timeout <= 0 {
		return c
	}
	clone := *c
	client := *c.Client
	if transport, ok := client.Transport.(*http.Transport); ok {
		transport = transport.Clone()
		transport.DialContext = (&net.Dialer{Timeout: timeout}).DialContext
		client.Transport = transport
	}
	clone.Client = &client
	clone.options.ConnectTimeout = timeout
	return &clone
}

// WithRequestTimeout returns a shallow client copy with a different whole-request
// budget. It does not mutate the shared client used by other requests.
func (c *HTTPClient) WithRequestTimeout(timeout time.Duration) *HTTPClient {
	if c == nil || c.Client == nil || timeout <= 0 {
		return c
	}
	clone := *c
	client := *c.Client
	client.Timeout = timeout
	clone.Client = &client
	clone.options.RequestTimeout = timeout
	return &clone
}

// NewHTTPClientWithOptions returns a client with redirects and automatic
// replay disabled.
func NewHTTPClientWithOptions(options Options) *HTTPClient {
	if options.RequestTimeout == 0 {
		options.RequestTimeout = 30 * time.Second
	}
	if options.ConnectTimeout == 0 {
		options.ConnectTimeout = 5 * time.Second
	}
	if options.Resolver == nil {
		options.Resolver = net.DefaultResolver
	}
	dialer := &net.Dialer{Timeout: options.ConnectTimeout}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = dialer.DialContext
	if options.ResponseHeaderTimeout > 0 {
		tr.ResponseHeaderTimeout = options.ResponseHeaderTimeout
	}
	return &HTTPClient{
		Client: &http.Client{
			Timeout:   options.RequestTimeout,
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		options: options,
	}
}

// RoundTrip executes the request with ctx and classifies whether upstream bytes may have been sent.
func (c *HTTPClient) RoundTrip(ctx context.Context, req *http.Request) (*http.Response, plugin.SendState, error) {
	resp, evidence, err := c.roundTrip(ctx, req, 0)
	return resp, evidence.State, err
}

// RoundTripStreaming allows SSE responses to outlive the non-streaming request
// budget. The caller must enforce first-content and idle deadlines on the body.
func (c *HTTPClient) RoundTripStreaming(ctx context.Context, req *http.Request, firstResponseTimeout time.Duration) (*http.Response, plugin.SendState, error) {
	resp, evidence, err := c.roundTrip(ctx, req, firstResponseTimeout)
	return resp, evidence.State, err
}

// Execute revalidates endpoint identity and egress policy immediately before
// each attempt, then injects the upstream credential and performs one send.
func (c *HTTPClient) Execute(ctx context.Context, in Attempt) (*http.Response, attempt.Evidence, error) {
	if c == nil || c.Client == nil {
		err := errors.New("transport: nil HTTP client")
		return nil, attempt.Classify(false, err), err
	}
	if in.Request == nil {
		err := errors.New("transport: nil request")
		return nil, attempt.Classify(false, err), err
	}
	if in.Revalidate == nil || !in.Revalidate(in.TargetID, in.TargetGeneration) {
		err := fmt.Errorf("%w: %w", attempt.ErrTargetRejected, attempt.ErrTargetChanged)
		return nil, attempt.Classify(false, attempt.ErrTargetChanged), err
	}
	validationCtx := ctx
	var responseDeadline time.Time
	if in.FirstResponseTimeout > 0 {
		responseDeadline = time.Now().Add(in.FirstResponseTimeout)
		var cancel context.CancelFunc
		validationCtx, cancel = context.WithDeadline(ctx, responseDeadline)
		defer cancel()
	}
	if err := c.validateTarget(validationCtx, in.Request.URL, in.RequireHTTPS); err != nil {
		if ctxErr := validationCtx.Err(); ctxErr != nil {
			return nil, attempt.Classify(false, ctxErr), ctxErr
		}
		return nil, attempt.Classify(false, attempt.ErrAddressDenied), fmt.Errorf(
			"%w: %w: %w", attempt.ErrTargetRejected, attempt.ErrAddressDenied, err)
	}

	req := in.Request.Clone(ctx)
	req.Header = in.Request.Header.Clone()
	stripCallerCredentials(req.Header, in.CallerAuthFields)
	if in.Credential != nil {
		header := strings.TrimSpace(in.Credential.Header)
		if header == "" {
			header = "Authorization"
		}
		req.Header.Set(header, in.Credential.Value)
	}
	if responseDeadline.IsZero() {
		return c.roundTrip(ctx, req, 0)
	}
	budget := time.Until(responseDeadline)
	if budget <= 0 {
		return nil, attempt.Classify(false, context.DeadlineExceeded), context.DeadlineExceeded
	}
	return c.roundTrip(ctx, req, budget)
}

func (c *HTTPClient) roundTrip(ctx context.Context, req *http.Request, firstResponseTimeout time.Duration) (*http.Response, attempt.Evidence, error) {
	if c == nil || c.Client == nil {
		err := errors.New("transport: nil HTTP client")
		return nil, attempt.Classify(false, err), err
	}
	if req == nil {
		err := errors.New("transport: nil request")
		return nil, attempt.Classify(false, err), err
	}
	req = req.Clone(ctx)
	var wrote atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) {
			wrote.Store(true)
		},
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))

	client := *c.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var resp *http.Response
	var err error
	if firstResponseTimeout > 0 {
		resp, err = doWithStreamBudget(&client, req, firstResponseTimeout)
	} else {
		resp, err = client.Do(req) //nolint:gosec // G704: host validates plan-selected targets in Execute
	}
	evidence := attempt.Classify(wrote.Load(), err)
	if err != nil {
		return resp, evidence, err
	}
	if resp == nil {
		err = errors.New("transport: nil response without error")
		return nil, attempt.Classify(wrote.Load(), err), err
	}
	return resp, evidence, nil
}

func (c *HTTPClient) validateTarget(ctx context.Context, target *url.URL, requireHTTPS bool) error {
	if target == nil || target.Hostname() == "" || target.User != nil {
		return errors.New("invalid target URL")
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return fmt.Errorf("unsupported target scheme %q", target.Scheme)
	}
	if requireHTTPS && target.Scheme != "https" {
		return errors.New("external target requires https")
	}

	host := strings.ToLower(strings.TrimSuffix(target.Hostname(), "."))
	hostAllowed := matchesHost(host, c.options.AllowedHosts)
	if ip, err := netip.ParseAddr(host); err == nil {
		return c.validateAddress(ip.Unmap(), hostAllowed)
	}
	if hostAllowed {
		return nil
	}
	resolver := c.options.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	addresses, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("resolve target %q: %w", host, err)
	}
	if len(addresses) == 0 {
		return fmt.Errorf("target %q resolved to no addresses", host)
	}
	for _, address := range addresses {
		if err := c.validateAddress(address.Unmap(), false); err != nil {
			return err
		}
	}
	return nil
}

func (c *HTTPClient) validateAddress(address netip.Addr, hostAllowed bool) error {
	if hostAllowed || inPrefixes(address, c.options.AllowedCIDRs) {
		return nil
	}
	if address.IsLoopback() {
		if c.options.AllowLoopback {
			return nil
		}
		return fmt.Errorf("loopback address %s is denied", address)
	}
	if address.IsPrivate() || address.IsLinkLocalUnicast() || address.IsLinkLocalMulticast() ||
		address.IsUnspecified() || address.IsMulticast() {
		return fmt.Errorf("non-public address %s is denied", address)
	}
	return nil
}

func inPrefixes(address netip.Addr, prefixes []netip.Prefix) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func matchesHost(host string, patterns []string) bool {
	for _, pattern := range patterns {
		pattern = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(pattern, ".")))
		if pattern == host || (strings.HasPrefix(pattern, "*.") &&
			strings.HasSuffix(host, pattern[1:]) && host != strings.TrimPrefix(pattern, "*.")) {
			return true
		}
	}
	return false
}

func stripCallerCredentials(header http.Header, additional []string) {
	header.Del("Authorization")
	header.Del("Proxy-Authorization")
	header.Del("Cookie")
	for _, field := range additional {
		if field = strings.TrimSpace(field); field != "" {
			header.Del(field)
		}
	}
}

// DrainAndClose reads and closes the response body when present.
func DrainAndClose(resp *http.Response) error {
	if resp == nil || resp.Body == nil {
		return nil
	}
	_, err := io.Copy(io.Discard, resp.Body)
	closeErr := resp.Body.Close()
	return errors.Join(err, closeErr)
}
