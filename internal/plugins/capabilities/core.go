package capabilities

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const (
	Gemini           = "gemini.v1"
	Rerank           = "rerank.v1"
	Responses        = "responses.stateless.v1"
	Messages         = "anthropic.messages.v1"
	Embeddings       = "embeddings.v1"
	Chat             = "chat.v1"
	PluginAuth       = "plugin.auth"
	StaticEndpoints  = "static-endpoints"
	DynamicDiscovery = "dynamic-discovery"
	PlanVersion1     = "1"
)

// Core is the wire capability inventory of one live Core configuration.
// Registering a factory or a declaration alone does not make its capabilities
// executable. Only the manifests of wired builtins are used here.
type Core struct {
	plan map[string]string
}

func NewCore(wiredBuiltins []plugin.Manifest, dynamicDiscovery bool) Core {
	// Static endpoint resolution is intrinsic to the Core request pipeline.
	plan := map[string]string{StaticEndpoints: PlanVersion1}
	if dynamicDiscovery {
		plan[DynamicDiscovery] = PlanVersion1
	}
	for _, m := range wiredBuiltins {
		if m.Runtime != plugin.RuntimeBuiltin || m.Version != "builtin" {
			continue
		}
		switch {
		case m.Category == plugin.CategoryProtocol && m.Name == "openai-responses" && slices.Contains(m.Capabilities, Responses) && slices.Contains(m.Stages, plugin.StageDecode) && slices.Contains(m.Stages, plugin.StageEncodeUpstream):
			plan[Responses] = PlanVersion1
		case m.Category == plugin.CategoryProtocol && m.Name == "rerank" && slices.Contains(m.Capabilities, Rerank) && slices.Contains(m.Stages, plugin.StageDecode) && slices.Contains(m.Stages, plugin.StageEncodeUpstream):
			plan[Rerank] = PlanVersion1
		case m.Category == plugin.CategoryProtocol && m.Name == "gemini" && slices.Contains(m.Capabilities, Gemini) && slices.Contains(m.Stages, plugin.StageDecode) && slices.Contains(m.Stages, plugin.StageEncodeUpstream):
			plan[Gemini] = PlanVersion1
		case m.Category == plugin.CategoryProtocol && m.Name == "anthropic-messages" && slices.Contains(m.Capabilities, Messages) && slices.Contains(m.Stages, plugin.StageDecode) && slices.Contains(m.Stages, plugin.StageEncodeUpstream):
			plan[Messages] = PlanVersion1
		case m.Category == plugin.CategoryProtocol && m.Name == "openai-embeddings" && slices.Contains(m.Capabilities, Embeddings) && slices.Contains(m.Stages, plugin.StageDecode) && slices.Contains(m.Stages, plugin.StageEncodeUpstream):
			plan[Embeddings] = PlanVersion1
		case m.Category == plugin.CategoryProtocol &&
			slices.Contains(m.Capabilities, Chat) && slices.Contains(m.Stages, plugin.StageDecode) &&
			slices.Contains(m.Stages, plugin.StageEncodeUpstream):
			plan[Chat] = PlanVersion1
		case m.Category == plugin.CategoryAuth &&
			slices.Contains(m.Stages, plugin.StageAuthenticate):
			plan[PluginAuth] = PlanVersion1
		}
	}
	return Core{plan: plan}
}

func (c Core) Plan() map[string]string { return maps.Clone(c.plan) }

func (c Core) Hello() []string {
	tokens := make([]string, 0, len(c.plan))
	for _, name := range slices.Sorted(maps.Keys(c.plan)) {
		tokens = append(tokens, name+"@"+c.plan[name])
	}
	return tokens
}

func (c Core) CheckPlan(requirements []planv1.CapabilityRequirement) error {
	for _, r := range requirements {
		if _, ok := Resolve(c.plan, r.Name, r.Version); !ok {
			return fmt.Errorf("unavailable required plan capability %q (version %q)", r.Name, r.Version)
		}
	}
	return nil
}

// BuiltinHost exposes Core facts to builtins only. Capability metadata is
// separate from privileges carried on an installed manifest or host handle.
func (c Core) BuiltinHost() plugin.CapabilitySet {
	host := make(plugin.CapabilitySet, len(c.plan)*2)
	for name, version := range c.plan {
		host[name] = version
		host[name+"@"+version] = version
	}
	return host
}

// Resolve finds the installed version satisfying an optional version pin.
func Resolve(available map[string]string, name, version string) (string, bool) {
	got, ok := available[name]
	return got, ok && name != "" && (version == "" || got == version)
}

// NormalizeHello returns the sorted, distinct capability tokens advertised by
// one session. An omitted or empty list asserts no capabilities.
func NormalizeHello(advertised []string) []string {
	var tokens []string
	for _, token := range advertised {
		if _, _, valid := splitToken(token); valid {
			tokens = append(tokens, token)
		}
	}
	slices.Sort(tokens)
	return slices.Compact(tokens)
}

// MatchToken matches a wire requirement against a Hello capability.
// A legacy bare name can satisfy only a requirement without a version pin.
func MatchToken(token string, requirement planv1.CapabilityRequirement) bool {
	name, version, valid := splitToken(token)
	return valid && name == requirement.Name &&
		(requirement.Version == "" || version == requirement.Version)
}

func splitToken(token string) (name, version string, valid bool) {
	name, version, versioned := strings.Cut(token, "@")
	if name == "" || (versioned && (version == "" || strings.Contains(version, "@"))) ||
		strings.ContainsAny(token, "*?[]") ||
		strings.ContainsFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", "", false
	}
	return name, version, true
}
