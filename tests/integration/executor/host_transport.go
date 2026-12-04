package executor_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/pdexec"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// hostPDTransport is a test double for the dataplane-owned multi-step transport.
// It revalidates pool/generation, injects no caller credentials, and tracks
// reservation release order for acceptance checks.
type hostPDTransport struct {
	mu sync.Mutex

	endpoints map[string]endpointBinding // endpointID -> binding
	client    *http.Client

	reserveOrder []string
	releaseOrder []string
	stepOrder    []string

	// denyEndpoint rejects ExecuteStep for a role after reserve (partial path).
	denyEndpoint string
}

type endpointBinding struct {
	URL        string
	Generation string
	PoolID     string
	Role       string
}

func (h *hostPDTransport) Reserve(_ context.Context, plan plans.PrefillDecodeV1) ([]pdexec.Reservation, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	var out []pdexec.Reservation
	for _, role := range []plans.RoleBinding{plan.Prefill, plan.Decode} {
		binding, ok := h.endpoints[role.EndpointID]
		if !ok || binding.Generation != role.Generation || binding.PoolID != plan.PoolID {
			// Reverse-release any acquired handles before returning.
			for _, res := range slices.Backward(out) {
				h.releaseOrder = append(h.releaseOrder, res.Role)
			}
			return nil, plugin.NewError(plugin.KindBusinessReject, "target_rejected",
				fmt.Sprintf("role %s endpoint not granted", role.Role))
		}
		h.reserveOrder = append(h.reserveOrder, role.Role+":"+role.EndpointID)
		out = append(out, pdexec.Reservation{
			Role:       role.Role,
			EndpointID: role.EndpointID,
			Generation: role.Generation,
			LeaseID:    "lease-" + role.Role,
		})
	}
	return out, nil
}

func (h *hostPDTransport) ExecuteStep(ctx context.Context, step pdexec.StepRequest) (pdexec.StepResult, error) {
	h.mu.Lock()
	h.stepOrder = append(h.stepOrder, step.Role)
	binding, ok := h.endpoints[step.EndpointID]
	deny := h.denyEndpoint == step.EndpointID
	h.mu.Unlock()

	if !ok || binding.Generation != step.Generation {
		return pdexec.StepResult{
			SendEvidence: plugin.SendEvidence{State: plugin.SendStateNotSent, AllStepsNotSent: true, LastStep: step.Role},
		}, plugin.NewError(plugin.KindBusinessReject, "target_changed", "endpoint identity changed")
	}
	if deny {
		return pdexec.StepResult{
			SendEvidence: plugin.SendEvidence{State: plugin.SendStateNotSent, AllStepsNotSent: true, LastStep: step.Role},
		}, plugin.NewError(plugin.KindBusinessReject, "address_denied", "endpoint unreachable")
	}

	path := "/v1/prefill"
	if step.Role == plans.RoleDecode {
		path = "/v1/decode"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(binding.URL, "/")+path, bytes.NewReader(step.Body))
	if err != nil {
		return pdexec.StepResult{
			SendEvidence: plugin.SendEvidence{State: plugin.SendStateNotSent, AllStepsNotSent: true, LastStep: step.Role},
		}, err
	}
	for k, v := range step.Headers {
		req.Header.Set(k, v)
	}
	// Never forward a caller Authorization header.
	req.Header.Del("Authorization")
	if step.HandoffToken != "" {
		req.Header.Set("X-Mock-PD-Handoff", step.HandoffToken)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		// Request object existed; treat as unknown unless we can prove otherwise.
		state := plugin.SendStateUnknown
		if ctx.Err() != nil {
			state = plugin.SendStateUnknown
		}
		return pdexec.StepResult{
			SendEvidence: plugin.SendEvidence{State: state, AllStepsNotSent: false, LastStep: step.Role},
		}, err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	result := pdexec.StepResult{
		SendEvidence: plugin.SendEvidence{State: plugin.SendStateSent, AllStepsNotSent: false, LastStep: step.Role},
		StatusCode:   resp.StatusCode,
		Headers:      map[string]string{"Content-Type": resp.Header.Get("Content-Type")},
		Body:         body,
	}
	if step.Role == plans.RolePrefill && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var payload struct {
			HandoffToken string `json:"handoff_token"`
		}
		_ = json.Unmarshal(body, &payload)
		result.HandoffToken = payload.HandoffToken
	}
	if readErr != nil {
		result.SendEvidence.State = plugin.SendStateUnknown
		return result, readErr
	}
	return result, nil
}

func (h *hostPDTransport) Release(_ context.Context, reservations []pdexec.Reservation) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range reservations {
		h.releaseOrder = append(h.releaseOrder, r.Role)
	}
	return nil
}

func (h *hostPDTransport) snapshotOrders() (steps, releases []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.stepOrder...), append([]string(nil), h.releaseOrder...)
}
