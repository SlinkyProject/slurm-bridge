// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package slurmbridge

import (
	"context"
	"fmt"
	"slices"
	"sync"

	corev1 "k8s.io/api/core/v1"
	schedulingv1alpha3 "k8s.io/api/scheduling/v1alpha3"
	schedulingv1beta1 "k8s.io/api/scheduling/v1beta1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/tools/cache"
	resourcehelper "k8s.io/component-helpers/resource"
	"k8s.io/klog/v2"
	fwk "k8s.io/kube-scheduler/framework"
	"k8s.io/kubernetes/pkg/features"
	schedulerconfig "k8s.io/kubernetes/pkg/scheduler/apis/config"
	schedcache "k8s.io/kubernetes/pkg/scheduler/backend/cache"
	"k8s.io/kubernetes/pkg/scheduler/framework"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/names"
	frameworkruntime "k8s.io/kubernetes/pkg/scheduler/framework/runtime"
	schedulerutil "k8s.io/kubernetes/pkg/scheduler/util"
	"k8s.io/utils/lru"
	"k8s.io/utils/ptr"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjobir"
)

// Each entry stores the latest filter result for one Pod UID and node name.
const maxCachedFilterPairs = 64 * 1024

// EligibilityEvaluator runs the configured filters for pending allocations. Its framework,
// plugin instances and incrementally updated snapshot never participate in the
// binding scheduler's cycles. Informer objects are read-only in both frameworks.
type EligibilityEvaluator struct {
	mu          sync.Mutex
	bridge      *SlurmBridge
	framework   framework.Framework
	cache       schedcache.Cache
	snapshot    *schedcache.Snapshot
	synced      []cache.InformerSynced
	podIndex    cache.Indexer
	filterCache *lru.Cache
	filters     []schedulerconfig.Plugin
}

// DelegatePendingAllocations gives the eligibility controller ownership of pending allocations for this profile.
func (sb *SlurmBridge) DelegatePendingAllocations(ctx context.Context, profile schedulerconfig.KubeSchedulerProfile, registry frameworkruntime.Registry, binding framework.Framework) (*EligibilityEvaluator, error) {
	profile = *profile.DeepCopy()
	if len(binding.Extenders()) != 0 {
		return nil, fmt.Errorf("controller eligibility does not support scheduler extenders")
	}
	e := &EligibilityEvaluator{snapshot: schedcache.NewEmptySnapshot()}
	e.cache = schedcache.New(ctx, nil, utilfeature.DefaultFeatureGate.Enabled(features.GenericWorkload), utilfeature.DefaultFeatureGate.Enabled(features.CompositePodGroup))
	e.bridge = &SlurmBridge{Client: sb.Client, translation: sb.translationClient(), schedulerName: sb.schedulerName,
		slurmControl: sb.slurmControl, draRegistry: sb.draRegistry, workloadAPI: sb.workloadAPI, resourceSlices: sb.resourceSlices}
	// Reuse the resolved filter configuration and arguments, not the running
	// plugin instances. Queue sort/bind satisfy framework construction only.
	configured := binding.ListPlugins()
	profile.SchedulerName += "-eligibility"
	profile.Plugins = &schedulerconfig.Plugins{
		QueueSort: schedulerconfig.PluginSet{Enabled: []schedulerconfig.Plugin{{Name: names.PrioritySort}}},
		Bind:      schedulerconfig.PluginSet{Enabled: []schedulerconfig.Plugin{{Name: names.DefaultBinder}}},
		PreFilter: configured.PreFilter, Filter: configured.Filter,
	}
	profile.Plugins.PreFilter.Enabled = slices.DeleteFunc(slices.Clone(configured.PreFilter.Enabled), func(p schedulerconfig.Plugin) bool { return p.Name == Name })
	profile.Plugins.Filter.Enabled = slices.DeleteFunc(slices.Clone(configured.Filter.Enabled), func(p schedulerconfig.Plugin) bool { return p.Name == Name })
	e.filters = profile.Plugins.Filter.Enabled
	e.filterCache = lru.New(maxCachedFilterPairs)
	var err error
	e.framework, err = frameworkruntime.NewFramework(ctx, registry, &profile,
		frameworkruntime.WithClientSet(binding.ClientSet()), frameworkruntime.WithKubeConfig(binding.KubeConfig()),
		frameworkruntime.WithInformerFactory(binding.SharedInformerFactory()),
		frameworkruntime.WithSharedDRAManager(binding.SharedDRAManager()), frameworkruntime.WithSharedCSIManager(binding.SharedCSIManager()),
		frameworkruntime.WithPodActivator(binding), frameworkruntime.WithPodNominator(binding),
		frameworkruntime.WithPodGroupManager(binding.PodGroupManager()),
		frameworkruntime.WithEventRecorder(binding.EventRecorder()), frameworkruntime.WithSnapshotSharedLister(e.snapshot),
		frameworkruntime.WithMutableSnapshotLister(e.snapshot))
	if err != nil {
		return nil, err
	}
	e.bridge.handle = e.framework
	if err := e.watch(ctx, binding); err != nil {
		_ = e.framework.Close()
		return nil, err
	}
	go func() {
		<-ctx.Done()
		e.mu.Lock()
		defer e.mu.Unlock()
		_ = e.framework.Close()
		e.framework = nil
	}()
	sb.controllerEligibility = true
	return e, nil
}

func (e *EligibilityEvaluator) watch(ctx context.Context, binding framework.Framework) error {
	logger := klog.FromContext(ctx)
	factory := binding.SharedInformerFactory()
	add := func(informer cache.SharedIndexInformer, handlers cache.ResourceEventHandlerFuncs) error {
		h, err := informer.AddEventHandler(handlers)
		if err == nil {
			e.synced = append(e.synced, h.HasSynced)
		}
		return err
	}
	deleted := func(obj any) any {
		if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
			return tombstone.Obj
		}
		return obj
	}
	if err := add(factory.Core().V1().Nodes().Informer(), cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) { e.cache.AddNode(logger, obj.(*corev1.Node)) },
		UpdateFunc: func(a, b any) {
			e.cache.UpdateNode(logger, a.(*corev1.Node), b.(*corev1.Node))
		},
		DeleteFunc: func(obj any) {
			if n, ok := deleted(obj).(*corev1.Node); ok {
				_ = e.cache.RemoveNode(logger, n)
			}
		},
	}); err != nil {
		return err
	}
	podInformer := factory.Core().V1().Pods().Informer()
	e.podIndex = podInformer.GetIndexer()
	if _, exists := e.podIndex.GetIndexers()[eligibilityNominatedNodeIndex]; !exists {
		if err := podInformer.AddIndexers(cache.Indexers{eligibilityNominatedNodeIndex: nominatedNodeKeys}); err != nil {
			return err
		}
	}
	if err := add(podInformer, cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			p := obj.(*corev1.Pod)
			e.cache.AddPodGroupMember(p)
			if p.Spec.NodeName != "" {
				if err := e.cache.AddPod(logger, p); err != nil {
					logger.Error(err, "Cache eligibility occupant")
				}
			}
		},
		UpdateFunc: func(a, b any) {
			old, current := a.(*corev1.Pod), b.(*corev1.Pod)
			e.cache.UpdatePodGroupMember(logger, old, current)
			var err error
			switch {
			case old.Spec.NodeName != "" && current.Spec.NodeName != "":
				err = e.cache.UpdatePod(logger, old, current)
			case old.Spec.NodeName != "":
				err = e.cache.RemovePod(logger, old)
			case current.Spec.NodeName != "":
				err = e.cache.AddPod(logger, current)
			}
			if err != nil {
				logger.Error(err, "Update eligibility occupant")
			}
		},
		DeleteFunc: func(obj any) {
			if p, ok := deleted(obj).(*corev1.Pod); ok {
				e.cache.RemovePodGroupMember(p)
				if p.Spec.NodeName != "" {
					_ = e.cache.RemovePod(logger, p)
				}
			}
		},
	}); err != nil {
		return err
	}
	if utilfeature.DefaultFeatureGate.Enabled(features.GenericWorkload) {
		if err := add(factory.Scheduling().V1beta1().PodGroups().Informer(), cache.ResourceEventHandlerFuncs{
			AddFunc: func(obj any) { e.cache.AddPodGroup(obj.(*schedulingv1beta1.PodGroup)) },
			UpdateFunc: func(a, b any) {
				e.cache.UpdatePodGroup(logger, a.(*schedulingv1beta1.PodGroup), b.(*schedulingv1beta1.PodGroup))
			},
			DeleteFunc: func(obj any) {
				if pg, ok := deleted(obj).(*schedulingv1beta1.PodGroup); ok {
					e.cache.RemovePodGroup(logger, pg)
				}
			},
		}); err != nil {
			return err
		}
	}
	if utilfeature.DefaultFeatureGate.Enabled(features.CompositePodGroup) {
		return add(factory.Scheduling().V1alpha3().CompositePodGroups().Informer(), cache.ResourceEventHandlerFuncs{
			AddFunc: func(obj any) { e.cache.AddCompositePodGroup(logger, obj.(*schedulingv1alpha3.CompositePodGroup)) },
			UpdateFunc: func(a, b any) {
				e.cache.UpdateCompositePodGroup(logger, a.(*schedulingv1alpha3.CompositePodGroup), b.(*schedulingv1alpha3.CompositePodGroup))
			},
			DeleteFunc: func(obj any) {
				if pg, ok := deleted(obj).(*schedulingv1alpha3.CompositePodGroup); ok {
					e.cache.RemoveCompositePodGroup(logger, pg)
				}
			},
		})
	}
	return nil
}

func eligibilityResult(status *fwk.Status) (bool, error) {
	if status.IsSuccess() {
		return true, nil
	}
	if status.IsRejected() {
		return false, nil
	}
	return false, status.AsError()
}

func (e *EligibilityEvaluator) Evaluate(ctx context.Context, ir *slurmjobir.SlurmJobIR) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// The scheduler may shut down before the manager stops reconciliation.
	if e.framework == nil {
		return false, nil
	}
	for _, synced := range e.synced {
		if !synced() {
			return false, nil
		}
	}
	if err := ir.Validate(); err != nil {
		return false, err
	}
	if err := e.cache.UpdateSnapshot(klog.FromContext(ctx), e.snapshot); err != nil {
		return false, err
	}
	// Eligibility is advisory. Only nodes with published nominations need the
	// binding queue's nominator here. Binding rechecks all nominations.
	nominated := sets.New(e.podIndex.ListIndexFuncValues(eligibilityNominatedNodeIndex)...)
	for i := range ir.Components {
		component := &ir.Components[i]
		for _, pod := range component.Pods.Items {
			if pod.DeletionTimestamp != nil || pod.Spec.NodeName != "" || len(pod.Spec.ResourceClaims) != 0 || len(pod.Spec.SchedulingGates) != 0 {
				return false, nil
			}
		}
		if err := e.bridge.validateDeviceClassRequestsForPods(ctx, component.Pods.Items, ptr.Deref(component.JobInfo.Exclusive, true)); err != nil {
			return false, err
		}
		pod := &component.Pods.Items[0]
		if status := slurmjobir.PreFilter(e.bridge.translationClient(), e.bridge.registry(), e.framework, e.bridge.workloadAPI, ctx, pod, ir); !status.IsSuccess() {
			return eligibilityResult(status)
		}
		state := framework.NewCycleState()
		result, status, _ := e.framework.RunPreFilterPlugins(ctx, state, pod)
		if !status.IsSuccess() {
			return eligibilityResult(status)
		}
		nodes, err := e.snapshot.NodeInfos().List()
		if err != nil {
			return false, err
		}
		cacheable := e.canCacheFilters(state, pod)
		var extended []corev1.ResourceName
		if cacheable && utilfeature.DefaultFeatureGate.Enabled(features.DRAExtendedResource) {
			for name := range resourcehelper.PodRequests(pod, resourcehelper.PodResourcesOptions{}) {
				if schedulerutil.IsDRAExtendedResourceName(name) {
					extended = append(extended, name)
				}
			}
		}
		statuses := framework.NewDefaultNodeToStatus()
		for _, node := range nodes {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if result != nil && !result.AllNodes() && !result.NodeNames.Has(node.Node().Name) {
				statuses.Set(node.Node().Name, fwk.NewStatus(fwk.UnschedulableAndUnresolvable, "excluded by PreFilter"))
				continue
			}
			status := e.filterNode(ctx, state, pod, node, nominated, cacheable, extended)
			if status.IsError() {
				return false, status.AsError()
			}
			statuses.Set(node.Node().Name, status)
		}
		s := &stateData{slurmJobIR: ir}
		if status := e.bridge.populateComponentWithFeasibleNodes(ctx, state, s, pod, statuses); !status.IsSuccess() {
			return eligibilityResult(status)
		}
	}
	return true, nil
}

func (e *EligibilityEvaluator) filterNode(ctx context.Context, state fwk.CycleState, pod *corev1.Pod, node fwk.NodeInfo, nominated sets.Set[string], cacheable bool, extended []corev1.ResourceName) *fwk.Status {
	name := node.Node().Name
	if nominated.Has(name) {
		return e.framework.RunFilterPluginsWithNominatedPods(ctx, state, pod, node)
	}
	// A missing device-plugin resource can be supplied by a dynamic DeviceClass mapping.
	if !cacheable || slices.ContainsFunc(extended, func(r corev1.ResourceName) bool {
		return node.GetAllocatable().GetScalarResources()[r] == 0
	}) {
		return e.framework.RunFilterPlugins(ctx, state, pod, node)
	}
	key := nodeFilterKey{podUID: pod.UID, nodeName: name}
	if value, found := e.filterCache.Get(key); found {
		prev := value.(nodeFilterResult)
		if prev.podVersion == pod.ResourceVersion && prev.generation == node.GetGeneration() {
			return prev.status
		}
	}
	status := e.framework.RunFilterPlugins(ctx, state, pod, node)
	if !status.IsError() {
		e.filterCache.Add(key, nodeFilterResult{podVersion: pod.ResourceVersion, generation: node.GetGeneration(), status: status})
	}
	return status
}

const eligibilityNominatedNodeIndex = "slurm-eligibility-nominated-node"

func nominatedNodeKeys(obj any) ([]string, error) {
	pod := obj.(*corev1.Pod)
	if pod.Spec.NodeName == "" && pod.Status.NominatedNodeName != "" {
		return []string{pod.Status.NominatedNodeName}, nil
	}
	return nil, nil
}

type nodeFilterKey struct {
	podUID   types.UID
	nodeName string
}

type nodeFilterResult struct {
	podVersion string
	generation int64
	status     *fwk.Status
}

// Reuse only filters whose inputs are captured by the Pod version and NodeInfo
// generation. PreFilter, Slurm partition membership and allocation checks run
// on every pass. Plugins with storage or cluster-wide dependencies run fresh.
func (e *EligibilityEvaluator) canCacheFilters(state fwk.CycleState, pod *corev1.Pod) bool {
	if e.filterCache == nil || pod.UID == "" || pod.ResourceVersion == "" {
		return false
	}
	for _, plugin := range e.filters {
		switch plugin.Name {
		case names.NodeUnschedulable, names.NodeName, names.NodeAffinity, names.TaintToleration, names.NodePorts, names.NodeResourcesFit:
		default:
			if !state.GetSkipFilterPlugins().Has(plugin.Name) {
				return false
			}
		}
	}
	return true
}
