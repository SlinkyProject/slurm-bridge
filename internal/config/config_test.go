// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"reflect"
	"strings"
	"testing"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/SlinkyProject/slurm-bridge/internal/dra"
)

func TestUnmarshal(t *testing.T) {
	type args struct {
		in []byte
	}
	tests := []struct {
		name    string
		args    args
		want    *Config
		wantErr bool
	}{
		{
			name: "Empty",
			args: args{
				in: []byte{},
			},
			want: &Config{},
		},
		{
			name: "Test schedulerName",
			args: args{
				in: []byte(`schedulerName: slurm-bridge-scheduler`),
			},
			want: &Config{
				SchedulerName: "slurm-bridge-scheduler",
			},
			wantErr: false,
		},
		{
			name: "Test slurmRestApi",
			args: args{
				in: []byte(`slurmRestApi: test1`),
			},
			want: &Config{
				SlurmRestApi: "test1",
			},
			wantErr: false,
		},
		{
			name: "Test managedNamespaces",
			args: args{
				in: []byte(`managedNamespaces:
- Item1
- Item2
`),
			},
			want: &Config{
				ManagedNamespaces: []string{"Item1", "Item2"},
			},
			wantErr: false,
		},
		{
			name: "Test MCSLabel",
			args: args{
				in: []byte(`mcsLabel: kubernetes`),
			},
			want: &Config{
				MCSLabel: "kubernetes",
			},
			wantErr: false,
		},
		{
			name: "Test partition",
			args: args{
				in: []byte(`partition: slurm-bridge`),
			},
			want: &Config{
				Partition: "slurm-bridge",
			},
			wantErr: false,
		},
		{
			name: "Test clientQPS and clientBurst",
			args: args{
				in: []byte(`clientQPS: 75
clientBurst: 150
`),
			},
			want: &Config{
				ClientQPS:   75,
				ClientBurst: 150,
			},
			wantErr: false,
		},
		{
			name: "Test managedNamespaceSelector",
			args: args{
				in: []byte(`
managedNamespaceSelector:
  matchLabels:
    slurm-bridge: managed
`),
			},
			want: &Config{
				ManagedNamespaceSelector: &metav1.LabelSelector{
					MatchLabels: map[string]string{"slurm-bridge": "managed"},
				},
			},
			wantErr: false,
		},
		{
			name: "Test deviceProfiles",
			args: args{in: []byte(`
deviceProfiles:
  - name: custom-accelerator
    driver: accelerator.example.com
    selector: device.driver == 'accelerator.example.com'
    backend:
      type: indexed-gres
      gresName: accelerator
`)},
			want: &Config{DeviceProfiles: []DeviceProfileConfig{{
				Name:     "custom-accelerator",
				Driver:   "accelerator.example.com",
				Selector: `device.driver == 'accelerator.example.com'`,
				Backend: DeviceProfileBackendConfig{
					Type:     "indexed-gres",
					GRESName: "accelerator",
				},
			}}},
			wantErr: false,
		},
		{
			name: "Reject unknown field",
			args: args{in: []byte(`
deviceProfiles:
  - name: custom-accelerator
    driver: accelerator.example.com
    selector: device.driver == 'accelerator.example.com'
    backend:
      type: indexed-gres
      gresNam: accelerator
`)},
			wantErr: true,
		},
		{
			name: "Reject duplicate field",
			args: args{in: []byte(`
schedulerName: first
schedulerName: second
`)},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Unmarshal(tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("Unmarshal() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr && !strings.HasPrefix(err.Error(), "parse slurm-bridge config: ") {
				t.Errorf("Unmarshal() error = %q, want contextual parse error", err)
			}
			if !apiequality.Semantic.DeepEqual(got, tt.want) {
				t.Errorf("Unmarshal() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfigDRARegistry(t *testing.T) {
	cfg := &Config{DeviceProfiles: []DeviceProfileConfig{{
		Name:     "custom-accelerator",
		Driver:   "accelerator.example.com",
		Selector: `device.driver == 'accelerator.example.com'`,
		Backend: DeviceProfileBackendConfig{
			Type:     "indexed-gres",
			GRESName: "accelerator",
		},
	}}}

	registry, err := cfg.DRARegistry()
	if err != nil {
		t.Fatalf("Config.DRARegistry() error = %v", err)
	}
	profile, ok := registry.LookupByName("custom-accelerator")
	if !ok {
		t.Fatal("Config.DRARegistry() omitted configured profile")
	}
	gres, err := profile.GRES()
	if err != nil {
		t.Fatalf("DeviceProfile.GRES() error = %v", err)
	}
	if gres.Name != "accelerator" || gres.Type != "custom-accelerator" {
		t.Fatalf("DeviceProfile.GRES() = %#v", gres)
	}
}

func TestConfigDRARegistryUsesDefaultsWhenProfilesAreNil(t *testing.T) {
	for _, input := range []string{"", "deviceProfiles: null\n"} {
		cfg, err := Unmarshal([]byte(input))
		if err != nil {
			t.Fatalf("Unmarshal(%q) error = %v", input, err)
		}
		if cfg.DeviceProfiles != nil {
			t.Fatalf("Unmarshal(%q) DeviceProfiles = %#v, want nil", input, cfg.DeviceProfiles)
		}
		registry, err := cfg.DRARegistry()
		if err != nil {
			t.Fatalf("Config.DRARegistry() error = %v", err)
		}
		for _, profileName := range []string{"cpu", "gpu.nvidia.com", "dranet-rdma"} {
			if _, ok := registry.LookupByName(profileName); !ok {
				t.Errorf("Config.DRARegistry() omitted default profile %q for input %q", profileName, input)
			}
		}
		if registry.SupportsDriver("gpu.example.com") {
			t.Errorf("Config.DRARegistry() enabled the example GPU driver for input %q", input)
		}
	}
}

func TestConfigDRARegistryE2EProfiles(t *testing.T) {
	data, err := os.ReadFile("../../hack/e2e-device-profiles.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		SharedConfig Config `json:"sharedConfig"`
	}
	if err := yaml.UnmarshalStrict(data, &values); err != nil {
		t.Fatal(err)
	}
	registry, err := values.SharedConfig.DRARegistry()
	if err != nil {
		t.Fatal(err)
	}
	defaults := dra.DefaultRegistry()
	for _, name := range []string{"cpu", "gpu.nvidia.com", "dranet-rdma"} {
		want, _ := defaults.LookupByName(name)
		if got, ok := registry.LookupByName(name); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("e2e profile %q = (%#v, %t), want built-in profile %#v", name, got, ok, want)
		}
	}
	want := dra.DeviceProfile{
		Name:     "gpu.example.com",
		Driver:   "gpu.example.com",
		Selector: `device.driver == 'gpu.example.com'`,
		Backend:  dra.IndexedGRESBackend{GRESName: "gpu"},
	}
	if got, ok := registry.LookupBySelector(want.Selector); !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("e2e example GPU profile = (%#v, %t), want %#v", got, ok, want)
	}
	if _, ok := registry.LookupByName("dranet0"); !ok {
		t.Error("e2e configuration omitted the dummy network interface profile")
	}
}

func TestConfigDRARegistryHonoursExplicitEmptyProfiles(t *testing.T) {
	cfg, err := Unmarshal([]byte("deviceProfiles: []\n"))
	if err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if cfg.DeviceProfiles == nil {
		t.Fatal("Unmarshal() DeviceProfiles = nil, want explicit empty slice")
	}

	registry, err := cfg.DRARegistry()
	if err != nil {
		t.Fatalf("Config.DRARegistry() error = %v", err)
	}
	for _, profileName := range []string{"cpu", "gpu.example.com", "gpu.nvidia.com", "dranet-rdma"} {
		if _, ok := registry.LookupByName(profileName); ok {
			t.Errorf("Config.DRARegistry() unexpectedly included profile %q", profileName)
		}
	}
}

func TestConfigDRARegistrySupportsCoreBitmapBackend(t *testing.T) {
	cfg := &Config{DeviceProfiles: []DeviceProfileConfig{{
		Name:     "custom-cpu",
		Driver:   "cpu.example.com",
		Selector: `device.driver == 'cpu.example.com'`,
		Backend:  DeviceProfileBackendConfig{Type: "core-bitmap"},
	}}}

	registry, err := cfg.DRARegistry()
	if err != nil {
		t.Fatalf("Config.DRARegistry() error = %v", err)
	}
	profile, ok := registry.LookupByName("custom-cpu")
	if !ok {
		t.Fatal("Config.DRARegistry() omitted configured core-bitmap profile")
	}
	if !profile.UsesCoreBitmap() {
		t.Fatalf("Config.DRARegistry() backend = %T, want core-bitmap", profile.Backend)
	}
}

func TestConfigDRARegistryRejectsInvalidBackend(t *testing.T) {
	cfg := &Config{DeviceProfiles: []DeviceProfileConfig{{
		Name:    "broken",
		Backend: DeviceProfileBackendConfig{Type: "unknown"},
	}}}
	if _, err := cfg.DRARegistry(); err == nil {
		t.Fatal("Config.DRARegistry() error = nil, want unsupported backend error")
	}
}

func TestConfig_ValidateScheduler(t *testing.T) {
	tests := []struct {
		name    string
		config  Config
		wantErr bool
	}{
		{
			name:   "valid MCS label",
			config: Config{MCSLabel: "kubernetes"},
		},
		{
			name:    "empty MCS label",
			config:  Config{},
			wantErr: true,
		},
		{
			name:    "whitespace MCS label",
			config:  Config{MCSLabel: "  "},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.config.ValidateScheduler(); (err != nil) != tt.wantErr {
				t.Errorf("Config.ValidateScheduler() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestConfig_EffectiveClientQPSBurst(t *testing.T) {
	tests := []struct {
		name      string
		config    Config
		wantQPS   float32
		wantBurst int
	}{
		{
			name:      "unset falls back to defaults",
			config:    Config{},
			wantQPS:   DefaultClientQPS,
			wantBurst: DefaultClientBurst,
		},
		{
			name:      "configured values are used as-is",
			config:    Config{ClientQPS: 75, ClientBurst: 150},
			wantQPS:   75,
			wantBurst: 150,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			qps, burst := tt.config.EffectiveClientQPSBurst()
			if qps != tt.wantQPS || burst != tt.wantBurst {
				t.Errorf("EffectiveClientQPSBurst() = (%v, %v), want (%v, %v)", qps, burst, tt.wantQPS, tt.wantBurst)
			}
		})
	}
}

func TestConfigDRARegistryOrderBy(t *testing.T) {
	cfg, err := Unmarshal([]byte(`
deviceProfiles:
  - name: gpu.example.com
    driver: gpu.example.com
    selector: device.driver == 'gpu.example.com'
    backend:
      type: indexed-gres
      gresName: gpu
      orderBy: resource.kubernetes.io/pciBusID
`))
	if err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	registry, err := cfg.DRARegistry()
	if err != nil {
		t.Fatalf("Config.DRARegistry() error = %v", err)
	}
	profile, ok := registry.LookupByName("gpu.example.com")
	if !ok {
		t.Fatal("Config.DRARegistry() omitted the configured profile")
	}
	want := dra.IndexedGRESBackend{GRESName: "gpu", OrderBy: "resource.kubernetes.io/pciBusID"}
	if profile.Backend != want {
		t.Errorf("configured backend = %#v, want %#v", profile.Backend, want)
	}
}

func TestConfigDRARegistryRejectsOrderByOnCoreBitmap(t *testing.T) {
	cfg := &Config{DeviceProfiles: []DeviceProfileConfig{{
		Name:     "custom-cpu",
		Driver:   "cpu.example.com",
		Selector: `device.driver == 'cpu.example.com'`,
		Backend:  DeviceProfileBackendConfig{Type: "core-bitmap", OrderBy: "uuid"},
	}}}

	_, err := cfg.DRARegistry()
	if err == nil || !strings.Contains(err.Error(), "orderBy") || !strings.Contains(err.Error(), "custom-cpu") {
		t.Fatalf("Config.DRARegistry() error = %v, want an orderBy error naming the profile", err)
	}
}
