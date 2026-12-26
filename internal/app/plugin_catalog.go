package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"

	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	grpccarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type externalPluginConfig struct {
	Name             string                `json:"name"`
	Version          string                `json:"version"`
	ImplementationID string                `json:"implementationId"`
	Category         plugin.Category       `json:"category"`
	Stages           []string              `json:"stages"`
	SensitivePolicy  string                `json:"sensitivePolicy,omitempty"`
	ConfigScopes     []registry.MountScope `json:"configScopes,omitempty"`
	ConfigSchema     json.RawMessage       `json:"configSchema,omitempty"`
	Socket           string                `json:"socket"`
	PeerUID          uint32                `json:"peerUid"`
}

var pluginNamePart = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

func registerExternalPlugins(reg *registry.Registry, opt ServeOptions) error {
	path := opt.PluginCatalogFile
	if path == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open plugin catalog: %w", err)
	}
	defer file.Close()

	const maxCatalogBytes = 1 << 20
	limited := &io.LimitedReader{R: file, N: maxCatalogBytes + 1}
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	var configs []externalPluginConfig
	if err := dec.Decode(&configs); err != nil {
		return fmt.Errorf("decode plugin catalog: %w", err)
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) || limited.N == 0 {
		return fmt.Errorf("plugin catalog must contain exactly one JSON array of at most %d bytes", maxCatalogBytes)
	}
	if opt.DevelopmentPlugins == (opt.PluginTrustFile != "") {
		return fmt.Errorf("plugin catalog requires exactly one of --plugin-trust-file or --development-plugins")
	}
	var approvals map[string]grpccarrier.Installation
	if !opt.DevelopmentPlugins {
		var err error
		approvals, err = grpccarrier.ReadInstallations(opt.PluginTrustFile)
		if err != nil {
			return err
		}
	}
	used := map[uint32]bool{}
	reserved := map[string]bool{}
	for _, manifest := range reg.List() {
		reserved[manifest.Name] = true
	}
	for _, cfg := range configs {
		if !pluginNamePart.MatchString(cfg.Name) || !pluginNamePart.MatchString(cfg.Version) ||
			cfg.Version == "builtin" || cfg.Version == "builtin-v1" || reserved[cfg.Name] {
			return fmt.Errorf("invalid or reserved external plugin key %q", cfg.Name+"@"+cfg.Version)
		}
		manifest := plugin.Manifest{
			Name: cfg.Name, Version: cfg.Version, ImplementationID: cfg.ImplementationID,
			Category: cfg.Category, Stages: cfg.Stages, ConfigSchema: string(cfg.ConfigSchema),
		}
		factory, err := grpccarrier.NewProtobufFactory(manifest, cfg.Socket, cfg.PeerUID)
		if err != nil {
			return err
		}
		if !opt.DevelopmentPlugins {
			if used[cfg.PeerUID] {
				return fmt.Errorf("external versions require dedicated peer UIDs")
			}
			used[cfg.PeerUID] = true
			if err := factory.BindInstallation(approvals[manifest.Key()]); err != nil {
				return fmt.Errorf("approve %s: %w", manifest.Key(), err)
			}
		}
		if len(cfg.ConfigScopes) > 0 || cfg.SensitivePolicy != "" {
			if !opt.DevelopmentPlugins || cfg.SensitivePolicy != "deny" || len(cfg.ConfigScopes) == 0 || len(cfg.ConfigSchema) == 0 {
				return fmt.Errorf("invalid development configuration approval")
			}
			if err := factory.BindDevelopmentScopes(cfg.ConfigScopes); err != nil {
				return err
			}
		}
		if err := reg.Register(factory); err != nil {
			return fmt.Errorf("register external plugin: %w", err)
		}
	}
	return nil
}
