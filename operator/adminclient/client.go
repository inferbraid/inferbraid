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
	return c.PutEntryWithAuthMode(ctx, namespace, name, ifMatch, spec, "")
}

// PutEntryWithAuthMode writes the flat Admin Entry body. An empty authMode
// remains omitted for legacy callers; production Core requires an explicit mode.
func (c *Client) PutEntryWithAuthMode(
	ctx context.Context,
	namespace, name, ifMatch string,
	spec adminv1.EntrySpec,
	authMode string,
) (adminv1.Entry, error) {
	input := struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode,omitempty"`
	}{EntrySpec: spec, AuthMode: authMode}
	var output adminv1.Entry
	err := c.doJSON(ctx, http.MethodPut, resourcePath(namespace, "entries", name), ifMatch, input, &output)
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

// DiscoveryClient is the optional Admin discovery surface. Core deployments
// that do not serve the discovery routes must not be auto-detected as
// discovery-capable merely because the base Admin client links this package.
type DiscoveryClient struct {
	*Client
}

// Discovery returns the optional discovery surface for this Admin connection.
func (c *Client) Discovery() *DiscoveryClient {
	return &DiscoveryClient{Client: c}
}

// ListDiscoveryBindings reads authoritative discovery partitions. poolUID and
// poolName are optional transport filters; Operator resolves neither from
// Kubernetes state inside Core.
func (c *DiscoveryClient) ListDiscoveryBindings(
	ctx context.Context,
	namespace, poolUID, poolName string,
) ([]adminv1.DiscoveryBinding, error) {
	path := resourcePath(namespace, "discovery", "bindings")
	query := url.Values{}
	if poolUID != "" {
		query.Set("poolUid", poolUID)
	}
	if poolName != "" {
		query.Set("poolName", poolName)
	}
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var response struct {
		Bindings []adminv1.DiscoveryBinding `json:"bindings"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, "", nil, &response); err != nil {
		return nil, err
	}
	return response.Bindings, nil
}

// SetDiscoveryWriter advances the trusted writer generation for one binding.
func (c *DiscoveryClient) SetDiscoveryWriter(
	ctx context.Context,
	namespace, bindingID string,
	in adminv1.SetWriterRequest,
) (adminv1.DiscoveryBinding, error) {
	var output adminv1.DiscoveryBinding
	err := c.doJSON(ctx, http.MethodPut,
		resourcePath(namespace, "discovery", "bindings", bindingID, "writer"), "", in, &output)
	return output, err
}

// ReplaceEndpoints publishes one complete authoritative endpoint inventory.
func (c *DiscoveryClient) ReplaceEndpoints(
	ctx context.Context,
	namespace, bindingID string,
	in adminv1.ReplaceEndpointsRequest,
) (adminv1.EndpointInventory, error) {
	var output adminv1.EndpointInventory
	err := c.doJSON(ctx, http.MethodPut,
		resourcePath(namespace, "discovery", "bindings", bindingID, "endpoints"), "", in, &output)
	return output, err
}

// ClaimObservation freezes pending DP refresh registrations into one round.
func (c *DiscoveryClient) ClaimObservation(
	ctx context.Context,
	namespace, bindingID string,
	in adminv1.ClaimObservationRequest,
) (adminv1.ObservationClaim, error) {
	var output adminv1.ObservationClaim
	err := c.doJSON(ctx, http.MethodPost,
		resourcePath(namespace, "discovery", "bindings", bindingID, "observations"), "", in, &output)
	return output, err
}

// ObservationResult mirrors the Admin acknowledgement DTO without importing
// control-plane internals.
type ObservationResult struct {
	RoundID          string             `json:"roundId"`
	PoolUID          string             `json:"poolUid"`
	WriterGeneration string             `json:"writerGeneration"`
	InventoryVersion string             `json:"inventoryVersion"`
	InventoryDigest  string             `json:"inventoryDigest"`
	FullInventory    bool               `json:"fullInventory,omitempty"`
	Endpoints        []adminv1.Endpoint `json:"endpoints,omitempty"`
}

// AcknowledgeObservation acknowledges an observation round and returns the
// authoritative inventory for the frozen refresh set.
func (c *DiscoveryClient) AcknowledgeObservation(
	ctx context.Context,
	namespace, bindingID string,
	in ObservationResult,
) (adminv1.EndpointInventory, error) {
	var response struct {
		Inventory adminv1.EndpointInventory `json:"inventory"`
	}
	err := c.doJSON(ctx, http.MethodPost,
		resourcePath(namespace, "discovery", "bindings", bindingID, "observations", "ack"), "", in, &response)
	return response.Inventory, err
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

type crdSourceContextKey struct{}

// CRDSource is the Kubernetes identity forwarded to Core as sync headers.
type CRDSource struct {
	ExternalID string
	Generation string
}

// WithCRDSource attaches CRD provenance to an Admin write. Empty UIDs leave the
// request as a normal Admin write.
func WithCRDSource(ctx context.Context, externalID, generation string) context.Context {
	if strings.TrimSpace(externalID) == "" {
		return ctx
	}
	return context.WithValue(ctx, crdSourceContextKey{}, CRDSource{
		ExternalID: externalID,
		Generation: generation,
	})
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
	if source, ok := ctx.Value(crdSourceContextKey{}).(CRDSource); ok && source.ExternalID != "" {
		request.Header.Set(adminv1.HeaderSourceKind, adminv1.SourceKindCRD)
		request.Header.Set(adminv1.HeaderSourceExternalID, source.ExternalID)
		if source.Generation != "" {
			request.Header.Set(adminv1.HeaderSourceGeneration, source.Generation)
		}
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
