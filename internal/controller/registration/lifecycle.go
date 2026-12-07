// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package registration

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	lwsv1 "sigs.k8s.io/lws/api/leaderworkerset/v1"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	slurmclient "github.com/SlinkyProject/slurm-client/pkg/client"
	slurmerrors "github.com/SlinkyProject/slurm-client/pkg/errors"
	"github.com/SlinkyProject/slurm-client/pkg/object"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/externaljobinfo"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjob"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjobir"
	"github.com/SlinkyProject/slurm-bridge/internal/wellknown"
)

// membershipClient uses the selected reader while retaining the scheme needed
// to resolve legacy controller ownership.
type membershipClient struct {
	client.Client
	reader client.Reader
}

func (c membershipClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return c.reader.Get(ctx, key, obj, opts...)
}
func (c membershipClient) List(ctx context.Context, obj client.ObjectList, opts ...client.ListOption) error {
	return c.reader.List(ctx, obj, opts...)
}

// componentMembers retains recorded members and already-published or bound Pods.
func (r *Reconciler) componentMembers(ctx context.Context, reader client.Reader, job slurmjob.RegisteredJob, membership slurmjob.AllocationPodIndex) ([]corev1.Pod, error) {
	info := job.Ownership()
	members := make(map[string]corev1.Pod)
	add := func(pods []corev1.Pod) {
		for _, pod := range pods {
			if pod.Spec.SchedulerName == r.schedulerName {
				members[externaljobinfo.PodKey(&pod)] = pod
			}
		}
	}
	addGroup := func(pods []corev1.Pod) {
		for _, pod := range pods {
			if membership.Contains(&pod, job.JobId) || pod.Spec.NodeName != "" || pod.Labels[wellknown.LabelExternalJobId] == strconv.Itoa(int(job.JobId)) {
				add([]corev1.Pod{pod})
			}
		}
	}
	if info.PodGroup != nil {
		pods, _, err := r.membersFrom(ctx, reader, groupKey(*info.PodGroup))
		if err != nil && !errors.Is(err, slurmjobir.ErrorPodGroupNoPods) {
			return nil, err
		}
		addGroup(pods)
	}
	for _, key := range info.Pods {
		ref := externaljobinfo.ParsePodKey(key)
		pod := &corev1.Pod{}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, pod); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		if ref.UID != "" && ref.UID != pod.UID {
			continue
		}
		add([]corev1.Pod{*pod})
		// Older records have only Pod identities. Resolve their current group while
		// an original member still exists, including a legacy LWS's late workers.
		if info.PodGroup == nil && pod.Spec.SchedulerName == r.schedulerName {
			root, err := slurmjobir.WorkloadRootForPod(membershipClient{Client: r.Client, reader: reader}, r.workloadAPI, ctx, pod)
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			current := allocationKey(pod, *root)
			if current.Kind != "Pod" {
				pods, _, err := r.membersFrom(ctx, reader, current)
				if err != nil && !errors.Is(err, slurmjobir.ErrorPodGroupNoPods) && !errors.Is(err, slurmjob.ErrLWSLeaderMissing) {
					return nil, err
				}
				addGroup(pods)
			}
		}
	}
	// Keep published members visible even after their owning group is removed.
	// Labels are only evidence to retain an allocation, never to adopt ownership.
	labeled := &corev1.PodList{}
	if err := reader.List(ctx, labeled, client.MatchingLabels{wellknown.LabelExternalJobId: strconv.Itoa(int(job.JobId))}); err != nil {
		return nil, err
	}
	for _, pod := range labeled.Items {
		if !podReadyForCleanup(&pod) {
			add([]corev1.Pod{pod})
		}
	}
	result := make([]corev1.Pod, 0, len(members))
	for _, pod := range members {
		result = append(result, pod)
	}
	return result, nil
}

func needsAllocation(pods []corev1.Pod) bool {
	for i := range pods {
		if !podReadyForCleanup(&pods[i]) {
			return true
		}
	}
	return false
}

// releasable reports whether an allocation can be released. LWS recreates the
// whole group when one of its pods is lost (RecreateGroupOnPodRestart, the only
// policy admitted), so a lost LWS member releases the allocation without
// waiting for the surviving members to terminate.
func releasable(pods []corev1.Pod) bool {
	if !needsAllocation(pods) {
		return true
	}
	return slices.ContainsFunc(pods, func(p corev1.Pod) bool {
		return p.Labels[lwsv1.SetNameLabelKey] != "" && podReadyForCleanup(&p)
	})
}

// readComponent returns the current Pods and whether their Slurm allocation can be released.
func (r *Reconciler) readComponent(ctx context.Context, reader client.Reader, job slurmjob.RegisteredJob, gang *externaljobinfo.GroupIdentity) ([]corev1.Pod, bool, error) {
	batch := slurmjob.IndexAllocationPods([]slurmjob.RegisteredJob{job})
	pods, err := r.componentMembers(ctx, reader, job, batch)
	if err != nil {
		return nil, false, err
	}
	if releasable(pods) {
		return pods, true, nil
	}
	if gang == nil || job.HetJobId != 0 || job.Nodes == "" || job.Pending || job.Finished {
		return pods, false, nil
	}

	// A bound survivor still uses the nodes. Only members of this submission count toward quorum.
	remaining := 0
	for i := range pods {
		pod := &pods[i]
		if podReadyForCleanup(pod) {
			continue
		}
		if pod.Spec.NodeName != "" || pod.Status.Phase == corev1.PodRunning {
			return pods, false, nil
		}
		if batch.Contains(pod, job.JobId) {
			remaining++
		}
	}
	if remaining >= len(job.Ownership().Pods) {
		return pods, false, nil
	}
	pg := &slurmjobir.PodGroup{TypeMeta: r.workloadAPI.PodGroupTypeMeta}
	if err := reader.Get(ctx, groupKey(*gang).objectKey(), pg); err != nil {
		return pods, false, client.IgnoreNotFound(err)
	}
	policy := pg.Spec.SchedulingPolicy.Gang
	return pods, pg.UID == gang.UID && policy != nil && remaining < int(policy.MinCount), nil
}

// liveJob is used only at destructive boundaries. Missing jobs are released;
// unknown states and transport errors must retain finalizers and claims.
func (r *Reconciler) liveJob(ctx context.Context, id int32) (*api.V0044JobInfo, error) {
	raw := &api.V0044JobInfo{}
	key := object.ObjectKey(strconv.Itoa(int(id)))
	if err := r.slurmClient.Get(ctx, key, raw, &slurmclient.GetOptions{SkipCache: true}); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil, nil //nolint:nilnil // An absent allocation is a confirmed release.
		}
		return nil, err
	}
	if raw.GetKey() != key {
		return nil, fmt.Errorf("slurm returned job %s for %s", raw.GetKey(), key)
	}
	return raw, nil
}

// Slurm can report a terminal state alongside COMPLETING while epilog cleanup still
// holds resources. Keep Kubernetes claims until that allocation is released.
func allocationReleased(raw *api.V0044JobInfo) (bool, error) {
	job, err := slurmjob.FromJobInfo(raw)
	return job.Finished && !slices.Contains(ptr.Deref(raw.JobState, nil), api.V0044JobInfoJobStateCOMPLETING), err
}

func (r *Reconciler) releaseComponent(ctx context.Context, cached slurmjob.RegisteredJob, gang *externaljobinfo.GroupIdentity) (bool, error) {
	raw, err := r.liveJob(ctx, cached.JobId)
	if err != nil || raw == nil {
		return raw == nil && err == nil, err
	}
	live, err := slurmjob.FromJobInfo(raw)
	if err != nil {
		return false, err
	}
	if live.Finished {
		return allocationReleased(raw)
	}
	var info externaljobinfo.ExternalJobInfo
	if err := externaljobinfo.ParseIntoExternalJobInfo(raw.AdminComment, &info); err != nil {
		return false, err
	}
	if live.AllocationID() != cached.AllocationID() || live.HetJobOffset != cached.HetJobOffset || !reflect.DeepEqual(info, cached.Ownership()) {
		return false, fmt.Errorf("ownership changed for job %d", cached.JobId)
	}
	cached.ExternalJob = live
	_, canRelease, err := r.readComponent(ctx, r.liveMembers(), cached, gang)
	if err != nil || !canRelease {
		return false, err
	}
	if live.HetJobId != 0 && (live.Pending || live.HetJobOffset == 0) {
		// Pending components and component zero cannot be canceled independently.
		// Check every live component and its current members, including uncached
		// components. New composite leaves have no component in this allocation and
		// cannot use it, so they must not prevent its cancellation.
		all := &api.V0044JobInfoObjectList{}
		if err := r.slurmClient.List(ctx, all, &slurmclient.ListOptions{SkipCache: true}); err != nil {
			return false, err
		}
		for _, raw := range all.Items {
			if raw.HetJobId == nil || ptr.Deref(raw.HetJobId.Number, 0) != live.HetJobId {
				continue
			}
			sibling, err := slurmjob.RegisteredJobFromInfo(&raw)
			if err != nil {
				return false, err
			}
			_, canRelease, err := r.readComponent(ctx, r.liveMembers(), sibling, nil)
			if err != nil || !canRelease {
				return false, err
			}
		}
	}
	if live.HetJobId != 0 && !live.Pending {
		err = r.slurmControl.TerminateHetJobComponent(ctx, live.HetJobId, live.HetJobOffset)
	} else {
		err = r.slurmControl.TerminateJob(ctx, live.AllocationID())
	}
	if err != nil {
		return false, err
	}
	// A cancellation acknowledgement is not proof that nodes have been released.
	raw, err = r.liveJob(ctx, cached.JobId)
	if err != nil || raw == nil {
		return raw == nil && err == nil, err
	}
	return allocationReleased(raw)
}

func (r *Reconciler) reconcileLifecycle(ctx context.Context, key Request, pods []corev1.Pod, jobs []slurmjob.RegisteredJob) (bool, error) {
	if len(jobs) == 0 && r.recent != nil && slices.ContainsFunc(pods, func(p corev1.Pod) bool { return podReadyForCleanup(&p) }) {
		if value, cooling := r.recent.Get(key); cooling {
			id := value.(int32)
			if id == 0 {
				return true, nil
			}
			raw, err := r.liveJob(ctx, id)
			if err != nil {
				return false, err
			}
			if raw != nil {
				released, err := allocationReleased(raw)
				if err != nil {
					return false, err
				}
				if !released {
					return true, nil
				}
			}
		}
	}
	members := make(map[string]corev1.Pod)
	for _, pod := range pods {
		members[externaljobinfo.PodKey(&pod)] = pod
	}
	released := make(map[int32]bool)
	associatedJobs := make(map[string][]int32)
	waiting := false
	// Reconcile routes composite allocations to their root. Legacy records may have no PodGroup.
	nativeGroup := key.APIGroup == "scheduling.k8s.io" && key.Kind == "PodGroup" && r.workloadAPI != nil
	for _, job := range jobs {
		var gang *externaljobinfo.GroupIdentity
		if nativeGroup {
			gang = job.Ownership().PodGroup
		}
		current, canRelease, err := r.readComponent(ctx, r.cachedMembers(), job, gang)
		if err != nil {
			return false, err
		}
		for _, pod := range current {
			members[externaljobinfo.PodKey(&pod)] = pod
			associatedJobs[externaljobinfo.PodKey(&pod)] = append(associatedJobs[externaljobinfo.PodKey(&pod)], job.JobId)
		}
		if job.Finished && !slices.ContainsFunc(current, func(p corev1.Pod) bool { return slices.Contains(p.Finalizers, wellknown.FinalizerScheduler) }) {
			released[job.JobId] = true
			continue
		}
		if !canRelease && !job.Finished {
			continue
		}
		released[job.JobId], err = r.releaseComponent(ctx, job, gang)
		if err != nil {
			return false, err
		}
		if !released[job.JobId] && canRelease {
			waiting = true
		}
	}
	for _, pod := range members {
		if pod.Spec.SchedulerName != r.schedulerName {
			continue
		}
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&pod)}
		if !podReadyForCleanup(&pod) {
			if hasRegistrationGate(&pod) {
				continue
			}
			changed, err := r.syncPod(ctx, req)
			if err != nil {
				return false, err
			}
			if changed {
				waiting = true
				continue
			}
			continue
		}
		// Keep a terminal member's identity until all allocations associated with it
		// have released. A cache miss, including after restart, is not confirmation.
		safe := true
		for _, id := range associatedJobs[externaljobinfo.PodKey(&pod)] {
			if !released[id] {
				safe = false
			}
		}
		if !safe {
			continue
		}
		id := slurmjobir.ParseSlurmJobId(pod.Labels[wellknown.LabelExternalJobId])
		if id > 0 && !released[id] {
			raw, err := r.liveJob(ctx, id)
			if err != nil {
				return false, err
			}
			if raw != nil {
				released, err := allocationReleased(raw)
				if err != nil {
					return false, err
				}
				if !released {
					waiting = true
					continue
				}
			}
		}
		if err := r.prepareTerminalPod(ctx, req, &pod); err != nil {
			return false, err
		}
	}
	return waiting, nil
}
