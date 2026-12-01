// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package scheduler

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	scheduling "k8s.io/api/scheduling/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	schedulinglisters "k8s.io/client-go/listers/scheduling/v1beta1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/events"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
)

type eventTarget struct{ regarding runtime.Object }

func (e *eventTarget) WithLogger(klog.Logger) events.EventRecorderLogger { return e }

func (e *eventTarget) Eventf(regarding, _ runtime.Object, _, _, _, _ string, _ ...any) {
	e.regarding = regarding
}

func TestGangFailureEventTarget(t *testing.T) {
	const failure = "minCount (3) cannot be satisfied: 0 scheduled, 2 remaining"
	const version = "scheduling.k8s.io/v1alpha2"
	index := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	group := &scheduling.PodGroup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "workers", UID: "group-uid", ResourceVersion: "11"},
		Spec:       scheduling.PodGroupSpec{SchedulingPolicy: scheduling.PodGroupSchedulingPolicy{Gang: &scheduling.GangSchedulingPolicy{MinCount: 3}}},
	}
	if err := index.Add(group); err != nil {
		t.Fatal(err)
	}
	target := &eventTarget{}
	recorder := newGangEventRecorder(target, schedulinglisters.NewPodGroupLister(index), version).WithLogger(klog.Background())
	for _, tc := range []struct {
		pod, group, note string
		wantGroup        bool
	}{
		{"worker-a", "workers", failure, true},
		{"worker-b", "workers", "pod group is unschedulable, " + failure, true},
		{"worker-c", "workers", "insufficient eligible nodes", false},
		{"worker-d", "missing", failure, false},
		{"worker-e", "workers", "pod group is unschedulable, insufficient eligible nodes", false},
	} {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: tc.pod}, Spec: corev1.PodSpec{
			SchedulingGroup: &corev1.PodSchedulingGroup{PodGroupName: ptr.To(tc.group)},
		}}
		recorder.Eventf(pod, nil, corev1.EventTypeWarning, "FailedScheduling", "Scheduling", tc.note)
		if tc.wantGroup {
			want := corev1.ObjectReference{APIVersion: version, Kind: "PodGroup", Namespace: group.Namespace, Name: group.Name, UID: group.UID}
			if got, ok := target.regarding.(*corev1.ObjectReference); !ok || *got != want {
				t.Errorf("%s: got %#v, want %#v", tc.pod, target.regarding, want)
			}
		} else if target.regarding != pod {
			t.Errorf("%s: failure should refer to the affected Pod", tc.pod)
		}
	}
}
