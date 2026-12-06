package plugin_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type stubProtocol struct{}

func (stubProtocol) Close(context.Context) error { return nil }

func (stubProtocol) Identify(_ context.Context, method, path string) (string, error) {
	return method + " " + path, nil
}

func (stubProtocol) Decode(_ context.Context, body []byte) (meta.RequestMeta, error) {
	return meta.RequestMeta{OperationID: "stub", RouteKey: string(body)}, nil
}

func (stubProtocol) Encode(_ context.Context, status int, body []byte) ([]byte, error) {
	_ = status
	return body, nil
}

func TestProtocolInterfacesCompile(t *testing.T) {
	t.Parallel()
	var (
		_ plugin.Identifier = stubProtocol{}
		_ plugin.Decoder    = stubProtocol{}
		_ plugin.Encoder    = stubProtocol{}
	)
}
