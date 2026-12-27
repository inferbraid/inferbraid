package httpserver

import (
	"context"
	"encoding/json"
	"fmt"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaichat"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type inlineProtocolBinding struct {
	namespace, scope, mountID, stage string
}

func entryProtocolBinding(entry planv1.EntryMatch) inlineProtocolBinding {
	return protocolBinding(entry.Namespace, "entry/"+entry.EntryID, entry.ProtocolMountID, plugin.StageDecode)
}

func poolProtocolBinding(pool planv1.BackendPool) inlineProtocolBinding {
	return protocolBinding(pool.PoolNamespace(), "pool/"+pool.ID, pool.ProtocolMountID, plugin.StageEncodeUpstream)
}

func protocolBinding(namespace, scope, mountID, stage string) inlineProtocolBinding {
	if namespace == "" {
		namespace = "default"
	}
	if namespace != "default" {
		scope = namespace + "/" + scope
	}
	return inlineProtocolBinding{namespace: namespace, scope: scope, mountID: mountID, stage: stage}
}

// PrepareProtocolBindings validates and indexes the inline protocol checkers
// before publishing the runtime. Each check still runs against live revocations.
func (r *Runtime) PrepareProtocolBindings(p planv1.Plan) error {
	stages := indexProtocolStages(p.Stages)
	checkers := make(map[inlineProtocolBinding]func(context.Context) error, len(p.EntryMatches)+len(p.Pools))
	add := func(binding inlineProtocolBinding) error {
		check, err := r.protocolChecker(stages, binding)
		if err == nil {
			checkers[binding] = check
		}
		return err
	}
	for _, entry := range p.EntryMatches {
		if err := add(entryProtocolBinding(entry)); err != nil {
			return err
		}
	}
	chatOptions := make(map[string]openaichat.RequestOptions)
	for _, pool := range p.Pools {
		if err := add(poolProtocolBinding(pool)); err != nil {
			return err
		}
		if pool.ProtocolMountID != "" {
			opts, err := chatRequestOptions(stages.mounts[pool.ProtocolMountID])
			if err != nil {
				return err
			}
			chatOptions[pool.ProtocolMountID] = opts
		}
	}
	r.chatOptions = chatOptions
	r.protocolBindings = checkers
	return nil
}

func (r *Runtime) checkProtocolUse(ctx context.Context, stages []planv1.Stage, binding inlineProtocolBinding) error {
	var check func(context.Context) error
	if r.protocolBindings != nil {
		var ok bool
		check, ok = r.protocolBindings[binding]
		if !ok {
			return fmt.Errorf("inline protocol binding for %q was not prepared", binding.scope)
		}
	} else {
		// Direct HTTP server callers can supply a plan without process warmup.
		var err error
		check, err = r.protocolChecker(indexProtocolStages(stages), binding)
		if err != nil {
			return err
		}
	}
	if check != nil {
		return check(ctx)
	}
	return nil
}

type inlineProtocolStages struct {
	mounts map[string]planv1.Stage
	dupes  map[string]struct{}
	scopes map[[2]string]struct{}
}

func indexProtocolStages(stages []planv1.Stage) inlineProtocolStages {
	index := inlineProtocolStages{
		mounts: make(map[string]planv1.Stage, len(stages)),
		dupes:  make(map[string]struct{}),
		scopes: make(map[[2]string]struct{}),
	}
	for _, stage := range stages {
		if _, exists := index.mounts[stage.MountID]; exists {
			index.dupes[stage.MountID] = struct{}{}
		}
		index.mounts[stage.MountID] = stage
		if stage.Category == string(plugin.CategoryProtocol) {
			index.scopes[[2]string{stage.StageNamespace(), stage.Scope}] = struct{}{}
		}
	}
	return index
}

func (r *Runtime) protocolChecker(stages inlineProtocolStages, binding inlineProtocolBinding) (func(context.Context) error, error) {
	if binding.mountID == "" {
		if _, exists := stages.scopes[[2]string{binding.namespace, binding.scope}]; exists {
			return nil, fmt.Errorf("inline protocol for %q has no bound mount", binding.scope)
		}
		// Unconfigured plans (including legacy hand-written fixtures) have
		// neither a mount reference nor a protocol stage for this resource.
		return nil, nil
	}
	stage, found := stages.mounts[binding.mountID]
	check := r.ProtocolUses[binding.mountID]
	if !found || check == nil {
		return nil, fmt.Errorf("inline protocol mount %q for %q is unavailable", binding.mountID, binding.scope)
	}
	if _, duplicate := stages.dupes[binding.mountID]; duplicate ||
		stage.StageNamespace() != binding.namespace || stage.Scope != binding.scope ||
		stage.Category != string(plugin.CategoryProtocol) || stage.Stage != binding.stage ||
		stage.Carrier != string(plugin.RuntimeBuiltin) || stage.PluginName == "" || stage.PluginVersion == "" {
		return nil, fmt.Errorf("invalid inline protocol mount %q for %q", binding.mountID, binding.scope)
	}
	return check, nil
}

// Inline codecs check a pinned use grant. This is not an SPI invocation.
func (r *Runtime) trackProtocolUse(ctx context.Context, stages []planv1.Stage, binding inlineProtocolBinding, trace *attribution.Trace, attempt int) error {
	if trace == nil || binding.mountID == "" {
		return r.checkProtocolUse(ctx, stages, binding)
	}
	for _, s := range stages {
		if s.MountID == binding.mountID && s.StageNamespace() == binding.namespace && s.Scope == binding.scope && s.Stage == binding.stage {
			trace.Stage(s, attempt, "selected", "")
			err := r.checkProtocolUse(ctx, stages, binding)
			trace.Stage(s, attempt, "inline_use_check", attribution.Outcome(err))
			return err
		}
	}
	return r.checkProtocolUse(ctx, stages, binding)
}

func chatRequestOptions(stage planv1.Stage) (openaichat.RequestOptions, error) {
	var opts openaichat.RequestOptions
	if stage.PluginName == "openai-chat" && len(stage.Config) > 0 {
		if err := json.Unmarshal(stage.Config, &opts); err != nil {
			return opts, fmt.Errorf("invalid Chat options on %q: %w", stage.MountID, err)
		}
	}
	return opts, nil
}

// The caller has already checked the exact pool binding and live use grant.
func (r *Runtime) poolChatOptions(stages []planv1.Stage, id string) (openaichat.RequestOptions, error) {
	if id == "" || r.protocolBindings != nil {
		return r.chatOptions[id], nil
	}
	return chatRequestOptions(indexProtocolStages(stages).mounts[id])
}
