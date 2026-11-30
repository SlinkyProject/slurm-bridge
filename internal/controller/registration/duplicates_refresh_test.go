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
	"pgregory.net/rapid"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	slurmclient "github.com/SlinkyProject/slurm-client/pkg/client"
	slurmfake "github.com/SlinkyProject/slurm-client/pkg/client/fake"
	"github.com/SlinkyProject/slurm-client/pkg/client/interceptor"
	"github.com/SlinkyProject/slurm-client/pkg/object"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/externaljobinfo"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjob"
)

// Each query sees one snapshot. staleReads selects the boundary at which the
// informer starts serving the newer snapshot, independently of the live client.
type refreshingConflictInformer struct {
	slurmclient.InformerCache
	after      slurmclient.InformerCache
	staleReads int
}

func (i *refreshingConflictInformer) ByIndexes(ctx context.Context, queries map[string][]string, out object.ObjectList) error {
	if i.staleReads == 0 {
		return i.after.ByIndexes(ctx, queries, out)
	}
	i.staleReads--
	return i.InformerCache.ByIndexes(ctx, queries, out)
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
	cleanup := func(t rapid.TB, keys sets.Set[string], before, after []object.RuntimeObject, staleReads int) []int32 {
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
		client := interceptor.NewClient(live, interceptor.Funcs{
			Delete: func(ctx context.Context, obj object.Object, opts ...slurmclient.DeleteOption) error {
				jobs, err := worldJobs(ctx, live)
				if err != nil {
					return err
				}
				effect := registrationEffect{Operation: "slurm.cancel", JobID: *obj.(*api.V0044JobInfo).JobId, BeforeJobs: jobs}
				if err := checkSurvivorPreference(registrationState{Effects: []registrationEffect{effect}}); err != nil {
					return err
				}
				return live.Delete(ctx, obj, opts...)
			},
		})
		informer := &refreshingConflictInformer{InformerCache: index(before), after: index(after), staleReads: staleReads}
		r := &Reconciler{slurmClient: client, informer: informer}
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

	composite := func(t rapid.TB, components, releasedOffset int32, staleReads int) []int32 {
		t.Helper()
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
			if offset == releasedOffset {
				component.Priority.Number = ptr.To(int32(100))
			}
			newer = append(newer, component)
		}
		return cleanup(t, keys, before, slices.Concat(before, newer), staleReads)
	}
	t.Run("preserve partially released composite", func(t *testing.T) {
		if got := composite(t, 2, 1, 1); !slices.Equal(got, []int32{30, 31}) {
			t.Fatalf("remaining jobs = %v, want [30 31]", got)
		}
	})
	t.Run("survivor preference across indexed reads", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			components := rapid.Int32Range(2, 6).Draw(rt, "components")
			released := rapid.Int32Range(0, components-1).Draw(rt, "released-offset")
			staleReads := rapid.IntRange(0, 3).Draw(rt, "stale-reads")
			if got := composite(rt, components, released, staleReads); slices.Contains(got, 20) {
				rt.Fatalf("cleanup left duplicate 20 among remaining jobs %v", got)
			}
		})
	})
	t.Run("preserve legacy job with ambiguous ownership", func(t *testing.T) {
		a, b := group("PodGroup", "a"), group("PodGroup", "b")
		current, legacy := job(10, nil, a, "ns/x/current"), job(30, nil, nil, "ns/x", "ns/y")
		// Group B matches the legacy job by y before the refresh and by x afterwards.
		before := []object.RuntimeObject{current, legacy, job(31, nil, b, "ns/y/old")}
		after := []object.RuntimeObject{current, legacy, job(32, nil, b, "ns/x/other")}
		got := cleanup(t, sets.New(a.Key(), "pod/ns/x/current", "pod/ns/x"), before, after, 1)
		if !slices.Equal(got, []int32{10, 30, 32}) {
			t.Fatalf("remaining jobs = %v, want [10 30 32]", got)
		}
	})
}
