// Package adminclient is the Core-side Admin HTTP client used by the CLI.
// It mirrors the Operator adminclient contract without importing the operator module.
package adminclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
)

const maxResponseBytes = 4 << 20

// Config configures an Admin HTTP client.
type Config struct {
	Endpoint    string
	BearerToken string
	HTTPClient  *http.Client
}

// Client talks to the Admin REST API.
type Client struct {
	endpoint    string
	bearerToken string
	httpClient  *http.Client
}

// New validates the endpoint and returns an Admin client.
func New(config Config) (*Client, error) {
	endpoint := strings.TrimRight(config.Endpoint, "/")
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("parse Admin endpoint: %w", err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, errors.New("admin endpoint must be an absolute HTTP or HTTPS URL")
	}
	httpClient := config.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		endpoint:    endpoint,
		bearerToken: config.BearerToken,
		httpClient:  httpClient,
	}, nil
}

// PutEntry writes an Entry declaration.
func (c *Client) PutEntry(
	ctx context.Context,
	namespace, name, ifMatch string,
	spec adminv1.EntrySpec,
) (adminv1.Entry, error) {
	var output adminv1.Entry
	err := c.doJSON(ctx, http.MethodPut, resourcePath(namespace, "entries", name), ifMatch, spec, &output)
	return output, err
}

// GetEntry reads an Entry declaration.
func (c *Client) GetEntry(ctx context.Context, namespace, name string) (adminv1.Entry, error) {
	var output adminv1.Entry
	err := c.doJSON(ctx, http.MethodGet, resourcePath(namespace, "entries", name), "", nil, &output)
	return output, err
}

// PutRoute writes a ModelRoute declaration.
func (c *Client) PutRoute(
	ctx context.Context,
	namespace, entryID, routeKey, ifMatch string,
	spec adminv1.ModelRouteSpec,
) (adminv1.ModelRoute, error) {
	var output adminv1.ModelRoute
	err := c.doJSON(
		ctx,
		http.MethodPut,
		resourcePath(namespace, "entries", entryID, "routes", routeKey),
		ifMatch,
		spec,
		&output,
	)
	return output, err
}

// PutPool writes a BackendPool declaration.
func (c *Client) PutPool(
	ctx context.Context,
	namespace, name, ifMatch string,
	spec adminv1.BackendPoolSpec,
) (adminv1.BackendPool, error) {
	var output adminv1.BackendPool
	err := c.doJSON(ctx, http.MethodPut, resourcePath(namespace, "pools", name), ifMatch, spec, &output)
	return output, err
}

// PutCredential writes credential material. The response never contains material.
func (c *Client) PutCredential(
	ctx context.Context,
	namespace, name, ifMatch string,
	input adminv1.CredentialWrite,
) (adminv1.Credential, error) {
	var output adminv1.Credential
	err := c.doJSON(
		ctx,
		http.MethodPut,
		resourcePath(namespace, "credentials", name),
		ifMatch,
		input,
		&output,
	)
	return output, err
}

// GetCredential reads credential metadata. Material is never returned by Admin.
func (c *Client) GetCredential(
	ctx context.Context,
	namespace, name string,
) (adminv1.Credential, error) {
	var output adminv1.Credential
	err := c.doJSON(
		ctx,
		http.MethodGet,
		resourcePath(namespace, "credentials", name),
		"",
		nil,
		&output,
	)
	return output, err
}

// PreviewRelease compiles selections without publishing.
func (c *Client) PreviewRelease(
	ctx context.Context,
	in adminv1.PreviewRequest,
) (adminv1.PreviewResponse, error) {
	var output adminv1.PreviewResponse
	err := c.doJSON(ctx, http.MethodPost, "/admin/v1/releases/preview", "", in, &output)
	return output, err
}

// CreateRelease submits an idempotent release.
func (c *Client) CreateRelease(
	ctx context.Context,
	in adminv1.ReleaseRequest,
) (adminv1.Release, error) {
	var output adminv1.Release
	err := c.doJSON(ctx, http.MethodPost, "/admin/v1/releases", "", in, &output)
	return output, err
}

// LookupRelease resolves an ambiguous submission without sending it again.
func (c *Client) LookupRelease(ctx context.Context, group, key string) (adminv1.Release, error) {
	var out adminv1.Release
	q := url.Values{"releaseGroup": {group}, "requestId": {key}}
	err := c.doJSON(ctx, http.MethodGet, "/admin/v1/release-requests?"+q.Encode(), "", nil, &out)
	return out, err
}

// MatchRelease requires positive evidence from the authorized lookup. An
// older Admin may ignore the query, so a 200 response alone is insufficient.
func (c *Client) MatchRelease(ctx context.Context, req adminv1.ReleaseRequest) (adminv1.Release, bool) {
	var out struct {
		adminv1.Release
		IntentMatched bool `json:"intentMatched"`
	}
	q := url.Values{"releaseGroup": {req.ReleaseGroup}, "requestId": {req.RequestID}, "intentDigest": {req.IntentDigest()}}
	err := c.doJSON(ctx, http.MethodGet, "/admin/v1/release-requests?"+q.Encode(), "", nil, &out)
	return out.Release, err == nil && out.IntentMatched && out.ID != "" && out.RequestID == req.RequestID && out.ReleaseGroup == req.ReleaseGroup && out.BaseRevision == req.BaseRevision && out.CandidateRevision != "" && out.PlanDigest != ""
}

// GetRelease reads release state and member progress.
func (c *Client) GetRelease(ctx context.Context, id string) (adminv1.Release, error) {
	var output adminv1.Release
	err := c.doJSON(ctx, http.MethodGet, "/admin/v1/releases/"+url.PathEscape(id), "", nil, &output)
	return output, err
}

// GetStatus reads control-plane status.
func (c *Client) GetStatus(ctx context.Context) (adminv1.Status, error) {
	var output adminv1.Status
	err := c.doJSON(ctx, http.MethodGet, "/admin/v1/status", "", nil, &output)
	return output, err
}

// Explain requests a side-effect-free diagnostic explanation.
func (c *Client) Explain(
	ctx context.Context,
	in adminv1.ExplainRequest,
) (adminv1.ExplainResponse, error) {
	var output adminv1.ExplainResponse
	err := c.doJSON(ctx, http.MethodPost, "/admin/v1/diagnostics/explain", "", in, &output)
	return output, err
}

func (c *Client) doJSON(
	ctx context.Context,
	method, path, ifMatch string,
	input, output any,
) error {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return fmt.Errorf("encode Admin request: %w", err)
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, body)
	if err != nil {
		return fmt.Errorf("create Admin request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.bearerToken != "" {
		request.Header.Set("Authorization", "Bearer "+c.bearerToken)
	}
	if ifMatch != "" {
		request.Header.Set("If-Match", ifMatch)
	}

	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("call Admin API: %w", err)
	}
	defer response.Body.Close()
	reader := io.LimitReader(response.Body, maxResponseBytes)
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		var apiErr adminv1.APIError
		if err := json.NewDecoder(reader).Decode(&apiErr); err != nil {
			return fmt.Errorf("admin API returned %s", response.Status)
		}
		if apiErr.Status == 0 {
			apiErr.Status = response.StatusCode
		}
		return &apiErr
	}
	if output == nil || response.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, reader)
		return nil
	}
	if err := json.NewDecoder(reader).Decode(output); err != nil {
		return fmt.Errorf("decode Admin response: %w", err)
	}
	return nil
}

func resourcePath(namespace string, segments ...string) string {
	escaped := make([]string, 0, len(segments)+1)
	escaped = append(escaped, url.PathEscape(namespace))
	for _, segment := range segments {
		escaped = append(escaped, url.PathEscape(segment))
	}
	return "/admin/v1/namespaces/" + strings.Join(escaped, "/")
}
