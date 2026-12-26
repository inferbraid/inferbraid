// Package cli implements InferBraid Admin client flows for declaration write,
// preview, publish, status, and Explain stubs.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/cli/adminclient"
)

// Config configures the high-level CLI Admin flows.
type Config struct {
	Endpoint    string
	BearerToken string
	HTTPClient  *http.Client
}

// Client exposes runnable Admin flows over a single Admin HTTP lineage.
type Client struct {
	admin *adminclient.Client
}

// New builds a CLI client.
func New(config Config) (*Client, error) {
	admin, err := adminclient.New(adminclient.Config{
		Endpoint:    config.Endpoint,
		BearerToken: config.BearerToken,
		HTTPClient:  config.HTTPClient,
	})
	if err != nil {
		return nil, err
	}
	return &Client{admin: admin}, nil
}

// ApplyEntry writes an Entry with an explicit namespace and optional If-Match.
// Version conflicts are returned as OutcomeConflict and never retried without the token.
func (c *Client) ApplyEntry(
	ctx context.Context,
	namespace, name, ifMatch string,
	spec adminv1.EntrySpec,
) Result {
	namespace = requireNamespace(namespace)
	entry, err := c.admin.PutEntry(ctx, namespace, name, ifMatch, spec)
	if err != nil {
		return applyError(namespace, err)
	}
	return Result{
		Outcome:   OutcomeApplied,
		Namespace: namespace,
		Revision:  entry.Meta.Revision,
		Message:   "entry applied",
		Detail:    mustJSON(entry),
	}
}

// ApplyRoute writes a ModelRoute under an Entry.
func (c *Client) ApplyRoute(
	ctx context.Context,
	namespace, entryID, routeKey, ifMatch string,
	spec adminv1.ModelRouteSpec,
) Result {
	namespace = requireNamespace(namespace)
	route, err := c.admin.PutRoute(ctx, namespace, entryID, routeKey, ifMatch, spec)
	if err != nil {
		return applyError(namespace, err)
	}
	return Result{
		Outcome:   OutcomeApplied,
		Namespace: namespace,
		Revision:  route.Meta.Revision,
		Message:   "route applied",
		Detail:    mustJSON(route),
	}
}

// ApplyPool writes a BackendPool declaration.
func (c *Client) ApplyPool(
	ctx context.Context,
	namespace, name, ifMatch string,
	spec adminv1.BackendPoolSpec,
) Result {
	namespace = requireNamespace(namespace)
	pool, err := c.admin.PutPool(ctx, namespace, name, ifMatch, spec)
	if err != nil {
		return applyError(namespace, err)
	}
	return Result{
		Outcome:   OutcomeApplied,
		Namespace: namespace,
		Revision:  pool.Meta.Revision,
		Message:   "pool applied",
		Detail:    mustJSON(pool),
	}
}

// ApplyCredential writes credential material and returns only redacted metadata.
func (c *Client) ApplyCredential(
	ctx context.Context,
	namespace, name, ifMatch string,
	input adminv1.CredentialWrite,
) Result {
	namespace = requireNamespace(namespace)
	// Never retain caller material in the result envelope.
	credential, err := c.admin.PutCredential(ctx, namespace, name, ifMatch, input)
	if err != nil {
		return applyError(namespace, err)
	}
	return Result{
		Outcome:   OutcomeApplied,
		Namespace: namespace,
		Revision:  credential.Meta.Revision,
		Message:   "credential applied",
		Detail:    mustJSON(redactCredential(credential)),
	}
}

// PreviewOptions configures a side-effect-free release preview.
type PreviewOptions struct {
	ReleaseGroup string
	BaseRevision string
	Selections   []adminv1.ResourceSelection
}

// Preview compiles selections without publishing.
func (c *Client) Preview(ctx context.Context, opts PreviewOptions) Result {
	releaseGroup := requireReleaseGroup(opts.ReleaseGroup)
	response, err := c.admin.PreviewRelease(ctx, adminv1.PreviewRequest{
		ReleaseGroup: releaseGroup,
		BaseRevision: opts.BaseRevision,
		Selections:   opts.Selections,
	})
	if err != nil {
		return apiErrorResult("", releaseGroup, opts.BaseRevision, "", err)
	}
	return Result{
		Outcome:      OutcomePreviewOK,
		ReleaseGroup: releaseGroup,
		BaseRevision: opts.BaseRevision,
		Revision:     response.Plan.Revision,
		Message:      "preview compiled without publishing",
		Issues:       response.Issues,
		Detail:       mustJSON(redactPreview(response)),
	}
}

// PublishOptions configures an idempotent release submit.
type PublishOptions struct {
	ReleaseID    string
	ReleaseGroup string
	BaseRevision string
	Selections   []adminv1.ResourceSelection
	WaitTimeout  time.Duration
	PollInterval time.Duration
}

// Publish previews once and submits the frozen input. ReleaseID is the legacy
// CLI spelling for the request key. Only Admin supplies the release ID.
func (c *Client) Publish(ctx context.Context, opts PublishOptions) Result {
	releaseID := strings.TrimSpace(opts.ReleaseID)
	releaseGroup := requireReleaseGroup(opts.ReleaseGroup)
	if releaseID == "" {
		return Result{
			Outcome:      OutcomeError,
			ReleaseGroup: releaseGroup,
			BaseRevision: opts.BaseRevision,
			Message:      "releaseId is required",
			Code:         adminv1.ErrorInvalidArgument,
		}
	}
	request := adminv1.ReleaseRequest{
		RequestID:    releaseID,
		ReleaseGroup: releaseGroup,
		BaseRevision: opts.BaseRevision,
		Selections:   opts.Selections,
	}
	preview, err := c.admin.PreviewRelease(ctx, adminv1.PreviewRequest{RequestID: releaseID, ReleaseGroup: releaseGroup, BaseRevision: opts.BaseRevision, Selections: opts.Selections})
	if err != nil {
		if api, ok := errors.AsType[*adminv1.APIError](err); ok && api.Code == adminv1.ErrorConflict {
			if original, matched := c.admin.MatchRelease(ctx, request); matched {
				if opts.WaitTimeout > 0 {
					return c.waitForRelease(ctx, original.ID, releaseGroup, opts.BaseRevision, opts.WaitTimeout, opts.PollInterval)
				}
				return ClassifyRelease(original)
			}
		}
		return apiErrorResult("", releaseGroup, opts.BaseRevision, releaseID, err)
	}
	if preview.PreviewRef == "" {
		return Result{Outcome: OutcomeError, Code: adminv1.ErrorUnavailable, Message: "Admin did not issue a release preview reference"}
	}
	request.PreviewRef = preview.PreviewRef
	release, err := c.admin.CreateRelease(ctx, request)
	if err != nil && !isTransportUncertainty(err) {
		return apiErrorResult("", releaseGroup, opts.BaseRevision, "", err)
	}
	if err != nil || release.ID == "" || release.RequestID != releaseID || release.ReleaseGroup != releaseGroup {
		original, lookupErr := c.admin.LookupRelease(ctx, releaseGroup, releaseID)
		if lookupErr != nil || original.ID == "" || original.RequestID != releaseID || original.ReleaseGroup != releaseGroup || original.BaseRevision != opts.BaseRevision || original.PlanDigest != preview.Plan.Digest {
			return Result{Outcome: OutcomeTimedOut, ReleaseGroup: releaseGroup, Message: "publish outcome unknown for requestId " + releaseID}
		}
		return c.Status(ctx, StatusOptions{ReleaseID: original.ID, ReleaseGroup: releaseGroup, BaseRevision: opts.BaseRevision})
	}
	if opts.WaitTimeout <= 0 {
		result := ClassifyRelease(release)
		if result.Outcome == OutcomeNotConverged || result.Outcome == OutcomeCommitted {
			result.Outcome = OutcomePublished
			result.Message = "release accepted"
		}
		return result
	}
	return c.waitForRelease(ctx, release.ID, releaseGroup, opts.BaseRevision, opts.WaitTimeout, opts.PollInterval)
}

// StatusOptions identifies a release to query.
type StatusOptions struct {
	ReleaseID    string
	ReleaseGroup string
	BaseRevision string
}

// Status reads a release by its original ID and classifies the outcome.
func (c *Client) Status(ctx context.Context, opts StatusOptions) Result {
	releaseID := strings.TrimSpace(opts.ReleaseID)
	if releaseID == "" {
		return Result{
			Outcome: OutcomeQueryFailed,
			Message: "releaseId is required",
			Code:    adminv1.ErrorInvalidArgument,
		}
	}
	release, err := c.admin.GetRelease(ctx, releaseID)
	if err != nil {
		result := apiErrorResult("", opts.ReleaseGroup, opts.BaseRevision, releaseID, err)
		if result.Outcome == OutcomeError {
			result.Outcome = OutcomeQueryFailed
		}
		return result
	}
	classified := ClassifyRelease(release)
	if opts.ReleaseGroup != "" {
		classified.ReleaseGroup = opts.ReleaseGroup
	}
	if opts.BaseRevision != "" && classified.BaseRevision == "" {
		classified.BaseRevision = opts.BaseRevision
	}
	return classified
}

// ExplainOptions configures a diagnostic Explain stub call.
type ExplainOptions struct {
	Namespace string
	EntryID   string
	Path      string
	Model     string
}

// Explain calls Admin diagnostics. When the server has not implemented Explain
// yet, the CLI returns OutcomeExplainStub so I-03 can complete the full path.
func (c *Client) Explain(ctx context.Context, opts ExplainOptions) Result {
	namespace := requireNamespace(opts.Namespace)
	response, err := c.admin.Explain(ctx, adminv1.ExplainRequest{
		Namespace: namespace,
		EntryID:   opts.EntryID,
		Path:      opts.Path,
		Model:     opts.Model,
	})
	if err != nil {
		if isExplainUnavailable(err) {
			return Result{
				Outcome:   OutcomeExplainStub,
				Namespace: namespace,
				Message:   "explain endpoint is not fully implemented; residual work tracked for I-03",
				Code:      adminv1.ErrorUnavailable,
				Detail: mustJSON(map[string]string{
					"entryId": opts.EntryID,
					"path":    opts.Path,
					"model":   opts.Model,
					"gap":     "side-effect-free explain with redacted candidate/score traces",
				}),
			}
		}
		return apiErrorResult(namespace, "", "", "", err)
	}
	return Result{
		Outcome:   OutcomePreviewOK,
		Namespace: namespace,
		Revision:  response.Revision,
		Message:   "explain completed",
		Detail:    mustJSON(redactExplain(response)),
	}
}

func (c *Client) waitForRelease(
	ctx context.Context,
	releaseID, releaseGroup, baseRevision string,
	timeout, pollInterval time.Duration,
) Result {
	if pollInterval <= 0 {
		pollInterval = 200 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	var last Result
	for {
		last = c.Status(ctx, StatusOptions{
			ReleaseID:    releaseID,
			ReleaseGroup: releaseGroup,
			BaseRevision: baseRevision,
		})
		switch last.Outcome {
		case OutcomeConverged, OutcomeFailed, OutcomeQueryFailed:
			return last
		}
		if time.Now().After(deadline) {
			last.Outcome = OutcomeTimedOut
			last.ReleaseID = releaseID
			last.ReleaseGroup = releaseGroup
			last.BaseRevision = baseRevision
			last.Message = "publish wait timed out; continue status lookup with the original release ID"
			return last
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Result{
				Outcome:      OutcomeTimedOut,
				ReleaseID:    releaseID,
				ReleaseGroup: releaseGroup,
				BaseRevision: baseRevision,
				Message:      "publish wait canceled; continue status lookup with the original release ID",
				Code:         adminv1.ErrorUnavailable,
			}
		case <-timer.C:
		}
	}
}

func applyError(namespace string, err error) Result {
	result := apiErrorResult(namespace, "", "", "", err)
	if adminv1.IsCode(err, adminv1.ErrorPreconditionMismatch) ||
		adminv1.IsCode(err, adminv1.ErrorConflict) {
		result.Outcome = OutcomeConflict
		result.Message = "version conflict; existing declaration was not overwritten"
	}
	return result
}

func apiErrorResult(namespace, releaseGroup, baseRevision, releaseID string, err error) Result {
	result := Result{
		Outcome:      OutcomeError,
		Namespace:    namespace,
		ReleaseGroup: releaseGroup,
		BaseRevision: baseRevision,
		ReleaseID:    releaseID,
		Message:      err.Error(),
	}
	if apiErr, ok := errors.AsType[*adminv1.APIError](err); ok {
		result.Code = apiErr.Code
		result.Message = apiErr.Message
		result.Issues = apiErr.Issues
		switch apiErr.Code {
		case adminv1.ErrorPreconditionMismatch, adminv1.ErrorConflict:
			result.Outcome = OutcomeConflict
		case adminv1.ErrorNotFound, adminv1.ErrorUnavailable:
			if releaseID != "" {
				result.Outcome = OutcomeQueryFailed
			}
		}
	}
	return result
}

func requireNamespace(namespace string) string {
	if strings.TrimSpace(namespace) == "" {
		return adminv1.DefaultNamespace
	}
	return namespace
}

func requireReleaseGroup(group string) string {
	if strings.TrimSpace(group) == "" {
		return adminv1.DefaultReleaseGroup
	}
	return group
}

func isTransportUncertainty(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := errors.AsType[*adminv1.APIError](err); ok {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "call Admin API:") || strings.Contains(msg, "decode Admin response:") ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

func isExplainUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if adminv1.IsCode(err, adminv1.ErrorUnavailable) ||
		adminv1.IsCode(err, adminv1.ErrorNotFound) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "404") ||
		strings.Contains(msg, "501") ||
		strings.Contains(msg, "not found") ||
		strings.Contains(msg, "returned 404") ||
		strings.Contains(msg, "returned 501") ||
		strings.Contains(msg, "returned 503")
}

func mustJSON(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`{"error":"encode_failed"}`)
	}
	return data
}

func redactCredential(credential adminv1.Credential) map[string]any {
	versions := make([]map[string]any, 0, len(credential.Versions))
	for _, version := range credential.Versions {
		versions = append(versions, map[string]any{
			"version":         version.Version,
			"status":          version.Status,
			"maskedMetadata":  version.Masked,
			"materialPresent": false,
		})
	}
	return map[string]any{
		"meta":     credential.Meta,
		"versions": versions,
	}
}

func redactPreview(response adminv1.PreviewResponse) map[string]any {
	return map[string]any{
		"planRevision": response.Plan.Revision,
		"planDigest":   response.Plan.Digest,
		"issues":       response.Issues,
	}
}

func redactExplain(response adminv1.ExplainResponse) map[string]any {
	return map[string]any{
		"revision": response.Revision,
		"trace":    response.Trace,
	}
}

// Admin returns the underlying Admin HTTP client for advanced callers/tests.
func (c *Client) Admin() *adminclient.Client {
	return c.admin
}
