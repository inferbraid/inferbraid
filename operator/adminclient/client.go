// Package adminclient provides a Kubernetes-independent Admin HTTP client.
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

type Config struct {
	Endpoint    string
	BearerToken string
	HTTPClient  *http.Client
}

type Client struct {
	endpoint    string
	bearerToken string
	httpClient  *http.Client
}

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

func (c *Client) PutEntry(
	ctx context.Context,
	namespace, name, ifMatch string,
	spec adminv1.EntrySpec,
) (adminv1.Entry, error) {
	var output adminv1.Entry
	err := c.doJSON(ctx, http.MethodPut, resourcePath(namespace, "entries", name), ifMatch, spec, &output)
	return output, err
}

func (c *Client) GetEntry(ctx context.Context, namespace, name string) (adminv1.Entry, error) {
	var output adminv1.Entry
	err := c.doJSON(ctx, http.MethodGet, resourcePath(namespace, "entries", name), "", nil, &output)
	return output, err
}

func (c *Client) DeleteEntry(ctx context.Context, namespace, name, ifMatch string) error {
	return c.doJSON(ctx, http.MethodDelete, resourcePath(namespace, "entries", name), ifMatch, nil, nil)
}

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

func (c *Client) GetRoute(
	ctx context.Context,
	namespace, entryID, routeKey string,
) (adminv1.ModelRoute, error) {
	var output adminv1.ModelRoute
	err := c.doJSON(
		ctx,
		http.MethodGet,
		resourcePath(namespace, "entries", entryID, "routes", routeKey),
		"",
		nil,
		&output,
	)
	return output, err
}

func (c *Client) DeleteRoute(
	ctx context.Context,
	namespace, entryID, routeKey, ifMatch string,
) error {
	return c.doJSON(
		ctx,
		http.MethodDelete,
		resourcePath(namespace, "entries", entryID, "routes", routeKey),
		ifMatch,
		nil,
		nil,
	)
}

func (c *Client) PutPool(
	ctx context.Context,
	namespace, name, ifMatch string,
	spec adminv1.BackendPoolSpec,
) (adminv1.BackendPool, error) {
	var output adminv1.BackendPool
	err := c.doJSON(ctx, http.MethodPut, resourcePath(namespace, "pools", name), ifMatch, spec, &output)
	return output, err
}

func (c *Client) GetPool(ctx context.Context, namespace, name string) (adminv1.BackendPool, error) {
	var output adminv1.BackendPool
	err := c.doJSON(ctx, http.MethodGet, resourcePath(namespace, "pools", name), "", nil, &output)
	return output, err
}

func (c *Client) DeletePool(ctx context.Context, namespace, name, ifMatch string) error {
	return c.doJSON(ctx, http.MethodDelete, resourcePath(namespace, "pools", name), ifMatch, nil, nil)
}

func (c *Client) PutPluginVersion(
	ctx context.Context,
	namespace, name, version, ifMatch string,
	spec adminv1.PluginVersionSpec,
) (adminv1.PluginVersion, error) {
	var output adminv1.PluginVersion
	err := c.doJSON(
		ctx,
		http.MethodPut,
		resourcePath(namespace, "plugins", name, "versions", version),
		ifMatch,
		spec,
		&output,
	)
	return output, err
}

func (c *Client) GetPluginVersion(
	ctx context.Context,
	namespace, name, version string,
) (adminv1.PluginVersion, error) {
	var output adminv1.PluginVersion
	err := c.doJSON(
		ctx,
		http.MethodGet,
		resourcePath(namespace, "plugins", name, "versions", version),
		"",
		nil,
		&output,
	)
	return output, err
}

func (c *Client) DeletePluginVersion(
	ctx context.Context,
	namespace, name, version, ifMatch string,
) error {
	return c.doJSON(
		ctx,
		http.MethodDelete,
		resourcePath(namespace, "plugins", name, "versions", version),
		ifMatch,
		nil,
		nil,
	)
}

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

func (c *Client) DeleteCredential(ctx context.Context, namespace, name, ifMatch string) error {
	return c.doJSON(
		ctx,
		http.MethodDelete,
		resourcePath(namespace, "credentials", name),
		ifMatch,
		nil,
		nil,
	)
}

func (c *Client) CreateRelease(ctx context.Context, input adminv1.ReleaseRequest) (adminv1.Release, error) {
	var release adminv1.Release
	err := c.doJSON(ctx, http.MethodPost, "/admin/v1/releases", "", input, &release)
	return release, err
}

func (c *Client) GetRelease(ctx context.Context, id string) (adminv1.Release, error) {
	var release adminv1.Release
	err := c.doJSON(ctx, http.MethodGet, "/admin/v1/releases/"+url.PathEscape(id), "", nil, &release)
	return release, err
}

// ReleaseGroupView is the subset of the running Core's Admin status used by the
// Operator. Release.Members does not carry admission state.
type ReleaseGroupView struct {
	CommittedRevision string
	CommittedDigest   string
	Members           []GroupMember
}

type GroupMember struct {
	State               string `json:"state"`
	AdmissionGeneration string `json:"admissionGeneration"`
	AdmissionRevision   string `json:"admissionRevision"`
	AppliedRevision     string `json:"appliedRevision"`
	AppliedPlanDigest   string `json:"appliedPlanDigest"`
}

func (c *Client) GetReleaseGroup(ctx context.Context, group string) (ReleaseGroupView, error) {
	type groupStatus struct {
		Group    string  `json:"releaseGroup"`
		Revision *string `json:"committedRevision"`
		Digest   string  `json:"committedPlanDigest"`
	}
	var status struct {
		groupStatus
		DataPlanes *[]GroupMember `json:"dataPlanes"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/admin/v1/status", "", nil, &status); err != nil {
		return ReleaseGroupView{}, err
	}
	if status.Group != "" && status.DataPlanes != nil && status.Revision != nil {
		if status.Group != group {
			return ReleaseGroupView{}, fmt.Errorf("control plane serves release group %q, not %q", status.Group, group)
		}
		return ReleaseGroupView{*status.Revision, status.Digest, *status.DataPlanes}, nil
	}

	// Merged mode reports a single gateway in /status without naming the
	// release group. Its group endpoint exposes the actual coordinator view.
	var snapshot struct {
		groupStatus
		Members map[string]GroupMember `json:"members"`
		Error   string                 `json:"error"`
	}
	path := "/admin/v1/release-groups/" + url.PathEscape(group) + "/status"
	if err := c.doJSON(ctx, http.MethodGet, path, "", nil, &snapshot); err != nil {
		return ReleaseGroupView{}, err
	}
	if snapshot.Group != group || snapshot.Revision == nil || snapshot.Members == nil || snapshot.Error != "" {
		return ReleaseGroupView{}, fmt.Errorf("control plane returned no authoritative status for release group %q", group)
	}
	view := ReleaseGroupView{CommittedRevision: *snapshot.Revision, CommittedDigest: snapshot.Digest}
	for _, member := range snapshot.Members {
		view.Members = append(view.Members, member)
	}
	return view, nil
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
		defer clear(data)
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
