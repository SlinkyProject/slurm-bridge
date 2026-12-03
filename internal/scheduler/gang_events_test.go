// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package scheduler

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	scheduling "k8s.io/api/scheduling/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	schedulinglisters "k8s.io/client-go/listers/scheduling/v1beta1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/events"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"k8s.io/klog/v2"
	"k8s.io/kubernetes/pkg/features"
	kubescheduler "k8s.io/kubernetes/pkg/scheduler"
	st "k8s.io/kubernetes/pkg/scheduler/testing"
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
		{"worker-f", "workers", "pod group is unschedulable, 0/2 placements are available, first placement status: insufficient eligible nodes", false},
		{"worker-g", "workers", "pod group is unschedulable, minCount (3) cannot be satisfied: 1 scheduled, 1 remaining, waiting for previous Bridge allocation to release resources", true},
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

func TestGangFailureEventSeries(t *testing.T) {
	for _, placements := range []bool{false, true} {
		t.Run(fmt.Sprintf("placements=%t", placements), func(t *testing.T) {
			featuregatetesting.SetFeatureGatesDuringTest(t, utilfeature.DefaultFeatureGate, featuregatetesting.FeatureOverrides{
				features.GenericWorkload:                 true,
				features.TopologyAwareWorkloadScheduling: placements,
				features.CompositePodGroup:               placements,
			})
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			group := st.MakePodGroup().Namespace("ns").Name("workers").UID("group-uid").MinCount(3).Obj()
			node := st.MakeNode().Name("node").Capacity(map[corev1.ResourceName]string{corev1.ResourceCPU: "1"}).Obj()
			client := fake.NewClientset(group, node)
			factory := informers.NewSharedInformerFactory(client, 0)
			broadcaster := events.NewBroadcaster(&events.EventSinkImpl{Interface: client.EventsV1()})
			defer broadcaster.Shutdown()
			require.NoError(t, broadcaster.StartRecordingToSinkWithContext(ctx))
			sched, err := kubescheduler.New(ctx, client, factory, nil, func(name string) events.EventRecorderLogger {
				return newGangEventRecorder(broadcaster.NewRecorder(scheme.Scheme, name),
					factory.Scheduling().V1beta1().PodGroups().Lister(), scheduling.SchemeGroupVersion.String())
			})
			require.NoError(t, err)
			defer sched.Profiles.Close()
			defer sched.SchedulingQueue.Close()
			if sched.APIDispatcher != nil {
				sched.APIDispatcher.Run(klog.Background())
				defer sched.APIDispatcher.Close()
			}
			factory.Start(ctx.Done())
			defer func() {
				cancel()
				factory.Shutdown()
			}()
			require.NoError(t, sched.WaitForHandlersSync(ctx))

			// Whichever member the scheduler evaluates first cannot fit. The other
			// two inherit the gang failure without going through the CPU filter.
			for _, name := range []string{"a", "b", "c"} {
				pod := st.MakePod().Namespace(group.Namespace).Name(name).UID(name).
					SchedulerName(corev1.DefaultSchedulerName).PodGroupName(group.Name).
					Req(map[corev1.ResourceName]string{corev1.ResourceCPU: "2"}).Obj()
				_, err := client.CoreV1().Pods(group.Namespace).Create(ctx, pod, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			require.Eventually(t, func() bool {
				return len(sched.SchedulingQueue.PodsInActiveQ()) == 3
			}, 5*time.Second, 10*time.Millisecond)
			sched.ScheduleOne(ctx)

			require.EventuallyWithT(t, func(check *assert.CollectT) {
				list, err := client.EventsV1().Events(group.Namespace).List(ctx, metav1.ListOptions{})
				require.NoError(check, err)
				require.Len(check, list.Items, 2)
				targets := make([]string, 0, len(list.Items))
				for _, event := range list.Items {
					require.Equal(check, "FailedScheduling", event.Reason)
					targets = append(targets, event.Regarding.Kind)
					switch event.Regarding.Kind {
					case "Pod":
						require.Contains(check, event.Note, "Insufficient cpu")
						require.Nil(check, event.Series)
					case "PodGroup":
						require.Equal(check, group.UID, event.Regarding.UID)
						require.Equal(check, "A gang scheduling requirement blocked pods in this group.", event.Note)
						require.NotNil(check, event.Series)
						require.EqualValues(check, 2, event.Series.Count)
					}
				}
				require.ElementsMatch(check, []string{"Pod", "PodGroup"}, targets)
			}, 5*time.Second, 10*time.Millisecond)
		})
	}
}
