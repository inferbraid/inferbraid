// Command l1-admit-grpc is a third-party L1 Admit plugin process.
//
// It speaks inferbraid.plugin.v1 over UDS and can be registered with the
// gRPC carrier without modifying Core source (I-03 will wire it end-to-end).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	grpccarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func main() {
	sock := flag.String("socket", "/tmp/inferbraid-l1-admit.sock", "UDS listen path")
	version := flag.String("version", "context-quota@v1", "immutable plugin version id")
	flag.Parse()

	_ = os.Remove(*sock)
	srv := &grpccarrier.Server{
		VersionID: *version,
		Handlers: grpccarrier.TestHandlers{
			Describe: func(context.Context) (grpccarrier.DescribeResponse, error) {
				return grpccarrier.DescribeResponse{
					Name:            "context-quota",
					Version:         "v1",
					Category:        string(plugin.CategoryL1),
					Runtime:         string(plugin.RuntimeGRPC),
					Stages:          []string{plugin.StageAdmit, plugin.StageRenewLease, plugin.StageReleaseLease, plugin.StageOnFinish},
					ContractVersion: grpccarrier.CarrierContractVersion,
					CarrierVersion:  grpccarrier.CarrierContractVersion,
				}, nil
			},
			Admit: func(_ context.Context, in grpccarrier.AdmitRequest) (grpccarrier.AdmitResponse, error) {
				if in.IdempotencyKey == "" {
					return grpccarrier.AdmitResponse{Rejected: true, RejectCode: "missing_idempotency_key"}, nil
				}
				lease := grpccarrier.LeaseWire{
					ID:             "quota-" + in.IdempotencyKey,
					Scope:          string(plugin.LeaseScopePool),
					ResourceID:     in.PoolID,
					ExpiresUnixMs:  time.Now().Add(30 * time.Second).UnixMilli(),
					IdempotencyKey: in.IdempotencyKey,
				}
				return grpccarrier.AdmitResponse{Lease: &lease}, nil
			},
		},
	}
	ln, err := srv.ListenAndServe("unix", *sock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("l1-admit-grpc listening on unix://%s version=%s\n", *sock, *version)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	srv.Stop()
	_ = ln.Close()
	_ = os.Remove(*sock)
}
