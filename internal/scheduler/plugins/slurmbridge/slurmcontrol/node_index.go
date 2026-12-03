// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package slurmcontrol

import (
	"context"
	"slices"
	"strings"

	"k8s.io/utils/ptr"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	"github.com/SlinkyProject/slurm-client/pkg/object"
)

const nodePartitionIndex = "slurmbridge-node-partition"

func nodePartitionKeys(obj object.Object) []string {
	return ptr.Deref(obj.(*api.V0044Node).Partitions, nil)
}

func (r *realSlurmControl) GetNodeNames(ctx context.Context, partition *string) ([]string, error) {
	partitions := strings.Split(ptr.Deref(partition, r.partition), ",")
	for i, name := range partitions {
		partitions[i] = strings.TrimSpace(name)
	}
	keys, err := r.nodes.KeysByIndex(ctx, nodePartitionIndex, partitions...)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(keys))
	for _, key := range keys {
		if key != "" {
			names = append(names, string(key))
		}
	}
	slices.Sort(names)
	return names, nil
}
