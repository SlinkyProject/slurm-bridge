// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package dra

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	resourcev1 "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestDefaultRegistry(t *testing.T) {
	wants := []DeviceProfile{
		{
			Name:     "cpu",
			Driver:   "dra.cpu",
			Selector: `device.driver == "dra.cpu"`,
			Backend:  CoreBitmapBackend{},
		},
		{
			Name:     "gpu.nvidia.com",
			Driver:   "gpu.nvidia.com",
			Selector: `device.driver == 'gpu.nvidia.com' && device.attributes['gpu.nvidia.com'].type == 'gpu'`,
			Backend:  IndexedGRESBackend{GRESName: "gpu"},
		},
		{
			Name:   "dranet-rdma",
			Driver: "dra.net",
			Selector: `device.driver == 'dra.net' && ` +
				`has(device.attributes['dra.net'].pciAddress) && ` +
				`has(device.attributes['dra.net'].rdma) && ` +
				`device.attributes['dra.net'].rdma == true`,
			Backend: IndexedGRESBackend{GRESName: "nic"},
		},
	}
	registry := DefaultRegistry()
	if registry.SupportsDriver("gpu.example.com") {
		t.Error("DefaultRegistry() unexpectedly enabled the example GPU driver")
	}
	if _, ok := registry.LookupByName("gpu.example.com"); ok {
		t.Error("DefaultRegistry() unexpectedly included the example GPU profile")
	}
	if _, ok := registry.LookupBySelector(`device.driver == 'gpu.example.com'`); ok {
		t.Error("DefaultRegistry() unexpectedly included the example GPU selector")
	}

	for _, want := range wants {
		if got, ok := registry.LookupByName(want.Name); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("Registry.LookupByName() = (%#v, %t), want (%#v, true)", got, ok, want)
		}
		if got, ok := registry.LookupBySelector(want.Selector); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("Registry.LookupBySelector() = (%#v, %t), want (%#v, true)", got, ok, want)
		}
	}
}

func TestNewRegistryRejectsDuplicates(t *testing.T) {
	profile := DeviceProfile{
		Name:     "gpu.example.com",
		Driver:   "gpu.example.com",
		Selector: `device.driver == 'gpu.example.com'`,
		Backend:  IndexedGRESBackend{GRESName: "gpu"},
	}
	tests := []struct {
		name     string
		profiles []DeviceProfile
		wantErr  string
	}{
		{name: "duplicate name", profiles: []DeviceProfile{profile, profile}, wantErr: "duplicate device profile name"},
		{name: "duplicate selector", profiles: []DeviceProfile{profile, {
			Name: "other", Driver: profile.Driver, Selector: profile.Selector, Backend: IndexedGRESBackend{GRESName: "gpu"},
		}}, wantErr: "same selector"},
		{name: "invalid selector", profiles: []DeviceProfile{{
			Name: "broken", Driver: "gpu.example.com", Selector: `device.`, Backend: IndexedGRESBackend{GRESName: "gpu"},
		}}, wantErr: "compile selector"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewRegistry(tt.profiles)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("NewRegistry() error = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}

	t.Run("multiple core-bitmap profiles", func(t *testing.T) {
		profileA := DeviceProfile{
			Name:     "profile-a",
			Driver:   "driver-a.example.com",
			Selector: `device.driver == 'driver-a.example.com'`,
			Backend:  CoreBitmapBackend{},
		}
		profileB := DeviceProfile{
			Name:     "profile-b",
			Driver:   "driver-b.example.com",
			Selector: `device.driver == 'driver-b.example.com'`,
			Backend:  CoreBitmapBackend{},
		}
		if _, err := NewRegistry([]DeviceProfile{profileA, profileB}); err == nil || !strings.Contains(err.Error(), "both use the core-bitmap backend") {
			t.Fatalf("NewRegistry() error = %v, want multiple core-bitmap profiles error", err)
		}
	})
}

func TestNewRegistryRejectsInvalidConfiguredProfiles(t *testing.T) {
	valid := DeviceProfile{
		Name:     "gpu.example.com",
		Driver:   "gpu.example.com",
		Selector: `device.driver == 'gpu.example.com'`,
		Backend:  IndexedGRESBackend{GRESName: "gpu"},
	}
	expensiveSelector := "true"
	for i := range 7 {
		expensiveSelector = fmt.Sprintf("[1, 2, 3, 4, 5, 6, 7, 8, 9, 10].all(x%d, %s)", i, expensiveSelector)
	}
	tests := []struct {
		name    string
		profile DeviceProfile
		wantErr string
	}{
		{name: "empty name", profile: func() DeviceProfile {
			profile := valid
			profile.Name = ""
			return profile
		}(), wantErr: "empty name"},
		{name: "invalid name", profile: func() DeviceProfile {
			profile := valid
			profile.Name = "gpu:example"
			return profile
		}(), wantErr: "device profile name"},
		{name: "empty driver", profile: func() DeviceProfile {
			profile := valid
			profile.Driver = ""
			return profile
		}(), wantErr: "empty driver"},
		{name: "invalid driver", profile: func() DeviceProfile {
			profile := valid
			profile.Driver = "not a driver"
			return profile
		}(), wantErr: "invalid driver"},
		{name: "uppercase driver", profile: func() DeviceProfile {
			profile := valid
			profile.Driver = "GPU.example.com"
			return profile
		}(), wantErr: "invalid driver"},
		{name: "long driver", profile: func() DeviceProfile {
			profile := valid
			profile.Driver = strings.Repeat("a", resourcev1.DriverNameMaxLength+1)
			return profile
		}(), wantErr: "maximum length"},
		{name: "empty selector", profile: func() DeviceProfile {
			profile := valid
			profile.Selector = ""
			return profile
		}(), wantErr: "empty selector"},
		{name: "long selector", profile: func() DeviceProfile {
			profile := valid
			profile.Selector = strings.Repeat(" ", resourcev1.CELSelectorExpressionMaxLength+1)
			return profile
		}(), wantErr: "maximum length"},
		{name: "expensive selector", profile: func() DeviceProfile {
			profile := valid
			profile.Selector = expensiveSelector
			return profile
		}(), wantErr: "too complex"},
		{name: "nil backend", profile: func() DeviceProfile {
			profile := valid
			profile.Backend = nil
			return profile
		}(), wantErr: "no backend"},
		{name: "empty GRES name", profile: func() DeviceProfile {
			profile := valid
			profile.Backend = IndexedGRESBackend{}
			return profile
		}(), wantErr: "empty Slurm GRES name"},
		{name: "invalid GRES name", profile: func() DeviceProfile {
			profile := valid
			profile.Backend = IndexedGRESBackend{GRESName: "GPU_name"}
			return profile
		}(), wantErr: "invalid Slurm GRES name"},
		{name: "long GRES name", profile: func() DeviceProfile {
			profile := valid
			profile.Backend = IndexedGRESBackend{GRESName: strings.Repeat("a", indexedGRESNameMaxLength()+1)}
			return profile
		}(), wantErr: "maximum length"},
		{name: "malformed orderBy attribute", profile: func() DeviceProfile {
			profile := valid
			profile.Backend = IndexedGRESBackend{GRESName: "gpu", OrderBy: "pci bus"}
			return profile
		}(), wantErr: "invalid orderBy attribute"},
		{name: "orderBy attribute with an invalid domain", profile: func() DeviceProfile {
			profile := valid
			profile.Backend = IndexedGRESBackend{GRESName: "gpu", OrderBy: "Not_A_Domain/pciBusID"}
			return profile
		}(), wantErr: "invalid orderBy attribute"},
		{name: "unsupported backend", profile: func() DeviceProfile {
			profile := valid
			profile.Backend = unsupportedBackend{}
			return profile
		}(), wantErr: "unsupported backend"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewRegistry([]DeviceProfile{tt.profile})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("NewRegistry() error = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestRegistryLookupsAreExact(t *testing.T) {
	registry := registryWithExampleGPU()
	selector := `device.driver == 'gpu.example.com'`

	if _, ok := registry.LookupByName("GPU.example.com"); ok {
		t.Fatal("Registry.LookupByName() accepted a non-canonical name")
	}
	if _, ok := registry.LookupBySelector(" " + selector); ok {
		t.Fatal("Registry.LookupBySelector() accepted a non-canonical selector")
	}
}

func TestRegistryMatchIndexedGRES(t *testing.T) {
	registry := registryWithExampleGPU()
	tests := []struct {
		name      string
		gres      GRES
		wantName  string
		wantOwned bool
		wantErr   string
	}{
		{
			name:      "indexed GRES",
			gres:      GRES{Name: "gpu", Type: "gpu.example.com"},
			wantName:  "gpu.example.com",
			wantOwned: true,
		},
		{
			name: "unknown type",
			gres: GRES{Name: "license", Type: "matlab"},
		},
		{
			name: "core-bitmap profile name",
			gres: GRES{Name: "gpu", Type: "cpu"},
		},
		{
			name:      "wrong GRES name",
			gres:      GRES{Name: "accelerator", Type: "gpu.example.com"},
			wantOwned: true,
			wantErr:   `expected "gpu" for DeviceProfile "gpu.example.com"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			profile, owned, err := registry.MatchIndexedGRES(tt.gres)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Registry.MatchIndexedGRES() error = %v, want error containing %q", err, tt.wantErr)
				}
				if owned != tt.wantOwned {
					t.Fatalf("Registry.MatchIndexedGRES() owned = %t, want %t", owned, tt.wantOwned)
				}
				return
			}
			if err != nil {
				t.Fatalf("Registry.MatchIndexedGRES() error = %v", err)
			}
			if owned != tt.wantOwned || profile.Name != tt.wantName {
				t.Fatalf("Registry.MatchIndexedGRES() = (%q, %t), want (%q, %t)", profile.Name, owned, tt.wantName, tt.wantOwned)
			}
		})
	}
}

func TestNewRegistryProfileLimit(t *testing.T) {
	profiles := make([]DeviceProfile, maxDeviceProfiles)
	for i := range profiles {
		profiles[i] = DeviceProfile{
			Name:     fmt.Sprintf("profile-%d", i),
			Driver:   "devices.example.com",
			Selector: fmt.Sprintf("device.driver == 'devices.example.com' && %d == %d", i, i),
			Backend:  IndexedGRESBackend{GRESName: "device"},
		}
	}

	if _, err := NewRegistry(profiles); err != nil {
		t.Fatalf("NewRegistry() with %d profiles returned error: %v", maxDeviceProfiles, err)
	}

	profiles = append(profiles, DeviceProfile{})
	if _, err := NewRegistry(profiles); err == nil || !strings.Contains(err.Error(), "maximum is 256") {
		t.Fatalf("NewRegistry() error = %v, want profile limit error", err)
	}
}

func TestRegistryProfilesForDriver(t *testing.T) {
	registry := registryWithExampleGPU()
	gpuProfile, _ := registry.LookupByName("gpu.example.com")
	dranetProfile, _ := registry.LookupByName("dranet-rdma")

	if got := registry.profilesForDriver("gpu.example.com"); !reflect.DeepEqual(got, []DeviceProfile{gpuProfile}) {
		t.Fatalf("Registry.profilesForDriver() = %#v, want %#v", got, []DeviceProfile{gpuProfile})
	}
	if got := registry.profilesForDriver("dra.net"); !reflect.DeepEqual(got, []DeviceProfile{dranetProfile}) {
		t.Fatalf("Registry.profilesForDriver() = %#v, want %#v", got, []DeviceProfile{dranetProfile})
	}
	if got := registry.profilesForDriver("unsupported.example.com"); len(got) != 0 {
		t.Fatalf("Registry.profilesForDriver() = %#v, want no profiles", got)
	}
	if !registry.SupportsDriver("gpu.example.com") {
		t.Fatal("Registry.SupportsDriver() = false for the example driver")
	}
	nvidia, _ := registry.LookupByName("gpu.nvidia.com")
	if got := registry.profilesForDriver("gpu.nvidia.com"); !reflect.DeepEqual(got, []DeviceProfile{nvidia}) {
		t.Fatalf("Registry.profilesForDriver() = %#v, want %#v", got, []DeviceProfile{nvidia})
	}
	if !registry.SupportsDriver("gpu.nvidia.com") {
		t.Fatal("Registry.SupportsDriver() = false for the NVIDIA driver")
	}
	cpu, _ := registry.LookupByName("cpu")
	if got := registry.profilesForDriver("dra.cpu"); !reflect.DeepEqual(got, []DeviceProfile{cpu}) {
		t.Fatalf("Registry.profilesForDriver() = %#v, want %#v", got, []DeviceProfile{cpu})
	}
	if !registry.SupportsDriver("dra.cpu") {
		t.Fatal("Registry.SupportsDriver() = false for the CPU driver")
	}
	if !registry.SupportsDriver("dra.net") {
		t.Fatal("Registry.SupportsDriver() = false for DRANET")
	}
	profileB := DeviceProfile{
		Name:     "profile-b",
		Driver:   "shared.example.com",
		Selector: `device.driver == 'shared.example.com' && device.attributes['shared.example.com'].model == 'b'`,
		Backend:  IndexedGRESBackend{GRESName: "gpu"},
	}
	profileA := DeviceProfile{
		Name:     "profile-a",
		Driver:   "shared.example.com",
		Selector: `device.driver == 'shared.example.com' && device.attributes['shared.example.com'].model == 'a'`,
		Backend:  IndexedGRESBackend{GRESName: "gpu"},
	}
	registry, err := NewRegistry([]DeviceProfile{profileB, profileA})
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}
	if got := registry.profilesForDriver("shared.example.com"); !reflect.DeepEqual(got, []DeviceProfile{profileA, profileB}) {
		t.Fatalf("Registry.profilesForDriver() = %#v, want profiles ordered by name", got)
	}
}

func TestRegistryMatchDeviceClass(t *testing.T) {
	registry := registryWithExampleGPU()
	valid := func() *resourcev1.DeviceClass {
		return &resourcev1.DeviceClass{
			ObjectMeta: metav1.ObjectMeta{
				Name: "gpu.example.com",
			},
			Spec: resourcev1.DeviceClassSpec{
				Selectors: []resourcev1.DeviceSelector{{
					CEL: &resourcev1.CELDeviceSelector{
						Expression: `device.driver == 'gpu.example.com'`,
					},
				}},
			},
		}
	}

	t.Run("matching class", func(t *testing.T) {
		got, err := registry.MatchDeviceClass(valid())
		if err != nil {
			t.Fatalf("Registry.MatchDeviceClass() error = %v", err)
		}
		want, _ := registry.LookupByName("gpu.example.com")
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Registry.MatchDeviceClass() = %#v, want %#v", got, want)
		}
	})

	t.Run("matching NVIDIA GPU class", func(t *testing.T) {
		deviceClass := valid()
		deviceClass.Name = "gpu.nvidia.com"
		deviceClass.Spec.Selectors[0].CEL.Expression = `device.driver == 'gpu.nvidia.com' && device.attributes['gpu.nvidia.com'].type == 'gpu'`

		got, err := registry.MatchDeviceClass(deviceClass)
		if err != nil {
			t.Fatalf("Registry.MatchDeviceClass() error = %v", err)
		}
		want, _ := registry.LookupByName("gpu.nvidia.com")
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Registry.MatchDeviceClass() = %#v, want %#v", got, want)
		}
	})

	t.Run("matching CPU class", func(t *testing.T) {
		deviceClass := valid()
		deviceClass.Name = "dra.cpu"
		deviceClass.Spec.Selectors[0].CEL.Expression = `device.driver == "dra.cpu"`

		got, err := registry.MatchDeviceClass(deviceClass)
		if err != nil {
			t.Fatalf("Registry.MatchDeviceClass() error = %v", err)
		}
		want, _ := registry.LookupByName("cpu")
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Registry.MatchDeviceClass() = %#v, want %#v", got, want)
		}
	})

	t.Run("class configuration does not change profile matching", func(t *testing.T) {
		class := valid()
		want, err := registry.MatchDeviceClass(class)
		if err != nil {
			t.Fatal(err)
		}
		class.Spec.Config = []resourcev1.DeviceClassConfiguration{{DeviceConfiguration: resourcev1.DeviceConfiguration{
			Opaque: &resourcev1.OpaqueDeviceConfiguration{Driver: "gpu.example.com", Parameters: runtime.RawExtension{Raw: []byte(`{"enabled":true}`)}},
		}}}
		got, err := registry.MatchDeviceClass(class)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	})

	tests := []struct {
		name    string
		class   func() *resourcev1.DeviceClass
		wantErr string
	}{
		{
			name:    "nil class",
			class:   func() *resourcev1.DeviceClass { return nil },
			wantErr: "must not be nil",
		},
		{
			name: "no selectors",
			class: func() *resourcev1.DeviceClass {
				class := valid()
				class.Spec.Selectors = nil
				return class
			},
			wantErr: "must have exactly one selector",
		},
		{
			name: "multiple selectors",
			class: func() *resourcev1.DeviceClass {
				class := valid()
				class.Spec.Selectors = append(class.Spec.Selectors, class.Spec.Selectors[0])
				return class
			},
			wantErr: "must have exactly one selector",
		},
		{
			name: "non-CEL selector",
			class: func() *resourcev1.DeviceClass {
				class := valid()
				class.Spec.Selectors[0].CEL = nil
				return class
			},
			wantErr: "must be a CEL selector",
		},
		{
			name: "non-canonical selector",
			class: func() *resourcev1.DeviceClass {
				class := valid()
				class.Spec.Selectors[0].CEL.Expression = ` device.driver == 'gpu.example.com'`
				return class
			},
			wantErr: "does not match a supported device profile",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := registry.MatchDeviceClass(tt.class())
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Registry.MatchDeviceClass() error = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

// registryWithExampleGPU explicitly enables the example GPU fixture alongside
// the built-in profiles.
func registryWithExampleGPU() *Registry {
	defaults := DefaultRegistry()
	profiles := []DeviceProfile{{
		Name:     "gpu.example.com",
		Driver:   "gpu.example.com",
		Selector: `device.driver == 'gpu.example.com'`,
		Backend:  IndexedGRESBackend{GRESName: "gpu"},
	}}
	for _, name := range []string{"cpu", "gpu.nvidia.com", "dranet-rdma"} {
		profile, ok := defaults.LookupByName(name)
		if !ok {
			panic("missing built-in device profile: " + name)
		}
		profiles = append(profiles, profile)
	}
	registry, err := NewRegistry(profiles)
	if err != nil {
		panic(err)
	}
	return registry
}

func TestNewRegistryAcceptsOrderByAttributes(t *testing.T) {
	for _, orderBy := range []string{"uuid", "resource.kubernetes.io/pciBusID"} {
		t.Run(orderBy, func(t *testing.T) {
			registry, err := NewRegistry([]DeviceProfile{{
				Name:     "gpu.example.com",
				Driver:   "gpu.example.com",
				Selector: `device.driver == 'gpu.example.com'`,
				Backend:  IndexedGRESBackend{GRESName: "gpu", OrderBy: orderBy},
			}})
			if err != nil {
				t.Fatalf("NewRegistry() error = %v", err)
			}
			profile, _ := registry.LookupByName("gpu.example.com")
			if got := profile.Backend.(IndexedGRESBackend).OrderBy; got != orderBy {
				t.Errorf("registered profile OrderBy = %q, want %q", got, orderBy)
			}
		})
	}
}
