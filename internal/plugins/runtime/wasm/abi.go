//nolint:gosec // WASM ABI uses bounded i32/u32 pointer math.
package wasmcarrier

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"

	"github.com/tetratelabs/wazero/api"
)

const (
	abiVersion = "inferbraid.wasm.v1"

	statusOK            int32 = 0
	statusError         int32 = 1
	statusInvalidBuffer int32 = 2
	statusTrap          int32 = 3
)

// Stage IDs are fixed by the versioned ABI registry.
const (
	StageIDDescribe = 0
	StageIDMatch    = 1
	StageIDFilter   = 2
	StageIDSelect   = 3
	StageIDFailover = 4
	StageIDScore    = 5
	StageIDPick     = 6
	StageIDPreRoute = 7
	StageIDUpstream = 8
	StageIDResponse = 9
)

type guestInstance struct {
	mod      api.Module
	memory   api.Memory
	alloc    api.Function
	free     api.Function
	describe api.Function
	init     api.Function
	invoke   api.Function
	maxMem   uint32
}

func (g *guestInstance) close(ctx context.Context) error {
	if g.mod != nil {
		return g.mod.Close(ctx)
	}
	return nil
}

func (g *guestInstance) callDescribe(ctx context.Context) ([]byte, error) {
	return g.callBufferOut(ctx, func(outPtr, outLen uint32) (uint64, error) {
		results, err := g.describe.Call(ctx, uint64(outPtr), uint64(outLen))
		if err != nil {
			return 0, err
		}
		return results[0], nil
	})
}

func (g *guestInstance) callInit(ctx context.Context, cfg []byte) ([]byte, error) {
	inPtr, err := g.writeGuest(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer g.freeGuest(ctx, inPtr, uint32(len(cfg)))
	return g.callBufferOut(ctx, func(outPtr, outLen uint32) (uint64, error) {
		results, err := g.init.Call(ctx, uint64(inPtr), uint64(len(cfg)), uint64(outPtr), uint64(outLen))
		if err != nil {
			return 0, err
		}
		return results[0], nil
	})
}

func (g *guestInstance) callInvoke(ctx context.Context, stage uint32, in []byte) ([]byte, error) {
	inPtr, err := g.writeGuest(ctx, in)
	if err != nil {
		return nil, err
	}
	defer g.freeGuest(ctx, inPtr, uint32(len(in)))
	return g.callBufferOut(ctx, func(outPtr, outLen uint32) (uint64, error) {
		results, err := g.invoke.Call(ctx, uint64(stage), uint64(inPtr), uint64(len(in)), uint64(outPtr), uint64(outLen))
		if err != nil {
			return 0, err
		}
		return results[0], nil
	})
}

func (g *guestInstance) callBufferOut(ctx context.Context, fn func(outPtr, outLen uint32) (uint64, error)) ([]byte, error) {
	// Host provides two i32 slots for (ptr, len) written by the guest.
	slots := make([]byte, 8)
	slotPtr, err := g.writeGuest(ctx, slots)
	if err != nil {
		return nil, err
	}
	defer g.freeGuest(ctx, slotPtr, 8)

	status, err := fn(slotPtr, slotPtr+4)
	if err != nil {
		return nil, fmt.Errorf("wasmcarrier: guest trap: %w", err)
	}
	st := int32(status)
	if st != statusOK {
		return nil, fmt.Errorf("wasmcarrier: guest status %d", st)
	}
	raw, ok := g.memory.Read(slotPtr, 8)
	if !ok {
		return nil, fmt.Errorf("wasmcarrier: invalid out slot read")
	}
	outPtr := binary.LittleEndian.Uint32(raw[0:4])
	outLen := binary.LittleEndian.Uint32(raw[4:8])
	if outLen > g.maxMem || outPtr+outLen > g.memory.Size() {
		return nil, fmt.Errorf("wasmcarrier: invalid output buffer")
	}
	data, ok := g.memory.Read(outPtr, outLen)
	if !ok {
		return nil, fmt.Errorf("wasmcarrier: output buffer read failed")
	}
	copied := append([]byte(nil), data...)
	g.freeGuest(ctx, outPtr, outLen)
	return copied, nil
}

func (g *guestInstance) writeGuest(ctx context.Context, data []byte) (uint32, error) {
	if uint32(len(data)) > g.maxMem {
		return 0, fmt.Errorf("wasmcarrier: input exceeds memory budget")
	}
	results, err := g.alloc.Call(ctx, uint64(len(data)))
	if err != nil {
		return 0, fmt.Errorf("wasmcarrier: alloc trap: %w", err)
	}
	ptr := uint32(results[0])
	if ptr == 0 && len(data) > 0 {
		return 0, fmt.Errorf("wasmcarrier: alloc returned null")
	}
	if len(data) > 0 && !g.memory.Write(ptr, data) {
		g.freeGuest(ctx, ptr, uint32(len(data)))
		return 0, fmt.Errorf("wasmcarrier: write input failed")
	}
	return ptr, nil
}

func (g *guestInstance) freeGuest(ctx context.Context, ptr, length uint32) {
	if ptr == 0 || length == 0 || g.free == nil {
		return
	}
	_, _ = g.free.Call(ctx, uint64(ptr), uint64(length))
}

// encodeStage uses length-prefixed JSON payloads as the interim protobuf stand-in
// until api/plugin/v1 codegen is enabled. Layout: magic "IBPB" + u32 len + json.
func encodeStage(v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 8+len(body))
	copy(out[0:4], "IBPB")
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(body)))
	copy(out[8:], body)
	return out, nil
}

func decodeStage(data []byte, v any) error {
	if len(data) < 8 || string(data[0:4]) != "IBPB" {
		return fmt.Errorf("wasmcarrier: invalid stage payload framing")
	}
	n := binary.LittleEndian.Uint32(data[4:8])
	if int(n) != len(data)-8 {
		return fmt.Errorf("wasmcarrier: stage payload length mismatch")
	}
	return json.Unmarshal(data[8:], v)
}
