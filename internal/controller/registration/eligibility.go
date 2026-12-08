// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registration

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjob"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjobir"
)

const eligibilityRefresh = 10 * time.Second

// EligibilityReconciler refreshes node exclusions and releases pending allocations.
// Registration supplies the same workload membership and Slurm indexes used at submission.
type EligibilityReconciler struct {
	registration  *Reconciler
	ready         chan struct{}
	evaluate      func(context.Context, *slurmjobir.SlurmJobIR) (bool, error)
	updatePending func(context.Context, slurmjob.Allocation) error
}

func NewEligibilityReconciler(registration *Reconciler) *EligibilityReconciler {
	return &EligibilityReconciler{registration: registration, ready: make(chan struct{})}
}

// Enable is called once the matching scheduler profile and its informers are ready.
func (r *EligibilityReconciler) Enable(evaluate func(context.Context, *slurmjobir.SlurmJobIR) (bool, error), updatePending func(context.Context, slurmjob.Allocation) error) {
	r.evaluate, r.updatePending = evaluate, updatePending
	close(r.ready)
}

func (r *EligibilityReconciler) SetupWithManager(mgr manager.Manager) error {
	return builder.TypedControllerManagedBy[Request](mgr).
		Named("slurm-eligibility").
		WatchesRawSource(source.TypedFunc[Request](r.watchPendingAllocations)).
		WithOptions(controller.TypedOptions[Request]{
			MaxConcurrentReconciles: eligibilityWorkers,
			ReconciliationTimeout:   time.Minute,
			RateLimiter:             workqueue.NewTypedItemExponentialFailureRateLimiter[Request](time.Second, time.Minute),
		}).Complete(r)
}

// The manager starts the queue on election. The scheduler independently signals
// filter readiness. Registration can publish work once both have happened.
func (r *EligibilityReconciler) watchPendingAllocations(ctx context.Context, queue workqueue.TypedRateLimitingInterface[Request]) error {
	go func() {
		select {
		case <-r.ready:
			r.registration.eligibilityQueue.Store(queue)
		case <-ctx.Done():
		}
	}()
	return nil
}

func (r *EligibilityReconciler) SchedulerName() string { return r.registration.schedulerName }

func (r *EligibilityReconciler) Reconcile(ctx context.Context, key Request) (reconcile.Result, error) {
	registration := r.registration
	refresh := reconcile.Result{RequeueAfter: eligibilityRefresh}
	ns := &corev1.Namespace{}
	if err := registration.Get(ctx, client.ObjectKey{Name: key.Namespace}, ns); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if ns.DeletionTimestamp != nil {
		return reconcile.Result{}, nil
	}
	pods, identity, err := registration.members(ctx, key)
	if err != nil {
		if apierrors.IsNotFound(err) || errors.Is(err, slurmjobir.ErrorPodGroupNoPods) {
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, err
	}
	if len(pods) == 0 {
		return reconcile.Result{}, nil
	}
	jobs, err := slurmjob.IndexedAllocation(ctx, registration.informer, identity)
	if err != nil {
		return reconcile.Result{}, err
	}
	if !slices.ContainsFunc(jobs, func(job slurmjob.RegisteredJob) bool { return job.Pending && !job.Finished }) {
		return reconcile.Result{}, nil
	}
	for _, job := range jobs {
		if !job.Pending && !job.Finished {
			return reconcile.Result{}, nil
		}
	}
	allocation, err := registration.translateEligibility(ctx, &pods[0], jobs)
	if errors.Is(err, slurmjob.ErrAllocationMissing) {
		return refresh, nil
	}
	if err != nil {
		return reconcile.Result{}, err
	}
	ir := allocation.IR
	if allocationKey(&pods[0], ir.RootPOM) != key {
		return reconcile.Result{}, nil
	}
	for _, component := range ir.Components {
		for i := range component.Pods.Items {
			if !registration.eligible(&component.Pods.Items[i]) {
				return reconcile.Result{}, nil
			}
		}
	}
	ready, err := r.evaluate(ctx, ir)
	if err != nil {
		return reconcile.Result{}, err
	}
	if !ready {
		return refresh, nil
	}
	// Do not publish a result for deleted/replaced members, changed requirements,
	// or an owner whose submission settings changed during the filter pass.
	current := &corev1.Pod{}
	if err := registration.Get(ctx, client.ObjectKeyFromObject(&pods[0]), current); err != nil {
		if apierrors.IsNotFound(err) {
			return refresh, nil
		}
		return reconcile.Result{}, err
	}
	if current.UID != pods[0].UID || !registration.eligible(current) {
		return refresh, nil
	}
	fresh, err := registration.translateEligibility(ctx, current, jobs)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return refresh, nil
		}
		return reconcile.Result{}, err
	}
	if !sameEligibilityInputs(ir, fresh.IR) {
		return refresh, nil
	}
	if err := registration.Get(ctx, client.ObjectKey{Name: key.Namespace}, ns); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if ns.DeletionTimestamp != nil {
		return reconcile.Result{}, nil
	}
	if err := r.updatePending(ctx, allocation); err != nil {
		return reconcile.Result{}, err
	}
	return refresh, nil
}

// Select the submitted batch before deriving resource requests and node exclusions.
func (r *Reconciler) translateEligibility(ctx context.Context, pod *corev1.Pod, jobs []slurmjob.RegisteredJob) (slurmjob.Allocation, error) {
	var allocation slurmjob.Allocation
	ir, err := slurmjobir.TranslateToSlurmJobIR(r.cachedMembers(), r.registry, r.workloadAPI, ctx, pod,
		slurmjobir.WithResourceSlices(slurmjobir.CachedResourceSlices(ctx, r.Client)),
		slurmjobir.WithNUMASpans(r.numaCache),
		slurmjobir.WithAllocation(func(ir *slurmjobir.SlurmJobIR) (*slurmjobir.SlurmJobIR, error) {
			var err error
			allocation, err = slurmjob.SelectAllocation(ir, jobs)
			return allocation.IR, err
		}))
	allocation.IR = ir
	return allocation, err
}

func sameEligibilityInputs(a, b *slurmjobir.SlurmJobIR) bool {
	if a.RootPOM.UID != b.RootPOM.UID || a.RootPOM.DeletionTimestamp != nil || b.RootPOM.DeletionTimestamp != nil ||
		!reflect.DeepEqual(a.RootPOM.Annotations, b.RootPOM.Annotations) || len(a.Components) != len(b.Components) {
		return false
	}
	for i := range a.Components {
		x, y := a.Components[i], b.Components[i]
		x.JobInfo.ExcNodes, y.JobInfo.ExcNodes = nil, nil
		if !reflect.DeepEqual(x.JobInfo, y.JobInfo) || len(x.Pods.Items) != len(y.Pods.Items) {
			return false
		}
		byUID := make(map[types.UID]*corev1.Pod, len(y.Pods.Items))
		for j := range y.Pods.Items {
			p := &y.Pods.Items[j]
			byUID[p.UID] = p
		}
		for _, p := range x.Pods.Items {
			q := byUID[p.UID]
			if q == nil || q.DeletionTimestamp != nil || p.DeletionTimestamp != nil ||
				!reflect.DeepEqual(p.Spec, q.Spec) || !reflect.DeepEqual(p.Labels, q.Labels) || !reflect.DeepEqual(p.Annotations, q.Annotations) {
				return false
			}
		}
	}
	return true
}
