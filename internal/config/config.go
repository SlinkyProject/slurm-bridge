// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"errors"
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/SlinkyProject/slurm-bridge/internal/dra"
)

const (
	ConfigFile           = "/etc/slurm-bridge/config.yaml"
	SlurmClientTimeout   = 5 * time.Minute
	SlurmCacheSyncPeriod = 30 * time.Second
)

// DefaultClientQPS and DefaultClientBurst match kube-scheduler's own default
// client, not client-go's much lower bare defaults.
const (
	DefaultClientQPS   float32 = 50
	DefaultClientBurst int     = 100
)

type Config struct {
	SchedulerName            string                `json:"schedulerName" yaml:"schedulerName"`
	SlurmRestApi             string                `json:"slurmRestApi" yaml:"slurmRestApi"`
	ManagedNamespaces        []string              `json:"managedNamespaces" yaml:"managedNamespaces"`
	ManagedNamespaceSelector *metav1.LabelSelector `json:"managedNamespaceSelector" yaml:"managedNamespaceSelector"`
	MCSLabel                 string                `json:"mcsLabel" yaml:"mcsLabel"`
	Partition                string                `json:"partition" yaml:"partition"`
	DeviceProfiles           []DeviceProfileConfig `json:"deviceProfiles" yaml:"deviceProfiles"`
	// ClientQPS and ClientBurst configure the scheduler plugin's own
	// Kubernetes client (distinct from kube-scheduler's internal client).
	// Zero means unset and defaults to DefaultClientQPS/DefaultClientBurst.
	ClientQPS   float32 `json:"clientQPS,omitempty" yaml:"clientQPS,omitempty"`
	ClientBurst int     `json:"clientBurst,omitempty" yaml:"clientBurst,omitempty"`
}

// DeviceProfileConfig is the user-facing YAML representation of a DRA device
// profile.
type DeviceProfileConfig struct {
	Name     string                     `json:"name" yaml:"name"`
	Driver   string                     `json:"driver" yaml:"driver"`
	Selector string                     `json:"selector" yaml:"selector"`
	Backend  DeviceProfileBackendConfig `json:"backend" yaml:"backend"`
}

// DeviceProfileBackendConfig selects how Slurm represents a device profile.
type DeviceProfileBackendConfig struct {
	Type     string `json:"type" yaml:"type"`
	GRESName string `json:"gresName,omitempty" yaml:"gresName,omitempty"`
	// OrderBy names the string device attribute which orders an indexed-gres
	// profile's devices into Slurm GRES indexes.
	OrderBy string `json:"orderBy,omitempty" yaml:"orderBy,omitempty"`
}

// EffectiveClientQPSBurst returns the plugin client's configured QPS/Burst,
// falling back to DefaultClientQPS/DefaultClientBurst where unset.
func (c *Config) EffectiveClientQPSBurst() (qps float32, burst int) {
	qps, burst = c.ClientQPS, c.ClientBurst
	if qps == 0 {
		qps = DefaultClientQPS
	}
	if burst == 0 {
		burst = DefaultClientBurst
	}
	return qps, burst
}

func (c *Config) ValidateScheduler() error {
	if strings.TrimSpace(c.MCSLabel) == "" {
		return errors.New("scheduler config mcsLabel must not be empty")
	}
	return nil
}

func Unmarshal(in []byte) (*Config, error) {
	out := &Config{}
	if err := yaml.UnmarshalStrict(in, out); err != nil {
		return nil, fmt.Errorf("parse slurm-bridge config: %w", err)
	}
	return out, nil
}

// DRARegistry converts the user-facing profile configuration into the runtime
// registry shared by all slurm-bridge components.
func (c *Config) DRARegistry() (*dra.Registry, error) {
	if c.DeviceProfiles == nil {
		return dra.DefaultRegistry(), nil
	}

	profiles := make([]dra.DeviceProfile, 0, len(c.DeviceProfiles))
	for _, configured := range c.DeviceProfiles {
		backend, err := dra.NewBackend(configured.Backend.Type, configured.Backend.GRESName)
		if err != nil {
			return nil, fmt.Errorf("device profile %q has %w", configured.Name, err)
		}
		if configured.Backend.OrderBy != "" {
			indexed, ok := backend.(dra.IndexedGRESBackend)
			if !ok {
				return nil, fmt.Errorf("device profile %q sets orderBy, which only the indexed-gres backend supports", configured.Name)
			}
			indexed.OrderBy = configured.Backend.OrderBy
			backend = indexed
		}
		profiles = append(profiles, dra.DeviceProfile{
			Name:     configured.Name,
			Driver:   configured.Driver,
			Selector: configured.Selector,
			Backend:  backend,
		})
	}
	return dra.NewRegistry(profiles)
}
