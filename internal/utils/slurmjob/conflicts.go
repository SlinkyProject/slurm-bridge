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
	info := externaljobinfo.ExternalJobInfo{}
	if externaljobinfo.ParseIntoExternalJobInfo(obj.(*api.V0044JobInfo).AdminComment, &info) != nil {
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
	return sets.List(keys)
}

// IndexedAllocationConflicts finds allocations connected to the requested
// ownership keys. Follow related ownership so an ambiguous legacy allocation
// cannot appear to belong to only one of several modern groups. Unrelated jobs
// are never listed or copied; callers still verify ownership live before deletion.
func IndexedAllocationConflicts(ctx context.Context, informer slurmclient.InformerCache, keys sets.Set[string]) ([]api.V0044JobInfo, error) {
	pending, visited := keys.Clone(), sets.New[string]()
	seen := sets.New[object.ObjectKey]()
	var jobs []api.V0044JobInfo
	for len(pending) != 0 {
		cached := &api.V0044JobInfoObjectList{}
		values := sets.List(pending)
		if err := informer.ByIndexes(ctx, map[string][]string{allocationConflictIndex: values}, cached); err != nil {
			return nil, err
		}
		visited.Insert(values...)
		pending.Clear()
		for _, job := range cached.Items {
			if seen.Has(job.GetKey()) {
				continue
			}
			seen.Insert(job.GetKey())
			jobs = append(jobs, job)
			for _, key := range allocationConflictKeys(&job) {
				if !visited.Has(key) {
					pending.Insert(key)
				}
			}
		}
	}
	return jobs, nil
}
