// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package slurmjob

import (
	"context"

	"k8s.io/apimachinery/pkg/util/sets"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	slurmclient "github.com/SlinkyProject/slurm-client/pkg/client"
	"github.com/SlinkyProject/slurm-client/pkg/object"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/externaljobinfo"
)

const allocationConflictIndex = "bridge.allocation-conflict"

// Include name-only aliases for legacy ownership discovery. These are candidate
// matches, not proof that an allocation owns a current Pod or group.
func allocationConflictKeys(obj object.Object) []string {
	job := obj.(*api.V0044JobInfo)
	if isFinishedJob(job) {
		return nil
	}
	info := externaljobinfo.ExternalJobInfo{}
	if externaljobinfo.ParseIntoExternalJobInfo(job.AdminComment, &info) != nil {
		return nil
	}
	keys := sets.New[string]()
	for _, group := range []*externaljobinfo.GroupIdentity{info.PodGroup, info.CompositePodGroup} {
		if group != nil {
			keys.Insert(group.Key())
		}
	}
	for _, key := range info.Pods {
		pod := externaljobinfo.ParsePodKey(key)
		keys.Insert("pod/"+key, "pod/"+pod.Namespace+"/"+pod.Name)
	}
	return keys.UnsortedList()
}

// IndexedAllocationConflicts finds active jobs connected to the requested
// ownership keys in a single informer snapshot.
func IndexedAllocationConflicts(ctx context.Context, informer slurmclient.InformerCache, keys sets.Set[string]) ([]api.V0044JobInfo, error) {
	lookupKeys := keys.Clone()
	for len(lookupKeys) != 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cached := &api.V0044JobInfoObjectList{}
		if err := informer.ByIndexes(ctx, map[string][]string{allocationConflictIndex: lookupKeys.UnsortedList()}, cached); err != nil {
			return nil, err
		}
		// A refresh can change any previously queried key. Keep only the keys
		// between reads until one result covers all the ownership it describes.
		queriedCount := len(lookupKeys)
		for i := range cached.Items {
			lookupKeys.Insert(allocationConflictKeys(&cached.Items[i])...)
		}
		if len(lookupKeys) == queriedCount {
			return cached.Items, nil
		}
	}
	return nil, nil
}
