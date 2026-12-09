// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package slurmbridge

import (
	"context"
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/informers"
	clientsetfake "k8s.io/client-go/kubernetes/fake"
	fwk "k8s.io/kube-scheduler/framework"
	schedulerconfig "k8s.io/kubernetes/pkg/scheduler/apis/config"
	internalcache "k8s.io/kubernetes/pkg/scheduler/backend/cache"
	"k8s.io/kubernetes/pkg/scheduler/framework"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/names"
	fwkruntime "k8s.io/kubernetes/pkg/scheduler/framework/runtime"
	"k8s.io/kubernetes/pkg/scheduler/metrics"
	kubefake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/SlinkyProject/slurm-bridge/internal/scheduler/plugins/slurmbridge/slurmcontrol"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjob"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjobir"
	"github.com/SlinkyProject/slurm-bridge/internal/wellknown"
)

type recordingNominator struct {
	fwk.PodNominator
	nodes []string
}

func (n *recordingNominator) NominatedPodsForNode(node string) []fwk.PodInfo {
	n.nodes = append(n.nodes, node)
	return nil
}

func TestControllerEligibilityRechecksPendingAllocation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		current    slurmjob.ExternalJob
		expectedID int32
		updates    int
	}{
		{"released", slurmjob.ExternalJob{JobId: 7, Pending: true}, 7, 1},
		{"running", slurmjob.ExternalJob{JobId: 7, Nodes: "node"}, 7, 0},
		{"replaced", slurmjob.ExternalJob{JobId: 7, Held: true, Pending: true}, 6, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod", Labels: map[string]string{wellknown.LabelExternalJobId: "7"}}}
			ir := &slurmjobir.SlurmJobIR{Components: []slurmjobir.SlurmJobComponent{{Pods: corev1.PodList{Items: []corev1.Pod{pod}}}}}
			updates := 0
			control := &postFilterSlurmControl{getJobs: []*slurmjob.ExternalJob{&tc.current}, updateJob: func(*slurmjobir.SlurmJobIR) (int32, error) { updates++; return 7, nil }}
			bridge := &SlurmBridge{slurmControl: control}
			err := bridge.UpdatePendingAllocation(t.Context(), slurmjob.Allocation{IR: ir, Jobs: []slurmjob.ExternalJob{{JobId: tc.expectedID, Pending: true, Held: true}}})
			if err != nil || updates != tc.updates || control.releaseCalls != 0 {
				t.Fatalf("updates=%d releases=%d err=%v", updates, control.releaseCalls, err)
			}
		})
	}
}

func TestControllerEligibilityLeavesPendingGangForWorker(t *testing.T) {
	sb, control, pods, _ := nativeFixture(t, slurmjobir.WorkloadAPIVersionV1Beta1)
	sb.controllerEligibility = true
	control.job.Nodes, control.job.Pending, control.job.Held = "", true, true
	for _, pod := range pods {
		state := nativePodState(framework.NewCycleState())
		_, status := sb.PreFilter(t.Context(), state, pod, nil)
		if status.Code() != fwk.Unschedulable {
			t.Fatalf("pending Pod entered node filtering: %v", status)
		}
	}
	if control.releaseCalls != 0 {
		t.Fatalf("binding scheduler released a pending allocation %d times", control.releaseCalls)
	}
}

type volumeEligibilityControl struct{ nativeStateControl }

func (*volumeEligibilityControl) GetNodeNames(context.Context, *string) ([]string, error) {
	return []string{"node1", "node2"}, nil
}

func TestControllerEligibilityVolumeMoveRejectsOldPlacement(t *testing.T) {
	metrics.Register()
	ctx := t.Context()
	nodes := []*corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{Name: "node1", Labels: map[string]string{corev1.LabelHostname: "node1"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "node2", Labels: map[string]string{corev1.LabelHostname: "node2"}}},
	}
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv"}, Spec: corev1.PersistentVolumeSpec{
		PersistentVolumeSource: corev1.PersistentVolumeSource{Local: &corev1.LocalVolumeSource{Path: "/data"}},
		Capacity:               corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
		ClaimRef:               &corev1.ObjectReference{Namespace: "ns", Name: "claim", UID: "claim"},
		NodeAffinity:           &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: corev1.LabelHostname, Operator: corev1.NodeSelectorOpIn, Values: []string{"node1"}}}}}}},
	}}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "claim", Namespace: "ns", UID: "claim", Annotations: map[string]string{"pv.kubernetes.io/bind-completed": "yes"}},
		Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv"}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: "ns", UID: "pod", Labels: map[string]string{wellknown.LabelExternalJobId: "7"}},
		Spec: corev1.PodSpec{SchedulerName: "bridge", Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "claim"}}}}}}
	nominated := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "nominated", Namespace: "ns"}, Status: corev1.PodStatus{NominatedNodeName: "node1"}}
	kube := clientsetfake.NewClientset(nodes[0], nodes[1], pv, pvc, nominated)
	factory := informers.NewSharedInformerFactory(kube, 0)
	snapshot := internalcache.NewSnapshot(nil, nodes[:1])
	profile := schedulerconfig.KubeSchedulerProfile{SchedulerName: "bridge", Plugins: &schedulerconfig.Plugins{
		QueueSort: schedulerconfig.PluginSet{Enabled: []schedulerconfig.Plugin{{Name: names.PrioritySort}}},
		Bind:      schedulerconfig.PluginSet{Enabled: []schedulerconfig.Plugin{{Name: names.DefaultBinder}}},
		PreFilter: schedulerconfig.PluginSet{Enabled: []schedulerconfig.Plugin{{Name: names.VolumeBinding}}},
		Filter:    schedulerconfig.PluginSet{Enabled: []schedulerconfig.Plugin{{Name: names.VolumeBinding}}},
	}, PluginConfig: []schedulerconfig.PluginConfig{{Name: names.VolumeBinding, Args: &schedulerconfig.VolumeBindingArgs{BindTimeoutSeconds: 30, Shape: []schedulerconfig.UtilizationShapePoint{{Utilization: 0, Score: 0}, {Utilization: 100, Score: 10}}}}}}
	nominator := &recordingNominator{}
	binding, err := fwkruntime.NewFramework(ctx, plugins.NewInTreeRegistry(), &profile,
		fwkruntime.WithPodNominator(nominator), fwkruntime.WithClientSet(kube), fwkruntime.WithInformerFactory(factory), fwkruntime.WithSnapshotSharedLister(snapshot), fwkruntime.WithPodActivator(&activateRecorder{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = binding.Close() })
	control := &volumeEligibilityControl{nativeStateControl: nativeStateControl{job: slurmcontrol.ExternalJob{JobId: 7, Nodes: "node1"}}}
	sb := &SlurmBridge{Client: kubefake.NewClientBuilder().WithObjects(pod).Build(), handle: binding, schedulerName: "bridge", slurmControl: control, controllerEligibility: true}
	evaluator, err := sb.DelegatePendingAllocations(ctx, profile, plugins.NewInTreeRegistry(), binding)
	if err != nil {
		t.Fatal(err)
	}
	factory.Start(ctx.Done())
	factory.WaitForCacheSync(ctx.Done())
	ir := &slurmjobir.SlurmJobIR{Components: []slurmjobir.SlurmJobComponent{{Pods: corev1.PodList{Items: []corev1.Pod{*pod}}}}}
	checkExcluded := func(want string) {
		t.Helper()
		if err := wait.PollUntilContextTimeout(ctx, time.Millisecond, 2*time.Second, true, func(context.Context) (bool, error) {
			ready, err := evaluator.Evaluate(ctx, ir)
			return ready && reflect.DeepEqual(ir.Components[0].JobInfo.ExcNodes, []string{want}), err
		}); err != nil {
			t.Fatalf("excluded nodes=%v, want %s: %v", ir.Components[0].JobInfo.ExcNodes, want, err)
		}
	}
	checkExcluded("node2")
	if len(nominator.nodes) == 0 {
		t.Fatal("published nomination was skipped")
	}
	for _, name := range nominator.nodes {
		if name != "node1" {
			t.Fatalf("looked up nominations on %s, which has none", name)
		}
	}
	// Slurm picked node1 from that result, but the volume's topology changed
	// before the binding cycle. Exercise the real VolumeBinding filter.
	moved := pv.DeepCopy()
	moved.Spec.NodeAffinity.Required.NodeSelectorTerms[0].MatchExpressions[0].Values = []string{"node2"}
	if _, err := kube.CoreV1().PersistentVolumes().Update(ctx, moved, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	var status *fwk.Status
	if err := wait.PollUntilContextTimeout(ctx, time.Millisecond, 2*time.Second, true, func(context.Context) (bool, error) {
		state := framework.NewCycleState()
		if _, s, _ := binding.RunPreFilterPlugins(ctx, state, pod); !s.IsSuccess() {
			return false, s.AsError()
		}
		node, _ := snapshot.NodeInfos().Get("node1")
		status = binding.RunFilterPlugins(ctx, state, pod, node)
		return !status.IsSuccess(), nil
	}); err != nil {
		t.Fatal(err)
	}
	if status.Plugin() != names.VolumeBinding {
		t.Fatalf("unexpected rejection: %v", status)
	}
	state := framework.NewCycleState()
	state.Write(stateKey, &stateData{slurmJobIR: ir, allocation: []slurmcontrol.ExternalJob{control.job}, nodeName: "node1"})
	statuses := framework.NewNodeToStatus(map[string]*fwk.Status{"node1": status}, nil)
	if _, result := sb.PostFilter(ctx, state, pod, statuses); !result.IsSuccess() {
		t.Fatal(result)
	}
	if control.deletedPod == nil {
		t.Fatal("old volume-incompatible allocation was retained")
	}
	// Subsequent pending eligibility refreshes advertise the new node set.
	checkExcluded("node1")
	if _, err := snapshot.NodeInfos().Get("node2"); err == nil {
		t.Fatal("eligibility added node2 to the binding snapshot")
	}
}
