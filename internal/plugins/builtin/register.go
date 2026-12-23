// Package builtin registers official builtin plugin factories.
package builtin

import (
	"io"
	"slices"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/apikey"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/forwardauth"
	jwtauth "github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/jwt"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/cel"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/failover"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/headermatch"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/quota"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/weighted"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/engineload"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/gpuusage"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/healthy"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/leastlatency"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/leastrequest"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/pick"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/prefixcache"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/sessionsticky"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/genericprom"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/sglang"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/vllm"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/accesslog"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/httpbatch"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/logobs"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/oteltrace"
	promobs "github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/prometheus"
	telemetryobs "github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/telemetry"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/anthropicmessages"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/gemini"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/jsonpassthrough"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaichat"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaiembeddings"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaireponses"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/passthrough"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/rerank"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/transform/bodypatch"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/transform/headerinject"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/httpexec"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/pdexec"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// HostInterfaces are privileged capabilities injected by process wiring.
// Builtins never construct equivalent network or credential capabilities.
type HostInterfaces struct {
	HTTPTransport httpexec.TransportHandle
	PDTransport   pdexec.MultiStepTransport
	// PlanRegistry optionally overrides the builtin execution-plan allow-list
	// used by pdexec warmup/engine checks. Nil selects plans.DefaultRegistry.
	PlanRegistry *plans.Registry
	AuthHTTP     forwardauth.HTTPDoer
	CallerKeys   apikey.KeyStore
	SignalStore  *signals.Store
	// AccessLog is the stdout (or other) writer for access-log@builtin.
	// Nil keeps the plugin quiet unless INFERBRAID_ACCESS_LOG_STDOUT=1.
	AccessLog io.Writer
	// MetricsRegistry is the optional shared aggregate exposed by the host's
	// protected scrape endpoint. Nil lets prometheus@builtin own a registry.
	MetricsRegistry *promobs.Registry
}

// RegisterAll registers the foundation set of builtin plugins.
func RegisterAll(r *registry.Registry) error {
	return RegisterAllWithHost(r, HostInterfaces{})
}

// RegisterAllWithHost registers builtins bound to host-owned capabilities.
func RegisterAllWithHost(r *registry.Registry, host HostInterfaces) error {
	// Avoid a typed-nil interface when SignalStore is unset.
	var signalReader interface {
		Fresh(endpointID, generation, name, source string) (plugin.Signal, bool)
		View(endpointID, generation, sourceFilter string) []plugin.Signal
		LookupAnySource(endpointID, generation, name string) (plugin.Signal, bool)
	}
	if host.SignalStore != nil {
		signalReader = host.SignalStore
	}
	factories := append(coreCapabilityFactories(host.CallerKeys),
		jwtauth.Factory{},
		forwardauth.Factory{HTTP: host.AuthHTTP},
		headermatch.Factory{},
		weighted.Factory{},
		failover.Factory{},
		cel.Factory{},
		quota.Factory{},
		healthy.Factory{Signals: signalReader},
		leastrequest.Factory{Signals: signalReader},
		leastlatency.Factory{Signals: signalReader},
		prefixcache.Factory{Signals: signalReader},
		engineload.Factory{}, gpuusage.Factory{Signals: signalReader},
		sessionsticky.Factory{},
		pick.Factory{},
		headerinject.Factory{},
		bodypatch.Factory{},
		passthrough.Factory{},
		jsonpassthrough.Factory{},
		httpexec.Factory{Transport: host.HTTPTransport},
		pdexec.Factory{Transport: host.PDTransport, PlanRegistry: host.PlanRegistry},
		logobs.Factory{},
		promobs.Factory{Registry: host.MetricsRegistry},
		oteltrace.Factory{},
		accesslog.Factory{Writer: host.AccessLog},
		httpbatch.Factory{},
		telemetryobs.Factory{},
		vllm.Factory{},
		sglang.Factory{},
		genericprom.Factory{},
	)
	for _, f := range factories {
		if err := r.Register(f); err != nil {
			return err
		}
	}
	return nil
}

// coreCapabilityFactories is the intentional inventory for Core's wire-level
// protocol and primary authentication paths. Other registered factories may
// be useful to tools or tests without providing these capabilities in Core.
func coreCapabilityFactories(callerKeys apikey.KeyStore) []plugin.Factory {
	return []plugin.Factory{openaichat.Factory{}, gemini.Factory{}, rerank.Factory{}, openaireponses.Factory{}, anthropicmessages.Factory{}, openaiembeddings.Factory{}, apikey.Factory{Store: callerKeys}}
}

// CoreCapabilityManifests selects the installed manifests for the Core
// capability paths. Registration of a different plugin at the same stage
// does not make that plugin a capability provider.
func CoreCapabilityManifests(registered []plugin.Manifest) []plugin.Manifest {
	var wired []plugin.Manifest
	for _, factory := range coreCapabilityFactories(nil) {
		provider := factory.Manifest()
		index := slices.IndexFunc(registered, func(m plugin.Manifest) bool {
			return m.Name == provider.Name && m.Version == provider.Version &&
				m.Category == provider.Category && m.Runtime == provider.Runtime
		})
		if index >= 0 {
			wired = append(wired, registered[index])
		}
	}
	return wired
}

// RegisterDefaultPlanTypes installs the compile/warmup plan allow-list used by
// I-03 and the control-plane compiler. Existing plan types are left unchanged.
func RegisterDefaultPlanTypes(dst *plans.Registry) error {
	if dst == nil {
		return plugin.NewError(plugin.KindInternal, "nil_plan_registry", "plan registry is nil")
	}
	for _, reg := range []plans.Registration{
		{PlanType: plans.PlanHTTPSingleEndpointV1, ExecutorKey: "httpexec@builtin"},
		{
			PlanType:         plans.PlanPrefillDecodeV1,
			ExecutorKey:      "pdexec@builtin",
			SupportedEngines: []string{plans.EngineMockPDV1},
			ReferenceOnlyNote: "mock-pd/v1 is a reference handoff dialect for tests; " +
				"it does not certify production engine compatibility",
		},
	} {
		if _, ok := dst.Lookup(reg.PlanType); ok {
			continue
		}
		if err := dst.Register(reg); err != nil {
			return err
		}
	}
	return nil
}
