// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registration

import (
	"context"
	"testing"
	"testing/synctest"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	slurmfake "github.com/SlinkyProject/slurm-client/pkg/client/fake"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjob"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjobir"
)

type controllerEligibilityFake struct {
	evaluate        func()
	checks, applies int
}

func (e *controllerEligibilityFake) Evaluate(context.Context, *slurmjobir.SlurmJobIR) (bool, error) {
	e.checks++
	if e.evaluate != nil {
		e.evaluate()
	}
	return true, nil
}
func (e *controllerEligibilityFake) UpdatePendingAllocation(context.Context, slurmjob.Allocation) error {
	e.applies++
	return nil
}

func TestEligibilityQueueWaitsForScheduler(t *testing.T) {
	for _, tc := range []string{"scheduler-first", "controller-first", "shutdown-before-ready"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				registration := &Reconciler{}
				r := NewEligibilityReconciler(registration)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[Request]())
				defer queue.ShutDown()
				evaluator := &controllerEligibilityFake{}
				if tc == "scheduler-first" {
					r.Enable(evaluator.Evaluate, evaluator.UpdatePendingAllocation)
				}
				if err := r.watchPendingAllocations(ctx, queue); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if tc != "scheduler-first" {
					if registration.eligibilityQueue.Load() != nil {
						t.Fatal("published queue before filters were ready")
					}
					if tc == "shutdown-before-ready" {
						cancel()
						synctest.Wait()
					}
					r.Enable(evaluator.Evaluate, evaluator.UpdatePendingAllocation)
					synctest.Wait()
				}
				got := registration.eligibilityQueue.Load()
				if tc == "shutdown-before-ready" {
					if got != nil {
						t.Fatal("published queue after shutdown")
					}
				} else if got != queue {
					t.Fatal("registration did not receive the eligibility controller's queue")
				}
			})
		})
	}
}

func TestEligibilityControllerRefreshAndStaleInputs(t *testing.T) {
	for _, scenario := range []string{"pending-refresh", "member-deleted", "owner-changed", "namespace-deleting", "running"} {
		t.Run(scenario, func(t *testing.T) {
			f := newLifecycleFixture(t)
			ctx := t.Context()
			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns", Finalizers: []string{"test"}}}
			if err := f.kube.Create(ctx, ns); err != nil {
				t.Fatal(err)
			}
			f.pod.Status.Phase = corev1.PodPending
			if err := f.kube.Status().Update(ctx, f.pod); err != nil {
				t.Fatal(err)
			}
			f.job.JobState = ptr.To([]api.V0044JobInfoJobState{api.V0044JobInfoJobStatePENDING})
			if scenario == "running" {
				f.job.JobState = ptr.To([]api.V0044JobInfoJobState{api.V0044JobInfoJobStateRUNNING})
			}
			cached := slurmfake.NewFakeClient(f.job)
			f.r.informer = cached.GetInformer(api.ObjectTypeV0044JobInfo)
			if _, err := slurmjob.NewPodIndex(cached, f.r.informer); err != nil {
				t.Fatal(err)
			}
			evaluator := &controllerEligibilityFake{}
			switch scenario {
			case "member-deleted":
				evaluator.evaluate = func() {
					if err := f.kube.Delete(ctx, f.pod); err != nil {
						t.Fatal(err)
					}
				}
			case "owner-changed":
				evaluator.evaluate = func() {
					group := f.group.DeepCopyObject().(*slurmjobir.PodGroup)
					if err := f.kube.Get(ctx, client.ObjectKeyFromObject(group), group); err != nil {
						t.Fatal(err)
					}
					group.Annotations = map[string]string{"changed": "yes"}
					if err := f.kube.Update(ctx, group); err != nil {
						t.Fatal(err)
					}
				}
			case "namespace-deleting":
				if err := f.kube.Delete(ctx, ns); err != nil {
					t.Fatal(err)
				}
			}
			controller := NewEligibilityReconciler(f.r)
			controller.Enable(evaluator.Evaluate, evaluator.UpdatePendingAllocation)
			result, err := controller.Reconcile(ctx, objectRequest(f.group))
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "pending-refresh" {
				if result.RequeueAfter != eligibilityRefresh || evaluator.applies != 1 {
					t.Fatalf("requeue=%v applies=%d checks=%d", result.RequeueAfter, evaluator.applies, evaluator.checks)
				}
				if _, err := controller.Reconcile(ctx, objectRequest(f.group)); err != nil {
					t.Fatal(err)
				}
				if evaluator.applies != 2 {
					t.Fatal("pending eligibility was not refreshed")
				}
			} else if evaluator.applies != 0 {
				t.Fatal("applied stale or inactive eligibility")
			}
		})
	}
}
