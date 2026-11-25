// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package slurmjob

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"k8s.io/utils/ptr"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	slurmclient "github.com/SlinkyProject/slurm-client/pkg/client"
	"github.com/SlinkyProject/slurm-client/pkg/object"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/externaljobinfo"
)

type allocationBatchInformer struct {
	slurmclient.InformerCache
	queries map[string][]string
	jobs    []*api.V0044JobInfo
	err     error
}

func (i *allocationBatchInformer) ByIndexes(_ context.Context, q map[string][]string, out object.ObjectList) error {
	i.queries = q
	if i.err != nil {
		return i.err
	}
	for _, job := range i.jobs {
		out.AppendItem(job.DeepCopy())
	}
	return nil
}
func TestAllocationBatchIncludesLegacyConflicts(t *testing.T) {
	group := &externaljobinfo.GroupIdentity{APIGroup: "scheduling.k8s.io", Kind: "PodGroup", Namespace: "ns", Name: "gang", UID: "uid"}
	modern := externaljobinfo.ExternalJobInfo{PodGroup: group, Pods: []string{"ns/pod/uid"}}
	legacy := externaljobinfo.ExternalJobInfo{Pods: []string{"ns/pod"}}
	job := func(id int32, info externaljobinfo.ExternalJobInfo) *api.V0044JobInfo {
		return &api.V0044JobInfo{JobId: ptr.To(id), AdminComment: ptr.To(info.ToString()), JobState: ptr.To([]api.V0044JobInfoJobState{api.V0044JobInfoJobStatePENDING})}
	}
	i := &allocationBatchInformer{jobs: []*api.V0044JobInfo{job(100, modern), job(101, legacy)}}
	key := AllocationIdentity{Index: GroupJobIndex, Key: group.Key(), legacyPodKeys: []string{"ns/pod/uid", "ns/pod"}}
	jobs, err := IndexedAllocation(t.Context(), i, key)
	if !errors.Is(err, ErrAmbiguousAllocation) || len(jobs) != 2 {
		t.Fatalf("legacy conflict lost: %v %v", jobs, err)
	}
	want := map[string][]string{GroupJobIndex: {group.Key()}, LegacyPodJobIndex: {"ns/pod/uid", "ns/pod"}}
	if !reflect.DeepEqual(i.queries, want) {
		t.Fatalf("queries=%v", i.queries)
	}
	i.err = errors.New("cache unavailable")
	if _, err := IndexedAllocation(t.Context(), i, key); !errors.Is(err, i.err) {
		t.Fatalf("cache error lost: %v", err)
	}
}
