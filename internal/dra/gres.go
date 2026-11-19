// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package dra

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/dynamic-resource-allocation/structured"
	"k8s.io/utils/cpuset"
)

const (
	// AppliedInventoryExtraPrefix identifies node Extra values owned by the DRA
	// GRES inventory integration.
	AppliedInventoryExtraPrefix = "slurm-bridge.dra-gres-map="
	// appliedInventoryVersion records the version of the format used for storing DRA device identities in Slurm
	// node Extra fields. This version is required if the format changes in future.
	appliedInventoryVersion = 1
	devicePathPrefix        = "/dra/"
)

func indexedGRESNameMaxLength() int {
	// Reserve enough space for the largest collision suffix that can occur in
	// a ResourceClaim. Kubernetes limits each claim to 32 device requests.
	return validation.DNS1123LabelMaxLength - 1 - len(strconv.Itoa(resourcev1.DeviceRequestsMaxSize))
}

// GRES identifies a Slurm generic resource by name and type.
type GRES struct {
	Name string
	Type string
}

// String returns the Slurm name:type form.
func (g GRES) String() string {
	return g.Name + ":" + g.Type
}

// GRES returns the indexed Slurm GRES represented by this DeviceProfile.
func (p DeviceProfile) GRES() (GRES, error) {
	switch backend := p.Backend.(type) {
	case IndexedGRESBackend:
		if backend.GRESName == "" {
			return GRES{}, fmt.Errorf("device profile %q has an empty Slurm GRES name", p.Name)
		}
		if len(backend.GRESName) > indexedGRESNameMaxLength() {
			return GRES{}, fmt.Errorf("device profile %q Slurm GRES name %q exceeds the maximum length of %d characters", p.Name, backend.GRESName, indexedGRESNameMaxLength())
		}
		if problems := validation.IsDNS1123Label(backend.GRESName); len(problems) > 0 {
			return GRES{}, fmt.Errorf("device profile %q has invalid Slurm GRES name %q: it must be a Kubernetes DNS-1123 label because it is also used as a DRA request name: %s", p.Name, backend.GRESName, strings.Join(problems, "; "))
		}
		if p.Name == "" {
			return GRES{}, fmt.Errorf("device profile for driver %q has an empty name", p.Driver)
		}
		if !deviceProfileNamePattern.MatchString(p.Name) {
			return GRES{}, fmt.Errorf("device profile name %q is not a valid Slurm GRES type", p.Name)
		}
		return GRES{Name: backend.GRESName, Type: p.Name}, nil
	default:
		return GRES{}, fmt.Errorf("device profile %q has unsupported backend %T", p.Name, p.Backend)
	}
}

// GRESInventory describes one indexed Slurm GRES and its stable DRA device
// mapping. Devices are ordered within the GRES type; Slurm assigns absolute
// indexes across all types which share the same GRES name.
type GRESInventory struct {
	GRES    GRES
	Devices []DeviceIdentity
	// OrderBy is the device attribute which orders Devices, or "" when they
	// are ordered by name; see IndexedGRESBackend.
	OrderBy string

	NUMANodes map[DeviceIdentity][]int
	// Cores holds the Slurm cores local to each device; see WithNUMACores.
	Cores map[DeviceIdentity][]int
}

// WithNUMACores returns a copy of the inventory with each device bound to the
// union of its NUMA nodes' cores. Slurm takes one core range per device, so
// devices whose cores are not contiguous stay unbound.
func (g GRESInventory) WithNUMACores(numaCores map[int][]int) GRESInventory {
	g.Cores = nil
	for _, device := range g.Devices {
		var cores []int
		for _, node := range g.NUMANodes[device] {
			cores = append(cores, numaCores[node]...)
		}
		if len(cores) == 0 {
			continue
		}
		slices.Sort(cores)
		cores = slices.Compact(cores)
		if cores[len(cores)-1]-cores[0] != len(cores)-1 {
			continue
		}
		if g.Cores == nil {
			g.Cores = make(map[DeviceIdentity][]int)
		}
		g.Cores[device] = cores
	}
	return g
}

// deviceCores returns the Slurm cores of the device at index i, or "".
func (g GRESInventory) deviceCores(i int) string {
	cores := g.Cores[g.Devices[i]]
	if len(cores) == 0 {
		return ""
	}
	return cpuset.New(cores...).String()
}

// GRES translates indexed-GRES profiles into Slurm GRES inventory.
func (n NodeInventory) GRES() ([]GRESInventory, error) {
	var inventory []GRESInventory
	for _, profileInventory := range n.Profiles {
		profile := profileInventory.Profile
		if profile.UsesCoreBitmap() {
			continue
		}
		if !profile.UsesIndexedGRES() {
			return nil, fmt.Errorf("device profile %q has unsupported backend %T", profile.Name, profile.Backend)
		}
		gres, err := profile.GRES()
		if err != nil {
			return nil, err
		}
		inventory = append(inventory, GRESInventory{
			GRES:      gres,
			Devices:   slices.Clone(profileInventory.Devices),
			OrderBy:   profile.OrderBy(),
			NUMANodes: maps.Clone(profileInventory.NUMANodes),
		})
	}
	return inventory, nil
}

func (g GRESInventory) appliedInventoryEntry() (string, []string, error) {
	profileName := g.GRES.Type
	if profileName == "" {
		return "", nil, fmt.Errorf("cannot encode applied inventory with an empty device profile name")
	}
	devices := make([]string, len(g.Devices))
	for i, device := range g.Devices {
		path, err := encodeDevicePath(device)
		if err != nil {
			return "", nil, fmt.Errorf("encode device profile %q index %d: %w", profileName, i, err)
		}
		devices[i] = path
	}
	return profileName, devices, nil
}

// SlurmConfig returns the Gres and GresConf entries for this inventory.
func (g GRESInventory) SlurmConfig() (string, string, error) {
	profileName, devices, err := g.appliedInventoryEntry()
	if err != nil {
		return "", "", err
	}
	if g.GRES.Name == "" {
		return "", "", fmt.Errorf("cannot configure device profile %q with an empty Slurm GRES name", profileName)
	}
	if len(devices) == 0 {
		return "", "", fmt.Errorf("cannot configure device profile %q without devices", profileName)
	}

	gresConf := make([]string, len(devices))
	for i, device := range devices {
		gresConf[i] = fmt.Sprintf("count=1,name=%s,type=%s,file=%s", g.GRES.Name, profileName, device)
		if cores := g.deviceCores(i); cores != "" {
			// Dynamic node GresConf rejects the Cores key; its cpus key
			// takes core indexes.
			gresConf[i] += ",cpus=" + cores
		}
	}
	// Dynamic-node GresConf records are separated by '+'. One record per
	// device preserves the array order as Slurm's GRES index order.
	return fmt.Sprintf("%s:%d", g.GRES.String(), len(devices)), strings.Join(gresConf, "+"), nil
}

// AppliedProfileInventory records the DRA devices represented by a contiguous
// range of Slurm GRES indexes for one DeviceProfile.
type AppliedProfileInventory struct {
	FirstIndex int
	Devices    []DeviceIdentity
}

// AppliedInventory records the DRA devices represented by Slurm GRES indexes,
// keyed by stable DeviceProfile name.
type AppliedInventory map[string]AppliedProfileInventory

// Devices returns the devices represented by indexes for a DeviceProfile.
// The order of the returned devices matches the order of indexes.
func (a AppliedInventory) Devices(profileName string, indexes []int) ([]DeviceIdentity, error) {
	profile, ok := a[profileName]
	if !ok {
		return nil, fmt.Errorf("applied inventory does not contain device profile %q", profileName)
	}

	selected := make([]DeviceIdentity, len(indexes))
	seen := make(map[int]struct{}, len(indexes))
	for i, index := range indexes {
		localIndex := index - profile.FirstIndex
		if localIndex < 0 || localIndex >= len(profile.Devices) {
			return nil, fmt.Errorf("slurm GRES index %d is outside device profile %q inventory range %d-%d", index, profileName, profile.FirstIndex, profile.FirstIndex+len(profile.Devices)-1)
		}
		if _, ok := seen[index]; ok {
			return nil, fmt.Errorf("slurm GRES index %d is repeated for device profile %q", index, profileName)
		}
		seen[index] = struct{}{}
		selected[i] = profile.Devices[localIndex]
	}
	return selected, nil
}

type appliedProfileInventoryWire struct {
	FirstIndex int      `json:"firstIndex"`
	Devices    []string `json:"devices"`
	// Cores makes locality changes re-register the node.
	Cores []string `json:"cores,omitempty"`
}

type appliedInventoryWire struct {
	Version int `json:"v"`
	// The profile name is also the Slurm GRES type. The GRES name is omitted
	// because the DeviceProfile registry supplies it.
	Profiles       map[string]appliedProfileInventoryWire `json:"profiles"`
	CPUFingerprint string                                 `json:"cpuFingerprint,omitempty"`
}

// EncodeAppliedInventory encodes indexed GRES inventory for a Slurm node Extra
// field. Slurm starts each GRES name at index zero and assigns indexes across
// all types which share that name.
func EncodeAppliedInventory(inventory []GRESInventory) (string, error) {
	profiles := make(map[string]appliedProfileInventoryWire, len(inventory))
	nextIndexes := make(map[string]int)
	for _, gres := range inventory {
		profileName, devices, err := gres.appliedInventoryEntry()
		if err != nil {
			return "", err
		}
		if _, ok := profiles[profileName]; ok {
			return "", fmt.Errorf("cannot encode duplicate device profile %q", profileName)
		}
		firstIndex := nextIndexes[gres.GRES.Name]
		profile := appliedProfileInventoryWire{
			FirstIndex: firstIndex,
			Devices:    devices,
		}
		if len(gres.Cores) > 0 {
			profile.Cores = make([]string, len(devices))
			for i := range devices {
				profile.Cores[i] = gres.deviceCores(i)
			}
		}
		profiles[profileName] = profile
		nextIndexes[gres.GRES.Name] = firstIndex + len(devices)
	}

	data, err := json.Marshal(appliedInventoryWire{
		Version:  appliedInventoryVersion,
		Profiles: profiles,
	})
	if err != nil {
		return "", fmt.Errorf("encode applied inventory: %w", err)
	}
	return AppliedInventoryExtraPrefix + string(data), nil
}

// DecodeAppliedInventory decodes the profile-to-index mapping stored in a
// Slurm node Extra field.
func DecodeAppliedInventory(extra string) (AppliedInventory, error) {
	data, ok := strings.CutPrefix(extra, AppliedInventoryExtraPrefix)
	if !ok {
		return nil, fmt.Errorf("slurm node Extra does not contain a DRA GRES map")
	}

	var wire appliedInventoryWire
	if err := json.Unmarshal([]byte(data), &wire); err != nil {
		return nil, fmt.Errorf("decode applied inventory: %w", err)
	}
	if wire.Version != appliedInventoryVersion {
		return nil, fmt.Errorf("unsupported applied inventory version %d", wire.Version)
	}
	if wire.Profiles == nil {
		return nil, fmt.Errorf("applied inventory has no profiles map")
	}

	inventory := make(AppliedInventory, len(wire.Profiles))
	for profileName, profile := range wire.Profiles {
		if profileName == "" {
			return nil, fmt.Errorf("applied inventory contains an empty device profile name")
		}
		if profile.FirstIndex < 0 {
			return nil, fmt.Errorf("applied inventory device profile %q has negative first Slurm GRES index %d", profileName, profile.FirstIndex)
		}
		devices := make([]DeviceIdentity, len(profile.Devices))
		for i, path := range profile.Devices {
			device, err := decodeDevicePath(path)
			if err != nil {
				return nil, fmt.Errorf("decode device profile %q index %d: %w", profileName, i, err)
			}
			devices[i] = device
		}
		inventory[profileName] = AppliedProfileInventory{
			FirstIndex: profile.FirstIndex,
			Devices:    devices,
		}
	}
	return inventory, nil
}

// WithAppliedCPUFingerprint adds the CPU topology fingerprint to the GRES inventory.
func WithAppliedCPUFingerprint(extra, fingerprint string) (string, error) {
	if extra == "" {
		var err error
		extra, err = EncodeAppliedInventory(nil)
		if err != nil {
			return "", err
		}
	}
	if _, err := DecodeAppliedInventory(extra); err != nil {
		return "", err
	}
	var wire appliedInventoryWire
	if err := json.Unmarshal([]byte(strings.TrimPrefix(extra, AppliedInventoryExtraPrefix)), &wire); err != nil {
		return "", err
	}
	wire.CPUFingerprint = fingerprint
	data, err := json.Marshal(wire)
	return AppliedInventoryExtraPrefix + string(data), err
}

// AppliedCPUFingerprint returns the CPU fingerprint, or an empty string for GRES-only inventory.
func AppliedCPUFingerprint(extra string) (string, error) {
	if _, err := DecodeAppliedInventory(extra); err != nil {
		return "", err
	}
	var wire appliedInventoryWire
	if err := json.Unmarshal([]byte(strings.TrimPrefix(extra, AppliedInventoryExtraPrefix)), &wire); err != nil {
		return "", err
	}
	return wire.CPUFingerprint, nil
}

func encodeDevicePath(device DeviceIdentity) (string, error) {
	driver := device.Driver.String()
	pool := device.Pool.String()
	name := device.Device.String()
	if driver == "" || pool == "" || name == "" {
		return "", fmt.Errorf("DRA device identity must contain a driver, pool, and device name")
	}
	return devicePathPrefix + driver + "/" + pool + "/" + name, nil
}

func decodeDevicePath(path string) (DeviceIdentity, error) {
	identity, ok := strings.CutPrefix(path, devicePathPrefix)
	if !ok {
		return DeviceIdentity{}, fmt.Errorf("device path %q must start with %q", path, devicePathPrefix)
	}
	driver, poolAndDevice, ok := strings.Cut(identity, "/")
	if !ok {
		return DeviceIdentity{}, fmt.Errorf("device path %q must contain a driver, pool, and device name", path)
	}
	lastSlash := strings.LastIndexByte(poolAndDevice, '/')
	if driver == "" || lastSlash <= 0 || lastSlash == len(poolAndDevice)-1 {
		return DeviceIdentity{}, fmt.Errorf("device path %q must contain a driver, pool, and device name", path)
	}
	return structured.MakeDeviceID(driver, poolAndDevice[:lastSlash], poolAndDevice[lastSlash+1:]), nil
}
