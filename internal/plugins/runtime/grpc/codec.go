package grpccarrier

import (
	"fmt"

	"google.golang.org/grpc/encoding"
)

const jsonCodecName = "json"

func init() {
	encoding.RegisterCodec(jsonCodec{})
}

// jsonCodec frames plugin stage messages until api/plugin/v1 codegen is enabled.
type jsonCodec struct{}

func (jsonCodec) Name() string { return jsonCodecName }

func (jsonCodec) Marshal(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	if raw, ok := v.([]byte); ok {
		return raw, nil
	}
	return marshalJSON(v)
}

func (jsonCodec) Unmarshal(data []byte, v any) error {
	if v == nil {
		return fmt.Errorf("grpccarrier: nil unmarshal target")
	}
	if raw, ok := v.(*[]byte); ok {
		*raw = append((*raw)[:0], data...)
		return nil
	}
	return unmarshalJSON(data, v)
}
