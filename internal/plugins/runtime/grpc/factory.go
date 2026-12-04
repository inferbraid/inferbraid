package grpccarrier

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory creates external gRPC/UDS plugin instances pinned to one version.
type Factory struct {
	cfg FactoryConfig
}

// NewFactory validates carrier config and returns a registry-ready factory.
func NewFactory(cfg FactoryConfig) (*Factory, error) {
	if cfg.Manifest.Name == "" || cfg.Manifest.Version == "" {
		return nil, fmt.Errorf("grpccarrier: manifest name/version required")
	}
	if cfg.Endpoint.VersionID == "" {
		cfg.Endpoint.VersionID = cfg.Manifest.Name + "@" + cfg.Manifest.Version
	}
	if cfg.Endpoint.VersionID != cfg.Manifest.Name+"@"+cfg.Manifest.Version {
		return nil, fmt.Errorf("grpccarrier: endpoint versionId must equal manifest key")
	}
	if len(cfg.Manifest.Stages) == 0 {
		return nil, fmt.Errorf("grpccarrier: at least one stage is required")
	}
	category := plugin.Category(cfg.Manifest.Category)
	for _, stage := range cfg.Manifest.Stages {
		if !plugin.CarrierSupportsStage(plugin.RuntimeGRPC, category, stage) {
			return nil, fmt.Errorf("grpccarrier: stage %q unsupported for grpc/%s", stage, category)
		}
	}
	cfg.Limits = cfg.Limits.normalized()
	return &Factory{cfg: cfg}, nil
}

// Manifest returns the immutable PluginVersion declaration.
func (f *Factory) Manifest() plugin.Manifest {
	m := f.cfg.Manifest
	contract := m.ContractVersion
	if contract == "" {
		contract = CarrierContractVersion
	}
	carrier := m.CarrierVersion
	if carrier == "" {
		carrier = CarrierContractVersion
	}
	return plugin.Manifest{
		Name:                 m.Name,
		Version:              m.Version,
		ImplementationID:     m.ImplementationID,
		Category:             plugin.Category(m.Category),
		Runtime:              plugin.RuntimeGRPC,
		Stages:               append([]string(nil), m.Stages...),
		RequiredCapabilities: append([]string(nil), m.RequiredCapabilities...),
		OptionalCapabilities: append([]string(nil), m.OptionalCapabilities...),
		ContractVersion:      contract,
		CarrierVersion:       carrier,
		ConfigSchema:         m.ConfigSchema,
		Permissions:          append([]string(nil), m.Permissions...),
		SupportsShadow:       m.SupportsShadow,
		SupportsExplain:      m.SupportsExplain,
		Labels:               cloneStrMap(m.Labels),
	}
}

// Create dials the pinned version, runs Describe handshake, and rejects
// incompatible required capabilities before returning a warmed instance.
func (f *Factory) Create(ctx context.Context, cfg []byte) (plugin.Instance, error) {
	manifest := f.Manifest()
	if _, err := manifest.CheckCapabilities(f.cfg.HostCapabilities); err != nil {
		return nil, fmt.Errorf("grpccarrier: warmup capability check: %w", err)
	}

	conn, peer, err := dial(ctx, f.cfg.Endpoint, f.cfg.TLS, f.cfg.Limits)
	if err != nil {
		return nil, err
	}

	inst := &instance{
		manifest: manifest,
		endpoint: f.cfg.Endpoint,
		limits:   f.cfg.Limits,
		conn:     conn,
		peer:     peer,
		workers:  make(chan struct{}, f.cfg.Limits.MaxConcurrency),
	}

	var describe DescribeResponse
	if err := inst.invoke(ctx, plugin.CallContext{
		PluginVersionID:  f.cfg.Endpoint.VersionID,
		CarrierVersionID: CarrierContractVersion,
		Mode:             plugin.CallModeLive,
	}, fullMethod(ServicePluginInfo, "Describe"), "Describe", &struct{}{}, &describe); err != nil {
		_ = inst.Close(ctx)
		return nil, fmt.Errorf("grpccarrier: describe: %w", err)
	}
	if describe.ContractVersion != "" && describe.ContractVersion != CarrierContractVersion &&
		describe.ContractVersion != "inferbraid.plugin.v1" {
		_ = inst.Close(ctx)
		return nil, plugin.NewError(plugin.KindUnavailable, "sdk_incompatible",
			fmt.Sprintf("remote contract %q rejected by host %s", describe.ContractVersion, CarrierContractVersion))
	}
	if describe.Name != "" && describe.Name != manifest.Name {
		_ = inst.Close(ctx)
		return nil, plugin.NewError(plugin.KindUnavailable, "identity_mismatch", "remote plugin name does not match manifest")
	}
	if describe.Version != "" && describe.Version != manifest.Version {
		_ = inst.Close(ctx)
		return nil, plugin.NewError(plugin.KindUnavailable, "version_mismatch", "remote plugin version does not match pinned endpoint")
	}
	for _, required := range describe.RequiredCapabilities {
		if _, ok := f.cfg.HostCapabilities[required]; !ok {
			_ = inst.Close(ctx)
			return nil, &plugin.CapabilityError{Name: required, Required: true}
		}
	}

	if len(cfg) > 0 && string(cfg) != "{}" {
		var validateResp ValidateConfigResponse
		if err := inst.invoke(ctx, plugin.CallContext{
			PluginVersionID: f.cfg.Endpoint.VersionID,
			Mode:            plugin.CallModeLive,
		}, fullMethod(ServicePluginInfo, "ValidateConfig"), "ValidateConfig", &ValidateConfigRequest{Config: cfg}, &validateResp); err != nil {
			_ = inst.Close(ctx)
			return nil, fmt.Errorf("grpccarrier: validate config: %w", err)
		}
		if !validateResp.OK {
			_ = inst.Close(ctx)
			return nil, plugin.NewError(plugin.KindInvalidOutput, "invalid_config", validateResp.Reason)
		}
	}

	return wrapInstance(manifest.Category, inst), nil
}

func wrapInstance(category plugin.Category, inst *instance) plugin.Instance {
	if category == plugin.CategoryL2 {
		// L2 Filter uses a distinct method set from L1 Filter.
		return &l2Bundle{instance: inst}
	}
	return inst
}

// l2Bundle exposes L2 interfaces without colliding with L1 Filter.
type l2Bundle struct {
	*instance
}

func (b *l2Bundle) Filter(ctx context.Context, in plugin.L2DecisionInput) (plugin.FilterResult, error) {
	return (&l2FilterInstance{instance: b.instance}).Filter(ctx, in)
}

var (
	_ plugin.Factory    = (*Factory)(nil)
	_ plugin.L2Filterer = (*l2Bundle)(nil)
	_ plugin.L2Scorer   = (*l2Bundle)(nil)
)

// ParseFactoryConfig decodes carrier JSON config used by examples and tests.
func ParseFactoryConfig(raw []byte) (FactoryConfig, error) {
	var cfg FactoryConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return FactoryConfig{}, fmt.Errorf("grpccarrier: config: %w", err)
	}
	return cfg, nil
}
