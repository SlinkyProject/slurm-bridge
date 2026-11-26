// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registration

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	slurmclient "github.com/SlinkyProject/slurm-client/pkg/client"
	slurmfake "github.com/SlinkyProject/slurm-client/pkg/client/fake"
	"github.com/SlinkyProject/slurm-client/pkg/object"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/externaljobinfo"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjob"
)

// Publish the newer snapshot after the first indexed read.
type refreshingConflictInformer struct {
	slurmclient.InformerCache
	after slurmclient.InformerCache
}

func (i *refreshingConflictInformer) ByIndexes(ctx context.Context, queries map[string][]string, out object.ObjectList) error {
	current := i.InformerCache
	i.InformerCache = i.after
	return current.ByIndexes(ctx, queries, out)
}

func TestDuplicateCleanupAcrossCacheRefresh(t *testing.T) {
	ctx := t.Context()
	group := func(kind, name string) *externaljobinfo.GroupIdentity {
		return &externaljobinfo.GroupIdentity{
			APIGroup: "scheduling.k8s.io", Kind: kind, Namespace: "ns", Name: name, UID: types.UID(name),
		}
	}
	job := func(id int32, composite, leaf *externaljobinfo.GroupIdentity, pods ...string) *api.V0044JobInfo {
		info := externaljobinfo.ExternalJobInfo{CompositePodGroup: composite, PodGroup: leaf, Pods: pods}
		return &api.V0044JobInfo{
			JobId: ptr.To(id), AdminComment: ptr.To(info.ToString()),
			JobState: ptr.To([]api.V0044JobInfoJobState{api.V0044JobInfoJobStatePENDING}),
			Priority: &api.V0044Uint32NoValStruct{Set: ptr.To(true), Number: ptr.To(int32(0))},
		}
	}
	cleanup := func(t *testing.T, keys sets.Set[string], before, after []object.RuntimeObject) []int32 {
		t.Helper()
		index := func(jobs []object.RuntimeObject) slurmclient.InformerCache {
			c := slurmfake.NewFakeClient(jobs...)
			i := c.GetInformer(api.ObjectTypeV0044JobInfo)
			if _, err := slurmjob.NewPodIndex(c, i); err != nil {
				t.Fatal(err)
			}
			return i
		}
		live := slurmfake.NewFakeClient(after...)
		informer := &refreshingConflictInformer{InformerCache: index(before), after: index(after)}
		r := &Reconciler{slurmClient: live, informer: informer}
		if err := r.cleanDuplicateAllocations(ctx, keys); err != nil {
			t.Fatal(err)
		}
		remaining, err := worldJobs(ctx, live)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int32
		for _, j := range remaining {
			ids = append(ids, *j.JobId)
		}
		return ids
	}

	t.Run("preserve partially released composite", func(t *testing.T) {
		const components = int32(2)
		root := group("CompositePodGroup", "root")
		keys := sets.New(root.Key())
		var before, newer []object.RuntimeObject
		for offset := range components {
			name := fmt.Sprintf("leaf-%d", offset)
			leaf := group("PodGroup", name)
			pod := "ns/" + name
			keys.Insert("pod/"+pod, "pod/"+pod+"/uid")
			if offset == 0 {
				// The older allocations contain only the first leaf.
				before = []object.RuntimeObject{job(10, root, leaf, pod+"/uid"), job(20, root, leaf, pod+"/uid")}
			}
			component := job(30+offset, root, leaf, pod+"/uid")
			component.HetJobId = &api.V0044Uint32NoValStruct{Set: ptr.To(true), Number: ptr.To(int32(30))}
			component.HetJobOffset = &api.V0044Uint32NoValStruct{Set: ptr.To(true), Number: ptr.To(offset)}
			component.HetJobIdSet = ptr.To(fmt.Sprintf("30-%d", 30+components-1))
			if offset == 1 {
				component.Priority.Number = ptr.To(int32(100))
			}
			newer = append(newer, component)
		}
		got := cleanup(t, keys, before, slices.Concat(before, newer))
		if !slices.Equal(got, []int32{30, 31}) {
			t.Fatalf("remaining jobs = %v, want [30 31]", got)
		}
	})
	t.Run("preserve legacy job with ambiguous ownership", func(t *testing.T) {
		a, b := group("PodGroup", "a"), group("PodGroup", "b")
		current, legacy := job(10, nil, a, "ns/x/current"), job(30, nil, nil, "ns/x", "ns/y")
		// Group B matches the legacy job by y before the refresh and by x afterwards.
		before := []object.RuntimeObject{current, legacy, job(31, nil, b, "ns/y/old")}
		after := []object.RuntimeObject{current, legacy, job(32, nil, b, "ns/x/other")}
		got := cleanup(t, sets.New(a.Key(), "pod/ns/x/current", "pod/ns/x"), before, after)
		if !slices.Equal(got, []int32{10, 30, 32}) {
			t.Fatalf("remaining jobs = %v, want [10 30 32]", got)
		}
	})
}
