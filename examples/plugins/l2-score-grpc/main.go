// Command l2-score-grpc serves an external InferBraid L2 scorer over a Unix socket.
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

type scorer struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL2Server
}

func (scorer) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	const contract = "inferbraid.plugin.v1"
	return &pluginv1.DescribeResponse{
		Name:             "demo-score",
		Version:          "v1",
		ImplementationId: "example/l2-score-grpc/1",
		Category:         "l2",
		Runtime:          "grpc",
		Stages:           []string{"Score"},
		ContractVersion:  contract,
		CarrierVersion:   contract,
	}, nil
}

func (scorer) ValidateConfig(_ context.Context, req *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	if _, err := preferredID(req.GetConfig()); err != nil {
		return &pluginv1.ValidateConfigResponse{Reason: err.Error()}, nil
	}
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (scorer) Score(_ context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.ScoreResponse, error) {
	// Each call carries the config for its pinned mount. ValidateConfig must
	// not mutate process state: different releases can use the same service.
	preferred, err := preferredID(req.GetConfig())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	candidates := req.GetCandidates()
	scores := make([]*pluginv1.CandidateScore, 0, len(candidates))
	for _, candidate := range candidates {
		score := &pluginv1.CandidateScore{CandidateId: candidate.GetId()}
		if candidate.GetId() == preferred {
			score.Score = 1
		}
		scores = append(scores, score)
	}
	return &pluginv1.ScoreResponse{Scores: scores}, nil
}

func preferredID(config []byte) (string, error) {
	var value struct {
		PreferredID string `json:"preferredId"`
	}
	dec := json.NewDecoder(bytes.NewReader(config))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&value); err != nil {
		return "", fmt.Errorf("decode scorer config: %w", err)
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return "", errors.New("scorer config must contain exactly one JSON object")
	}
	if strings.TrimSpace(value.PreferredID) == "" {
		return "", errors.New("scorer config requires a non-blank preferredId")
	}
	return value.PreferredID, nil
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
	impl := scorer{}
	pluginv1.RegisterPluginInfoServer(server, impl)
	pluginv1.RegisterL2Server(server, impl)
	stop := context.AfterFunc(ctx, server.Stop)
	defer stop()
	log.Printf("demo-score@v1 listening on %s", socket)
	if err := server.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("serve gRPC: %w", err)
	}
	return nil
}
