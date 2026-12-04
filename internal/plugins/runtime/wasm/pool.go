package wasmcarrier

import (
	"context"
	"fmt"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// Pool keeps preheated guest instances for one mount. Each instance runs at
// most one call at a time. Trapped instances are removed and replaced.
type Pool struct {
	mu       sync.Mutex
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	idle     []*guestInstance
	size     int
	maxSize  int
	maxMem   uint32
	closed   bool
}

func newPool(rt wazero.Runtime, compiled wazero.CompiledModule, maxSize int, maxMem uint32) *Pool {
	if maxSize <= 0 {
		maxSize = 4
	}
	if maxMem == 0 {
		maxMem = 4 << 20
	}
	return &Pool{
		runtime:  rt,
		compiled: compiled,
		maxSize:  maxSize,
		maxMem:   maxMem,
	}
}

func bindGuest(mod api.Module, maxMem uint32) (*guestInstance, error) {
	memory := mod.ExportedMemory("memory")
	if memory == nil {
		return nil, fmt.Errorf("wasmcarrier: module missing exported memory")
	}
	alloc := mod.ExportedFunction("alloc")
	free := mod.ExportedFunction("free")
	describe := mod.ExportedFunction("describe")
	initFn := mod.ExportedFunction("init")
	invoke := mod.ExportedFunction("invoke")
	if alloc == nil || free == nil || describe == nil || initFn == nil || invoke == nil {
		return nil, fmt.Errorf("wasmcarrier: module missing required ABI exports")
	}
	return &guestInstance{
		mod:      mod,
		memory:   memory,
		alloc:    alloc,
		free:     free,
		describe: describe,
		init:     initFn,
		invoke:   invoke,
		maxMem:   maxMem,
	}, nil
}

func (p *Pool) acquire(ctx context.Context) (*guestInstance, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, fmt.Errorf("wasmcarrier: pool closed")
	}
	if len(p.idle) > 0 {
		g := p.idle[len(p.idle)-1]
		p.idle = p.idle[:len(p.idle)-1]
		return g, nil
	}
	if p.size >= p.maxSize {
		return nil, fmt.Errorf("wasmcarrier: instance pool exhausted")
	}
	mod, err := p.runtime.InstantiateModule(ctx, p.compiled, wazero.NewModuleConfig())
	if err != nil {
		return nil, err
	}
	g, err := bindGuest(mod, p.maxMem)
	if err != nil {
		_ = mod.Close(ctx)
		return nil, err
	}
	p.size++
	return g, nil
}

func (p *Pool) release(g *guestInstance, damaged bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || damaged || g == nil {
		if g != nil {
			_ = g.close(context.Background())
			if p.size > 0 {
				p.size--
			}
		}
		return
	}
	p.idle = append(p.idle, g)
}

func (p *Pool) close(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	var err error
	for _, g := range p.idle {
		if closeErr := g.close(ctx); closeErr != nil && err == nil {
			err = closeErr
		}
	}
	p.idle = nil
	p.size = 0
	return err
}
