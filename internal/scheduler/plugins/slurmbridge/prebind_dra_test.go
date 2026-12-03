// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package slurmbridge

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	fwk "k8s.io/kube-scheduler/framework"
	"k8s.io/kubernetes/pkg/scheduler/framework"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/SlinkyProject/slurm-bridge/internal/dra"
	"github.com/SlinkyProject/slurm-bridge/internal/scheduler/plugins/slurmbridge/slurmcontrol"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjob"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjobir"
	"github.com/SlinkyProject/slurm-bridge/internal/wellknown"
)

type getResourcesSpy struct {
	slurmcontrol.SlurmControlInterface
	gotNodeName string
	resourceErr error
	liveReads   int
}

func (s *getResourcesSpy) GetAllocation(_ context.Context, _ *corev1.Pod, ir *slurmjobir.SlurmJobIR) (slurmjob.Allocation, error) {
	return slurmjob.Allocation{IR: ir, Jobs: testAllocation(ir)}, nil
}

func (s *getResourcesSpy) GetJob(context.Context, *corev1.Pod) (*slurmcontrol.ExternalJob, error) {
	s.liveReads++
	return &slurmcontrol.ExternalJob{JobId: 1, Nodes: "slurm-worker-0"}, nil
}

func (s *getResourcesSpy) GetResources(ctx context.Context, pod *corev1.Pod, nodeName string) (*slurmcontrol.NodeResources, error) {
	s.gotNodeName = nodeName
	if s.resourceErr != nil {
		return nil, s.resourceErr
	}
	return &slurmcontrol.NodeResources{}, nil
}

func TestSlurmBridge_PreBind_GetResources(t *testing.T) {
	ctx := context.Background()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: metav1.NamespaceDefault,
			Name:      "pod",
			UID:       "test-pod",
			Labels:    map[string]string{wellknown.LabelExternalJobId: "1"},
		},
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kube-worker-1",
			Labels: map[string]string{
				wellknown.LabelSlurmNodeName: "slurm-worker-0",
			},
		},
	}
	spy := &getResourcesSpy{}
	sb := &SlurmBridge{

		kubeNodeIndex: testKubeNodeIndex(t, fake.NewClientBuilder().WithObjects(node).Build()),
		slurmControl:  spy,
		draRegistry:   dra.DefaultRegistry(),
	}

	ir := &slurmjobir.SlurmJobIR{Components: []slurmjobir.SlurmJobComponent{{Pods: corev1.PodList{Items: []corev1.Pod{*pod}}}}}
	for _, tc := range []struct {
		name           string
		claimStatus    bool
		deviceResource string
		existingClaim  bool
		wantRead       bool
		lookupError    error
	}{
		{name: "uses Slurm node name", claimStatus: true, wantRead: true},
		{name: "propagates resource lookup failure", claimStatus: true, wantRead: true, lookupError: errors.New("resource layout request failed")},
		{name: "ordinary Pod"},
		{name: "device plugin without a claim", deviceResource: "example.com/gpu"},
		{name: "unpublished claim after alias removal", deviceResource: "example.com/gpu", existingClaim: true, wantRead: true, lookupError: errors.New("layout needed for recovery")},
		{name: "DeviceClass alias in init container limits", deviceResource: "nvidia.com/gpu", wantRead: true, lookupError: errors.New("requested layout")},
		{name: "unresolved DeviceClass", deviceResource: resourcev1.ResourceDeviceClassPrefix + "gpu", wantRead: true, lookupError: errors.New("layout needed for recovery")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := pod.DeepCopy()
			if tc.claimStatus {
				pod.Status.ExtendedResourceClaimStatus = &corev1.PodExtendedResourceClaimStatus{}
			}
			if tc.deviceResource != "" {
				pod.Spec.InitContainers = []corev1.Container{{Name: "init", Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{corev1.ResourceName(tc.deviceResource): resource.MustParse("1")},
				}}}
			}
			alias := "nvidia.com/gpu"
			class := nvidiaGPUDeviceClass("gpu.nvidia.com")
			class.Spec.ExtendedResourceName = &alias
			builder := fake.NewClientBuilder().WithObjects(class)
			if tc.existingClaim {
				builder = builder.WithObjects(&resourcev1.ResourceClaim{ObjectMeta: metav1.ObjectMeta{
					Namespace: pod.Namespace, Name: allocationClaimName(pod),
				}})
			}
			sb.Client = builder.Build()
			spy.resourceErr, spy.gotNodeName, spy.liveReads = tc.lookupError, "", 0
			state := framework.NewCycleState()
			state.Write(stateKey, &stateData{slurmJobIR: ir, allocation: testAllocation(ir)})
			status := sb.PreBind(ctx, state, pod, node.Name)
			if tc.lookupError != nil {
				if status.Code() != fwk.Error || !errors.Is(status.AsError(), tc.lookupError) {
					t.Fatalf("PreBind() status = %v, want resource lookup error %v", status, tc.lookupError)
				}
			} else if !status.IsSuccess() {
				t.Fatalf("PreBind() status = %v, want success", status)
			}
			wantNode := ""
			if tc.wantRead {
				wantNode = "slurm-worker-0"
			}
			if spy.gotNodeName != wantNode || spy.liveReads != 1 {
				t.Fatalf("layout node = %q, ownership reads = %d; want %q, 1", spy.gotNodeName, spy.liveReads, wantNode)
			}
		})
	}
}
