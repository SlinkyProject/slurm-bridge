// SPDX-FileCopyrightText: Copyright 2014 The Kubernetes Authors.
// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

// Package scheduler integrates Kubernetes scheduling with controller-runtime.
package scheduler

import (
	"context"
	"fmt"
	"time"

	scheduling "k8s.io/api/scheduling/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/informers/internalinterfaces"
	schedulinginformers "k8s.io/client-go/informers/scheduling/v1beta1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/events"
	"k8s.io/klog/v2"
	fwk "k8s.io/kube-scheduler/framework"
	serverconfig "k8s.io/kubernetes/cmd/kube-scheduler/app/config"
	"k8s.io/kubernetes/cmd/kube-scheduler/app/options"
	"k8s.io/kubernetes/pkg/features"
	"k8s.io/kubernetes/pkg/scheduler"
	schedulerconfig "k8s.io/kubernetes/pkg/scheduler/apis/config"
	"k8s.io/kubernetes/pkg/scheduler/framework"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins"
	"k8s.io/kubernetes/pkg/scheduler/framework/runtime"

	"github.com/SlinkyProject/slurm-bridge/internal/scheduler/plugins/slurmbridge"
	"github.com/SlinkyProject/slurm-bridge/internal/scheduler/workloadclient"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/workloadtrace"
)

// setup constructs the scheduler and its version-aware PodGroup client from validated options.
// It follows kube-scheduler v1.37.1 and must be checked when updating Kubernetes.
func (r *Runnable) setup(ctx context.Context) (*serverconfig.CompletedConfig, *scheduler.Scheduler, error) {
	opts := r.opts
	c, err := opts.Config(ctx)
	if err != nil {
		return nil, nil, err
	}
	if utilfeature.DefaultFeatureGate.Enabled(features.GenericWorkload) {
		c.Client, err = workloadclient.New(c.KubeConfig, c.Client)
		if err != nil {
			return nil, nil, fmt.Errorf("configure scheduler PodGroup client: %w", err)
		}
		// Register the adapted PodGroup informer before scheduler construction.
		// Keep the existing factory and Pod informer, which already owns its
		// metrics identity and scheduler-specific filtering and transforms.
		c.InformerFactory.InformerFor(&scheduling.PodGroup{}, func(_ kubernetes.Interface, resyncPeriod time.Duration) cache.SharedIndexInformer {
			return schedulinginformers.NewPodGroupInformerWithOptions(c.Client, metav1.NamespaceAll, internalinterfaces.InformerOptions{
				ResyncPeriod: resyncPeriod,
				Indexers:     cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc},
				InformerName: opts.InformerName,
			})
		})
	}
	cc := c.Complete()
	registry := make(runtime.Registry)
	for _, option := range r.registryOptions {
		if err := option(registry); err != nil {
			return nil, nil, err
		}
	}
	var eligibilityBridge *slurmbridge.SlurmBridge
	if factory := registry[slurmbridge.Name]; factory != nil && r.eligibility != nil {
		registry[slurmbridge.Name] = func(ctx context.Context, obj apiruntime.Object, handle fwk.Handle) (fwk.Plugin, error) {
			plugin, err := factory(ctx, obj, handle)
			if err == nil && handle.(framework.Framework).ProfileName() == r.eligibility.SchedulerName() {
				bridge, ok := plugin.(*slurmbridge.SlurmBridge)
				if !ok {
					return nil, fmt.Errorf("unexpected SlurmBridge plugin type %T", plugin)
				}
				eligibilityBridge = bridge
			}
			return plugin, err
		}
	}
	var completedProfiles []schedulerconfig.KubeSchedulerProfile
	sched, err := scheduler.New(ctx, cc.Client, cc.InformerFactory, cc.DynInformerFactory,
		func(name string) events.EventRecorderLogger {
			recorder := cc.EventBroadcaster.NewRecorder(name)
			if utilfeature.DefaultFeatureGate.Enabled(features.GenericWorkload) {
				return newGangEventRecorder(recorder, cc.InformerFactory.Scheduling().V1beta1().PodGroups().Lister(), workloadclient.PodGroupAPIVersion(cc.Client))
			}
			return recorder
		},
		scheduler.WithComponentConfigVersion(cc.ComponentConfig.APIVersion),
		scheduler.WithKubeConfig(cc.KubeConfig),
		scheduler.WithProfiles(cc.ComponentConfig.Profiles...),
		scheduler.WithPercentageOfNodesToScore(cc.ComponentConfig.PercentageOfNodesToScore),
		scheduler.WithFrameworkOutOfTreeRegistry(registry),
		scheduler.WithPodMaxBackoffSeconds(cc.ComponentConfig.PodMaxBackoffSeconds),
		scheduler.WithPodInitialBackoffSeconds(cc.ComponentConfig.PodInitialBackoffSeconds),
		scheduler.WithPodMaxInUnschedulablePodsDuration(cc.PodMaxInUnschedulablePodsDuration),
		scheduler.WithExtenders(cc.ComponentConfig.Extenders...),
		scheduler.WithParallelism(cc.ComponentConfig.Parallelism),
		scheduler.WithBuildFrameworkCapturer(func(profile schedulerconfig.KubeSchedulerProfile) {
			completedProfiles = append(completedProfiles, profile)
		}),
	)
	if err != nil {
		return nil, nil, err
	}
	if eligibilityBridge != nil {
		filters := plugins.NewInTreeRegistry()
		if err := filters.Merge(registry); err != nil {
			return nil, nil, err
		}
		for _, profile := range completedProfiles {
			if profile.SchedulerName != r.eligibility.SchedulerName() {
				continue
			}
			evaluator, err := eligibilityBridge.DelegatePendingAllocations(ctx, profile, filters, sched.Profiles[profile.SchedulerName])
			if err != nil {
				return nil, nil, fmt.Errorf("initialize controller eligibility: %w", err)
			}
			r.enableEligibility = func() { r.eligibility.Enable(evaluator.Evaluate, eligibilityBridge.UpdatePendingAllocation) }
		}
	}
	if err := options.LogOrWriteConfig(klog.FromContext(ctx), opts.WriteConfigTo, &cc.ComponentConfig, completedProfiles); err != nil {
		return nil, nil, err
	}
	// Trace the actual queue handoff, before any framework scheduling work.
	next := sched.NextEntity
	sched.NextEntity = func(logger klog.Logger) (framework.QueuedEntityInfo, error) {
		entity, err := next(logger)
		if err == nil && entity != nil {
			entity.ForEachPodInfo(func(info *framework.QueuedPodInfo) bool {
				workloadtrace.Emit(info.Pod, "queue-pop")
				return true
			})
		}
		return entity, err
	}
	return &cc, sched, nil
}
