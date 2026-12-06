package plugin

import (
	"context"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

// Identifier recognizes an inbound operation from method/path (and optional peek).
type Identifier interface {
	Instance
	Identify(ctx context.Context, method, path string) (operationID string, err error)
}

// Decoder projects vendor bodies into RequestMeta without retaining full payloads.
type Decoder interface {
	Instance
	Decode(ctx context.Context, body []byte) (meta.RequestMeta, error)
}

// Encoder renders a host response view into vendor bytes.
type Encoder interface {
	Instance
	Encode(ctx context.Context, status int, body []byte) ([]byte, error)
}

// UpstreamEncoder builds upstream request bytes from a verified plan.
type UpstreamEncoder interface {
	Instance
	EncodeUpstream(ctx context.Context, in ExecuteInput) ([]byte, map[string]string, error)
}

// UpstreamDecoder projects upstream response bytes for host policy.
type UpstreamDecoder interface {
	Instance
	DecodeUpstream(ctx context.Context, status int, headers map[string]string, body []byte) (meta.RequestMeta, error)
}
