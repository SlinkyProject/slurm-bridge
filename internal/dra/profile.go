// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package dra

import (
	"errors"
	"fmt"
)

// ErrExclusiveCPUAllocation reports unsupported exclusive CPU requests.
var ErrExclusiveCPUAllocation = errors.New("CPU DRA does not support exclusive Slurm allocations; set slurmjob.slinky.slurm.net/exclusive: \"false\" on the Pod")

// Backend describes how Slurm represents and enforces devices in a
// DeviceProfile.
type Backend interface {
	fmt.Stringer
}

// NewBackend constructs a backend from its stable type name. gresName is used
// only by indexed-gres backends. NewRegistry validates the resulting profile.
func NewBackend(typeName, gresName string) (Backend, error) {
	switch typeName {
	case (CoreBitmapBackend{}).String():
		return CoreBitmapBackend{}, nil
	case (IndexedGRESBackend{}).String():
		return IndexedGRESBackend{GRESName: gresName}, nil
	default:
		return nil, fmt.Errorf("unsupported backend type %q", typeName)
	}
}

// CoreBitmapBackend represents devices allocated through Slurm's CPU bitmap.
type CoreBitmapBackend struct{}

// String returns the stable name of the backend.
func (CoreBitmapBackend) String() string {
	return "core-bitmap"
}

// IndexedGRESBackend represents devices allocated through an indexed Slurm
// GRES.
type IndexedGRESBackend struct {
	GRESName string
	// OrderBy optionally names the string device attribute, as published in
	// the ResourceSlice, whose value orders devices into Slurm GRES indexes.
	// Devices are ordered by name when it is empty.
	OrderBy string
}

// String returns the stable name of the backend.
func (IndexedGRESBackend) String() string {
	return "indexed-gres"
}

// DeviceProfile describes a disjoint physical device pool that Slurm can
// enforce. Selector is the canonical CEL expression a DeviceClass must use to
// resolve to this profile.
type DeviceProfile struct {
	Name     string
	Driver   string
	Selector string
	Backend  Backend
}

// OrderBy returns the device attribute which orders the profile's devices into
// Slurm GRES indexes, or "" when they are ordered by name.
func (p DeviceProfile) OrderBy() string {
	backend, _ := p.Backend.(IndexedGRESBackend)
	return backend.OrderBy
}

// UsesCoreBitmap reports whether Slurm allocates the profile through its CPU
// bitmap.
func (p DeviceProfile) UsesCoreBitmap() bool {
	_, ok := p.Backend.(CoreBitmapBackend)
	return ok
}

// UsesIndexedGRES reports whether Slurm allocates the profile as an indexed
// generic resource.
func (p DeviceProfile) UsesIndexedGRES() bool {
	_, ok := p.Backend.(IndexedGRESBackend)
	return ok
}
