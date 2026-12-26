// Command l2-pick-grpc serves an external InferBraid L2 picker over a Unix socket.
//
// By default ("mode": "single") it selects the highest-scoring candidate from
// the host's aggregated_scores (falling back to an optional fallbackId or the
// first candidate). When configured with "mode": "prefill-decode", it selects
// distinct prefill and decode candidates from the same pool and returns a
// versioned prefill-decode/v1 execution plan for a host PlanExecutor.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

const (
	pluginName         = "demo-pick"
	pluginVersion      = "v1"
	implementationID   = "example/l2-pick-grpc/1"
	contractVersion    = "inferbraid.plugin.v1"
	modeSingle         = "single"
	modePrefillDecode  = "prefill-decode"
	planPrefillDecode1 = "prefill-decode/v1"
	defaultRoleAttr    = "pd_role"
	defaultPrefillRole = "prefill"
	defaultDecodeRole  = "decode"
)

type mountConfig struct {
	Mode           string `json:"mode,omitempty"`
	FallbackID     string `json:"fallbackId,omitempty"`
	EngineProtocol string `json:"engineProtocol,omitempty"`
	RoleAttr       string `json:"roleAttr,omitempty"`
	PrefillRole    string `json:"prefillRole,omitempty"`
	DecodeRole     string `json:"decodeRole,omitempty"`
	PrefillID      string `json:"prefillId,omitempty"`
	DecodeID       string `json:"decodeId,omitempty"`
}

type roleBinding struct {
	Role       string `json:"role"`
	EndpointID string `json:"endpointId"`
	Generation string `json:"generation"`
}

type handoffSpec struct {
	EngineProtocol string            `json:"engineProtocol"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

type prefillDecodePlan struct {
	SchemaVersion string      `json:"schemaVersion"`
	PoolID        string      `json:"poolId"`
	Prefill       roleBinding `json:"prefill"`
	Decode        roleBinding `json:"decode"`
	Handoff       handoffSpec `json:"handoff"`
}

type picker struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL2Server
}

func (picker) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{
		Name:             pluginName,
		Version:          pluginVersion,
		ImplementationId: implementationID,
		Category:         "l2",
		Runtime:          "grpc",
		Stages:           []string{"Pick"},
		ContractVersion:  contractVersion,
		CarrierVersion:   contractVersion,
	}, nil
}

func (picker) ValidateConfig(_ context.Context, req *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	if _, err := parseConfig(req.GetConfig()); err != nil {
		return &pluginv1.ValidateConfigResponse{Reason: err.Error()}, nil
	}
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (picker) Pick(_ context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error) {
	// Each call carries the config for its pinned mount. Do not store mount
	// state globally because different releases can share one plugin process.
	cfg, err := parseConfig(req.GetConfig())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	candidates := req.GetCandidates()
	if len(candidates) == 0 {
		return nil, status.Error(codes.FailedPrecondition, "no candidates available for pick")
	}

	scores := indexScores(req.GetAggregatedScores())
	if cfg.Mode == modePrefillDecode {
		return pickPrefillDecode(req.GetPoolId(), candidates, scores, cfg)
	}
	chosen := pickBestCandidate(candidates, scores, cfg.FallbackID, "")
	return &pluginv1.PickResponse{CandidateId: chosen.GetId()}, nil
}

func pickPrefillDecode(
	poolID string,
	candidates []*pluginv1.Candidate,
	scores map[string]float64,
	cfg mountConfig,
) (*pluginv1.PickResponse, error) {
	if strings.TrimSpace(poolID) == "" {
		return nil, status.Error(codes.InvalidArgument, "pool_id is required for prefill-decode plans")
	}
	prefill := pickRoleCandidate(candidates, scores, cfg.PrefillID, cfg.RoleAttr, cfg.PrefillRole, "")
	if prefill == nil {
		return nil, status.Error(codes.FailedPrecondition, "no eligible prefill candidate in pool")
	}
	decode := pickRoleCandidate(candidates, scores, cfg.DecodeID, cfg.RoleAttr, cfg.DecodeRole, prefill.GetId())
	if decode == nil {
		return nil, status.Error(codes.FailedPrecondition, "no eligible decode candidate distinct from prefill in pool")
	}

	rawPlan, err := json.Marshal(prefillDecodePlan{
		SchemaVersion: planPrefillDecode1,
		PoolID:        poolID,
		Prefill: roleBinding{
			Role:       defaultPrefillRole,
			EndpointID: prefill.GetId(),
			Generation: prefill.GetGeneration(),
		},
		Decode: roleBinding{
			Role:       defaultDecodeRole,
			EndpointID: decode.GetId(),
			Generation: decode.GetGeneration(),
		},
		Handoff: handoffSpec{
			EngineProtocol: cfg.EngineProtocol,
		},
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "marshal execution plan: %v", err)
	}
	return &pluginv1.PickResponse{
		CandidateId:   decode.GetId(),
		PlanType:      planPrefillDecode1,
		PlanVersion:   planPrefillDecode1,
		ExecutionPlan: rawPlan,
	}, nil
}

func pickRoleCandidate(
	candidates []*pluginv1.Candidate,
	scores map[string]float64,
	explicitID, roleAttr, roleValue, excludeID string,
) *pluginv1.Candidate {
	if explicitID != "" {
		if explicitID == excludeID {
			return nil
		}
		for _, candidate := range candidates {
			if candidate.GetId() == explicitID {
				return candidate
			}
		}
		return nil
	}
	var matching []*pluginv1.Candidate
	for _, candidate := range candidates {
		if candidate.GetId() == excludeID {
			continue
		}
		if candidate.GetAttrs()[roleAttr] == roleValue {
			matching = append(matching, candidate)
		}
	}
	if len(matching) == 0 {
		return nil
	}
	return pickBestCandidate(matching, scores, "", excludeID)
}

func pickBestCandidate(
	candidates []*pluginv1.Candidate,
	scores map[string]float64,
	fallbackID, excludeID string,
) *pluginv1.Candidate {
	var best *pluginv1.Candidate
	bestScore := 0.0
	hasScored := false

	for _, candidate := range candidates {
		if candidate.GetId() == excludeID {
			continue
		}
		score, ok := scores[candidate.GetId()]
		if !ok {
			continue
		}
		if !hasScored || score > bestScore {
			best = candidate
			bestScore = score
			hasScored = true
		}
	}
	if best != nil {
		return best
	}
	if fallbackID != "" && fallbackID != excludeID {
		for _, candidate := range candidates {
			if candidate.GetId() == fallbackID {
				return candidate
			}
		}
	}
	for _, candidate := range candidates {
		if candidate.GetId() != excludeID {
			return candidate
		}
	}
	return nil
}

func indexScores(items []*pluginv1.CandidateScore) map[string]float64 {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]float64, len(items))
	for _, item := range items {
		if item.GetCandidateId() == "" {
			continue
		}
		out[item.GetCandidateId()] = item.GetScore()
	}
	return out
}

func parseConfig(raw []byte) (mountConfig, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return mountConfig{Mode: modeSingle}, nil
	}
	var cfg mountConfig
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return mountConfig{}, fmt.Errorf("decode picker config: %w", err)
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return mountConfig{}, errors.New("picker config must contain exactly one JSON object")
	}

	cfg.Mode = strings.TrimSpace(cfg.Mode)
	if cfg.Mode == "" {
		cfg.Mode = modeSingle
	}
	cfg.FallbackID = strings.TrimSpace(cfg.FallbackID)
	cfg.EngineProtocol = strings.TrimSpace(cfg.EngineProtocol)
	cfg.RoleAttr = strings.TrimSpace(cfg.RoleAttr)
	cfg.PrefillRole = strings.TrimSpace(cfg.PrefillRole)
	cfg.DecodeRole = strings.TrimSpace(cfg.DecodeRole)
	cfg.PrefillID = strings.TrimSpace(cfg.PrefillID)
	cfg.DecodeID = strings.TrimSpace(cfg.DecodeID)

	switch cfg.Mode {
	case modeSingle:
		if cfg.EngineProtocol != "" || cfg.PrefillID != "" || cfg.DecodeID != "" {
			return mountConfig{}, errors.New("prefill-decode fields are only valid when mode is \"prefill-decode\"")
		}
	case modePrefillDecode:
		if cfg.EngineProtocol == "" {
			return mountConfig{}, errors.New("prefill-decode mode requires a non-blank engineProtocol")
		}
		if cfg.PrefillID != "" && cfg.PrefillID == cfg.DecodeID {
			return mountConfig{}, errors.New("prefillId and decodeId must be distinct")
		}
		if cfg.RoleAttr == "" {
			cfg.RoleAttr = defaultRoleAttr
		}
		if cfg.PrefillRole == "" {
			cfg.PrefillRole = defaultPrefillRole
		}
		if cfg.DecodeRole == "" {
			cfg.DecodeRole = defaultDecodeRole
		}
		if (cfg.PrefillID == "" || cfg.DecodeID == "") && cfg.RoleAttr != defaultRoleAttr ||
			cfg.PrefillID == "" && cfg.PrefillRole != defaultPrefillRole || cfg.DecodeID == "" && cfg.DecodeRole != defaultDecodeRole {
			return mountConfig{}, errors.New("role selection requires pd_role with prefill/decode values or explicit endpoint IDs")
		}
	default:
		return mountConfig{}, fmt.Errorf("unsupported picker mode %q (want %q or %q)", cfg.Mode, modeSingle, modePrefillDecode)
	}
	return cfg, nil
}

func main() {
	socket := flag.String("socket", "", "absolute Unix socket path in a trusted directory")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := serve(ctx, *socket)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}

func serve(ctx context.Context, socket string) error {
	if !filepath.IsAbs(socket) {
		return errors.New("-socket must be an absolute path")
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("listen on Unix socket: %w", err)
	}
	defer listener.Close()

	server := grpc.NewServer()
	impl := picker{}
	pluginv1.RegisterPluginInfoServer(server, impl)
	pluginv1.RegisterL2Server(server, impl)
	stop := context.AfterFunc(ctx, server.Stop)
	defer stop()
	log.Printf("%s@%s listening on %s", pluginName, pluginVersion, socket)
	if err := server.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("serve gRPC: %w", err)
	}
	return nil
}
