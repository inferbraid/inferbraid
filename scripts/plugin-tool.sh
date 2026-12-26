#!/usr/bin/env bash
# Developer helper for third-party InferBraid plugins. It operates on
# independent Go modules that depend only on the public API module.
# Proposed commands from the iteration plan; scripts first, CLI later.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/plugin-tool.sh <command> [args]

Commands:
  init <name> [dir]   scaffold a minimal gRPC plugin module (stages: Score)
  validate [dir]      build + go vet + contract shape check (non-zero on failure)
  test [dir]          run the module's contract tests (non-zero on failure)
  inspect [dir]       show module, pinned public API and declared stages
  list                list bundled example plugins

The script never modifies the Core module. Plugins use their own go.mod with
a replace directive to the public API at the repository root.
EOF
}

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CMD="${1:-}"
shift || true

case "${CMD}" in
  init)
    NAME="${1:-}"
    DIR="${2:-./${NAME}}"
    if [[ -z "${NAME}" || ! "${NAME}" =~ ^[a-z0-9][a-z0-9-]*$ ]]; then
      echo "init: name must be lowercase kebab-case" >&2; exit 2
    fi
    if [[ -e "${DIR}" ]]; then
      echo "init: ${DIR} already exists" >&2; exit 2
    fi
    mkdir -p "${DIR}"
    cat >"${DIR}/go.mod" <<EOF
module github.com/inferbraid/inferbraid-examples/${NAME}

go 1.26.12

require (
\tgithub.com/inferbraid/inferbraid v0.0.0
\tgoogle.golang.org/grpc v1.76.0
\tgoogle.golang.org/protobuf v1.36.10
)

replace github.com/inferbraid/inferbraid => ${ROOT}
EOF
    cat >"${DIR}/main.go" <<'EOF'
// Minimal third-party InferBraid gRPC plugin.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

const contract = "inferbraid.plugin.v1"

type plugin struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL2Server
}

func (plugin) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{
		Name: "NAMEHERE", Version: "v1", ImplementationId: "example/NAMEHERE/1",
		Category: "l2", Runtime: "grpc", Stages: []string{"Score"},
		ContractVersion: contract, CarrierVersion: contract,
	}, nil
}

func (plugin) ValidateConfig(_ context.Context, req *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	if len(req.GetConfig()) == 0 {
		return &pluginv1.ValidateConfigResponse{Reason: "config required"}, nil
	}
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (plugin) Score(_ context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.ScoreResponse, error) {
	if len(req.GetCandidates()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "no candidates")
	}
	return &pluginv1.ScoreResponse{Scores: []*pluginv1.CandidateScore{
		{CandidateId: req.GetCandidates()[0].GetId(), Score: 1},
	}}, nil
}

func main() {
	sock := flag.String("socket", "/tmp/inferbraid-plugin.sock", "UDS listen path")
	flag.Parse()
	_ = os.Remove(*sock)
	srv := grpc.NewServer()
	pluginv1.RegisterPluginInfoServer(srv, plugin{})
	pluginv1.RegisterL2Server(srv, plugin{})
	ln, err := net.Listen("unix", *sock)
	if err != nil {
		fmt.Fprintln(os.Stderr, err); os.Exit(1)
	}
	go func() { _ = srv.Serve(ln) }()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	srv.GracefulStop()
	_ = errors.New
}
EOF
    sed -i.bak "s/NAMEHERE/${NAME}/g" "${DIR}/main.go" && rm -f "${DIR}/main.go.bak"
    cat >"${DIR}/contract_test.go" <<'EOF'
package main

import (
	"context"
	"testing"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

func TestDescribeAndScore(t *testing.T) {
	d, err := (plugin{}).Describe(context.Background(), &pluginv1.DescribeRequest{})
	if err != nil || d.GetContractVersion() != "inferbraid.plugin.v1" || len(d.GetStages()) != 1 {
		t.Fatalf("describe = %v, %v", d, err)
	}
	out, err := (plugin{}).Score(context.Background(), &pluginv1.L2DecisionRequest{
		Candidates: []*pluginv1.Candidate{{Id: "ep-1"}},
	})
	if err != nil || len(out.GetScores()) != 1 || out.GetScores()[0].GetCandidateId() != "ep-1" {
		t.Fatalf("score = %v, %v", out, err)
	}
}
EOF
    cp "${ROOT}/go.sum" "${DIR}/go.sum"
    echo "scaffolded ${DIR} (run: scripts/plugin-tool.sh test ${DIR})"
    ;;
  validate|test)
    DIR="${1:-.}"
    if [[ ! -f "${DIR}/go.mod" ]]; then
      echo "${CMD}: ${DIR} is not a Go module (missing go.mod)" >&2; exit 2
    fi
    (
      cd "${DIR}"
      echo "== build =="
      go build -mod=mod ./...
      echo "== vet =="
      go vet ./...
      if [[ "${CMD}" == "test" ]]; then
        echo "== test =="
        go test -count=1 ./...
      fi
    )
    ;;
  inspect)
    DIR="${1:-.}"
    if [[ ! -f "${DIR}/go.mod" ]]; then
      echo "inspect: ${DIR} is not a Go module" >&2; exit 2
    fi
    echo "module: $(grep '^module ' "${DIR}/go.mod" | awk '{print $2}')"
    echo "public API pin: $(grep 'github.com/inferbraid/inferbraid v' "${DIR}/go.mod" | awk '{print $2}')"
    echo "declared stages:"
    grep -rhoE '"(RequestAdmit|Match|Filter|Select|Score|Pick|ConsumeEvents)"' "${DIR}" --include='*.go' | sort -u || true
    echo "installed: check Admin API GET /admin/v1/plugins for declared versions"
    echo "mounted: check the applied plan stages for mountId/stage"
    echo "effective: check Admin API GET /admin/v1/status for committedRevision/admitted"
    ;;
  list)
    echo "bundled example plugins:"
    find "${ROOT}/examples/plugins" -mindepth 1 -maxdepth 1 -type d | sort | while read -r d; do
      printf '  %-24s %s\n' "$(basename "$d")" "$(test -f "${d}/go.mod" && echo 'independent module' || echo 'in-repo example')"
    done
    ;;
  help|"")
    usage
    ;;
  *)
    echo "unknown command: ${CMD}" >&2; usage; exit 2
    ;;
esac
