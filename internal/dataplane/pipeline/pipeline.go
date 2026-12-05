// Package pipeline implements the data-plane request stage orchestrator skeleton.
package pipeline

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// EndpointResolver supplies runtime dynamic-discovery endpoints from the
// data-plane-local discovery view without accessing Kubernetes or the control Store.
type EndpointResolver interface {
	EndpointsForPool(releaseGroup string, pool planv1.BackendPool) ([]planv1.StaticEndpoint, error)
	RecheckPoolEndpoint(releaseGroup string, pool planv1.BackendPool, endpointID, generation, address string) bool
}

// StageName identifies a kernel pipeline stage.
type StageName string

const (
	StageMatchEntry     StageName = "match_entry"
	StageAuth           StageName = "auth"
	StageDecode         StageName = "decode"
	StageRouteAuthz     StageName = "route_authz"
	StageRequestAdmit   StageName = "request_admit"
	StageL1             StageName = "l1"
	StageL2             StageName = "l2"
	StageUpstreamEncode StageName = "upstream_encode"
	StageExecute        StageName = "execute"
	StageRespond        StageName = "respond"
	StageFinish         StageName = "finish"
)

// DefaultOrder is the foundation request stage order.
func DefaultOrder() []StageName {
	return []StageName{
		StageMatchEntry,
		StageAuth,
		StageDecode,
		StageRouteAuthz,
		StageRequestAdmit,
		StageL1,
		StageL2,
		StageUpstreamEncode,
		StageExecute,
		StageRespond,
		StageFinish,
	}
}

// Request is a minimal in-flight request view for the skeleton.
type Request struct {
	ID        string
	Path      string
	Method    string
	Model     string
	SubjectID string
	PoolID    string
	Endpoint  string
	Header    http.Header
	Body      []byte
}

// Result captures skeleton execution outcome.
type Result struct {
	StatusCode int
	Message    string
	Stages     []StageName
	SendState  plugin.SendState
	Body       []byte
}

// StageFunc runs a single pipeline stage.
type StageFunc func(ctx context.Context, req *Request) error

// Transport performs outbound HTTP for the execute stage.
type Transport interface {
	RoundTrip(ctx context.Context, req *http.Request) (*http.Response, plugin.SendState, error)
}

// Runner executes configured stages in order.
type Runner struct {
	Order            []StageName
	Hooks            map[StageName]StageFunc
	Transport        Transport
	Authenticators   map[string]plugin.Authenticator
	RequestAdmittors map[string]plugin.RequestAdmittor
	L1Matchers       map[string]plugin.L1Matcher
	L1Filterers      map[string]plugin.L1Filterer
	L1Selectors      map[string]plugin.L1Selector
	L1Admittors      map[string]plugin.L1Admittor
	L2Filterers      map[string]plugin.L2Filterer
	L2Scorers        map[string]plugin.L2Scorer
	L2Pickers        map[string]plugin.L2Picker
	L2PostSchedulers map[string]plugin.L2PostScheduler
	// L1Failovers proposes retry targets; the kernel owns replay authorization
	// and verifies the result against the authorized, filtered route candidates.
	L1Failovers map[string]plugin.L1FailOverer
	// Endpoints resolves dynamic-discovery pool endpoints from the local view.
	Endpoints EndpointResolver
	// Health temporarily avoids pools with repeated transport faults.
	Health *PoolHealth
}

// New returns a runner with the default stage order.
func New() *Runner {
	return &Runner{Order: DefaultOrder()}
}

// Run executes the pipeline stages in order.
func (r *Runner) Run(ctx context.Context, req *Request) (Result, error) {
	if req == nil {
		return Result{}, fmt.Errorf("pipeline: nil request")
	}
	select {
	case <-ctx.Done():
		return Result{}, ctx.Err()
	default:
	}
	if req.Path == "" {
		return Result{StatusCode: 404, Message: "entry not matched", Stages: []StageName{StageMatchEntry}}, nil
	}

	order := r.Order
	if len(order) == 0 {
		order = DefaultOrder()
	}

	var (
		ranStages  []StageName
		executed   bool
		sendState  plugin.SendState
		statusCode int
		body       []byte
	)

	for _, stage := range order {
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		default:
		}
		ranStages = append(ranStages, stage)

		if hook := r.Hooks[stage]; hook != nil {
			if err := hook(ctx, req); err != nil {
				return Result{StatusCode: 500, Message: err.Error(), Stages: ranStages}, err
			}
			continue
		}

		if stage == StageExecute {
			code, respBody, state, ok, err := r.runExecute(ctx, req)
			if err != nil {
				return Result{StatusCode: 500, Message: err.Error(), Stages: ranStages, SendState: state}, err
			}
			if ok {
				executed = true
				sendState = state
				statusCode = code
				body = respBody
			}
		}
	}

	if executed {
		msg := "upstream executed"
		if len(body) > 0 {
			msg = string(body)
		}
		return Result{
			StatusCode: statusCode,
			Message:    msg,
			Stages:     ranStages,
			SendState:  sendState,
			Body:       body,
		}, nil
	}

	return Result{
		StatusCode: 501,
		Message:    "dataplane foundation: proxy not yet enabled",
		Stages:     ranStages,
	}, nil
}

func (r *Runner) runExecute(ctx context.Context, req *Request) (statusCode int, body []byte, state plugin.SendState, ran bool, err error) {
	if req.Endpoint == "" || r.Transport == nil {
		return 0, nil, "", false, nil
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	var bodyReader io.Reader
	if len(req.Body) > 0 {
		bodyReader = bytes.NewReader(req.Body)
	}
	outReq, err := http.NewRequestWithContext(ctx, method, req.Endpoint, bodyReader)
	if err != nil {
		return 0, nil, plugin.SendStateNotSent, true, err
	}
	if req.Header != nil {
		outReq.Header = req.Header.Clone()
	}

	resp, state, err := r.Transport.RoundTrip(ctx, outReq)
	if resp != nil {
		defer func() { _ = transport.DrainAndClose(resp) }()
	}
	if err != nil {
		if resp != nil {
			return resp.StatusCode, nil, state, true, err
		}
		return 0, nil, state, true, err
	}
	if resp == nil {
		return 0, nil, state, true, fmt.Errorf("pipeline: nil upstream response")
	}
	payload, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return resp.StatusCode, nil, state, true, readErr
	}
	return resp.StatusCode, payload, state, true, nil
}
