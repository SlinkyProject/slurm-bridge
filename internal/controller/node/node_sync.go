// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package node

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"k8s.io/kubernetes/pkg/util/taints"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	nodeutils "github.com/SlinkyProject/slurm-bridge/internal/controller/node/utils"
	"github.com/SlinkyProject/slurm-bridge/internal/dra"
	"github.com/SlinkyProject/slurm-bridge/internal/nodeinfo"
	"github.com/SlinkyProject/slurm-bridge/internal/utils"
	"github.com/SlinkyProject/slurm-bridge/internal/wellknown"
)

const eventReasonOverlappingDRADeviceProfiles = "OverlappingDRADeviceProfiles"

func (r *NodeReconciler) Sync(ctx context.Context, req reconcile.Request) error {
	var errs []error

	skipUndrain, registrationErr := r.syncNodeRegistration(ctx, req)
	if registrationErr != nil {
		errs = append(errs, registrationErr)
	}

	if err := r.syncTaint(ctx, req); err != nil {
		errs = append(errs, err)
	}

	if err := r.syncState(ctx, req, registrationErr == nil && !skipUndrain); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// syncTaint will handle applying and removing the slurm-bridge taint on nodes.
// - If the k8s node overlaps with a slurm node, apply the taint.
// - Otherwise, remove the taint.
func (r *NodeReconciler) syncTaint(ctx context.Context, req reconcile.Request) error {
	logger := log.FromContext(ctx)

	node := &corev1.Node{}
	if err := r.Get(ctx, req.NamespacedName, node); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	exists, err := r.slurmControl.NodeExists(ctx, node)
	if err != nil {
		return err
	}
	if exists {
		// Requeue until no longer a bridged node
		durationStore.Push(node.Name, 30*time.Second)

		// Taint bridged Kubernetes nodes
		logger.V(1).Info("add taint to bridged node", "node", klog.KObj(node))
		return r.taintNode(ctx, node)
	} else {
		// Untaint unbridged Kubernetes nodes
		logger.V(1).Info("remove taint from non-bridged node", "node", klog.KObj(node))
		return r.untaintNode(ctx, node)
	}
}

func (r *NodeReconciler) taintNode(ctx context.Context, node *corev1.Node) error {
	logger := log.FromContext(ctx)

	name, ok, err := nodeutils.GetNodeNameForSlurmName(ctx, r.Client, nodeutils.GetSlurmNodeName(node))
	if err != nil {
		logger.Error(err, "failed to resolve node for Slurm name", "node", klog.KObj(node))
		return err
	}
	if !ok {
		name = node.GetName()
	}

	// Fetch Node
	current := &corev1.Node{}
	key := types.NamespacedName{
		Name: name,
	}
	if err := r.Get(ctx, key, current); err != nil {
		logger.Error(err, "failed to get node", "node", klog.KObj(node))
		return err
	}

	// Add Node Taint
	taint := utils.NewTaintNodeBridged(r.SchedulerName)
	toUpdate, changed, err := taints.AddOrUpdateTaint(current, taint)
	if err != nil {
		logger.Error(err, "failed to add or update taint", "node", klog.KObj(node), "taint", taint)
		return err
	}
	if !changed {
		return nil
	}
	logger.Info("Add taint to node", "node", klog.KObj(node))
	if err := r.Patch(ctx, toUpdate, client.StrategicMergeFrom(current, client.MergeFromWithOptimisticLock{})); err != nil {
		logger.Error(err, "failed to patch node", "node", klog.KObj(node))
		return err
	}
	return nil
}

func (r *NodeReconciler) untaintNode(ctx context.Context, node *corev1.Node) error {
	logger := log.FromContext(ctx)

	name, ok, err := nodeutils.GetNodeNameForSlurmName(ctx, r.Client, nodeutils.GetSlurmNodeName(node))
	if err != nil {
		logger.Error(err, "failed to resolve node for Slurm name", "node", klog.KObj(node))
		return err
	}
	if !ok {
		name = node.GetName()
	}

	// Fetch Node
	current := &corev1.Node{}
	key := types.NamespacedName{
		Name: name,
	}
	if err := r.Get(ctx, key, current); err != nil {
		logger.Error(err, "failed to get node", "node", klog.KObj(node))
		return err
	}

	// Delete Node Taint
	toUpdate := current.DeepCopy()
	taint := utils.NewTaintNodeBridged(r.SchedulerName)
	var changed bool
	toUpdate.Spec.Taints, changed = taints.DeleteTaint(toUpdate.Spec.Taints, taint)
	if !changed {
		return nil
	}
	logger.Info("Remove taint from node", "node", klog.KObj(node))
	if err := r.Patch(ctx, toUpdate, client.StrategicMergeFrom(current, client.MergeFromWithOptimisticLock{})); err != nil {
		logger.Error(err, "failed to patch node", "node", klog.KObj(node))
		return err
	}
	return nil
}

// syncState propagates Kubernetes cordons to Slurm. Undraining is allowed
// only after node registration succeeds and no longer owns the Slurm drain.
func (r *NodeReconciler) syncState(ctx context.Context, req reconcile.Request, allowUndrain bool) error {
	logger := log.FromContext(ctx)

	node := &corev1.Node{}
	if err := r.Get(ctx, req.NamespacedName, node); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	// `kubectl [cordon|drain] $NODE` will make nodes unschedulable.
	if node.Spec.Unschedulable {
		slurmNode := nodeutils.GetSlurmNodeName(node)
		// slurm-operator drains the Slurm nodes of its NodeSet pods on a cordoned Kubernetes
		// node itself, with the reason given on the Kubernetes node. It leaves drains that are
		// not its own alone, so draining such a node first would hide that reason.
		managedByNodeSet, err := r.slurmControl.IsNodeManagedByNodeSet(ctx, node)
		if err != nil {
			return err
		}
		if managedByNodeSet {
			logger.V(1).Info("not draining Slurm node, slurm-operator propagates the cordon",
				"node", klog.KObj(node), "slurmNode", slurmNode)
			return nil
		}
		reason := fmt.Sprintf("Corresponding Kubernetes node (%s) is unschedulable", klog.KObj(node))
		logger.V(1).Info("draining Slurm node, Kubernetes node is unschedulable",
			"node", klog.KObj(node), "slurmNode", slurmNode, "reason", reason)
		if err := r.slurmControl.MakeNodeDrain(ctx, node, reason); err != nil {
			return err
		}
	} else if allowUndrain {
		reason := fmt.Sprintf("Corresponding Kubernetes node (%s) is schedulable", klog.KObj(node))
		logger.V(1).Info("undraining Slurm node, Kubernetes node is schedulable",
			"node", klog.KObj(node))
		if err := r.slurmControl.MakeNodeUndrain(ctx, node, reason); err != nil {
			return err
		}
	}

	return nil
}

// syncNodeRegistration will handle registering and unregistering Kubernetes nodes in Slurm.
//   - If the k8s node has the LabelExternalNode label, register it in Slurm.
//   - If the k8s node does not have the label (or it was removed): drain the node in Slurm
//     first; only after the Slurm node has finished draining do we remove it from Slurm.
//   - If the unlabeled k8s node overlaps a non-external Slurm node, reconcile
//     the bridge-owned Extra inventory without changing the node's lifecycle.
//
// The returned bool tells syncState to skip undraining in this reconcile.
func (r *NodeReconciler) syncNodeRegistration(ctx context.Context, req reconcile.Request) (bool, error) {

	node := &corev1.Node{}
	if err := r.Get(ctx, req.NamespacedName, node); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}

	labels := node.GetLabels()
	if labels == nil {
		labels = make(map[string]string)
	}
	_, hasLabel := labels[wellknown.LabelExternalNode]

	if hasLabel {
		registrationOwnsDrain := false
		nodeInfo, draInventory, err := r.nodeRegistrationInventories(ctx, node)
		if err != nil {
			return false, r.recordNodeRegistrationError(ctx, node, err)
		}
		exists, err := r.slurmControl.NodeExists(ctx, node)
		if err != nil {
			return false, err
		}
		if exists {
			needsRecreate, err := r.slurmControl.NodeNeedsRecreate(ctx, node, nodeInfo, draInventory)
			if err != nil {
				return false, r.recordNodeRegistrationError(ctx, node, err)
			}
			if !needsRecreate && r.slurmControl.CanSkipNodeRegistration(ctx, node) {
				// A later cache read could see a new drain. Only live registration
				// can authorize releasing it, so skip undraining for this reconcile.
				return true, r.clearSlurmGRESCompatibilityCondition(ctx, node)
			}
			if needsRecreate {
				registrationOwnsDrain = true
				removed, err := r.removeNodeFromSlurmAfterDrain(ctx, req, node)
				if err != nil || !removed {
					return registrationOwnsDrain, err
				}
			}
		}
		if err := r.slurmControl.AddNode(ctx, node, nodeInfo, draInventory); err != nil {
			return registrationOwnsDrain, r.recordIncompatibleSlurmGRESError(ctx, node, err)
		}
		return registrationOwnsDrain, r.clearSlurmGRESCompatibilityCondition(ctx, node)
	} else {
		exists, err := r.slurmControl.NodeExists(ctx, node)
		if err != nil {
			return false, err
		}
		if !exists {
			return false, r.clearSlurmGRESCompatibilityCondition(ctx, node)
		}
		isExternal, err := r.slurmControl.IsNodeExternal(ctx, node)
		if err != nil {
			return false, err
		}
		if isExternal {
			if err := r.clearSlurmGRESCompatibilityCondition(ctx, node); err != nil {
				return true, err
			}
			_, err := r.removeNodeFromSlurmAfterDrain(ctx, req, node)
			return true, err
		}

		// Hybrid registration updates bridge metadata; slurmd owns the node lifecycle.
		nodeInfo, draInventory, err := r.nodeRegistrationInventories(ctx, node)
		if err != nil {
			disableErr := r.slurmControl.DisableNodeGRESCompatibility(ctx, node)
			return false, errors.Join(r.recordSlurmGRESCompatibilityError(ctx, node, err), disableErr)
		}
		if err := r.slurmControl.UpdateHybridNode(ctx, node, nodeInfo, draInventory); err != nil {
			return false, r.recordSlurmGRESCompatibilityError(ctx, node, err)
		}
		err = r.setSlurmGRESCompatibilityCondition(
			ctx,
			node,
			corev1.ConditionTrue,
			reasonSlurmGRESCompatible,
			"Slurm GRES and CPU configuration are compatible with the Kubernetes DRA inventory.",
		)
		return false, err
	}
}

// recordNodeRegistrationError revokes bridge eligibility for the node.
func (r *NodeReconciler) recordNodeRegistrationError(ctx context.Context, node *corev1.Node, registrationErr error) error {
	disableErr := r.slurmControl.DisableNodeGRESCompatibility(ctx, node)
	return errors.Join(r.recordSlurmGRESCompatibilityError(ctx, node, registrationErr), disableErr)
}

func (r *NodeReconciler) nodeRegistrationInventories(ctx context.Context, node *corev1.Node) (*nodeinfo.NodeInfo, []dra.GRESInventory, error) {
	resourceSlices, err := nodeutils.GetResourceSlicesForNode(ctx, r.Client, node.Name)
	if err != nil {
		return nil, nil, err
	}

	nodeInfo, err := nodeinfo.NewNodeInfoFromResourceSlices(node.Name, resourceSlices)
	if err != nil {
		return nil, nil, err
	}
	nodeInventory, err := dra.BuildNodeInventory(ctx, r.draRegistry, node, resourceSlices)
	if err != nil {
		var overlapErr *dra.OverlappingDeviceProfilesError
		if r.eventRecorder != nil && errors.As(err, &overlapErr) {
			r.eventRecorder.Event(node, corev1.EventTypeWarning, eventReasonOverlappingDRADeviceProfiles, overlapErr.Error())
		}
		return nil, nil, err
	}
	gresInventory, err := nodeInventory.GRES()
	if err != nil {
		return nil, nil, err
	}
	return nodeInfo, gresInventory, nil
}

// removeNodeFromSlurmAfterDrain reports whether removal completed. A node still
// draining is requeued without an error so the requested delay is preserved.
func (r *NodeReconciler) removeNodeFromSlurmAfterDrain(ctx context.Context, req reconcile.Request, node *corev1.Node) (bool, error) {
	logger := log.FromContext(ctx)

	slurmNodeName := nodeutils.GetSlurmNodeName(node)

	reason := fmt.Sprintf("slurm-bridge: removing external node %s", slurmNodeName)
	if err := r.slurmControl.MakeNodeDrain(ctx, node, reason); err != nil {
		return false, err
	}

	drained, err := r.slurmControl.IsNodeDrained(ctx, node)
	if err != nil {
		return false, err
	}
	if !drained {
		logger.V(2).Info("Slurm node is draining, waiting before removal",
			"node", klog.KObj(node), "slurmNode", slurmNodeName)
		durationStore.Push(req.String(), 30*time.Second)
		return false, nil
	}

	logger.Info("Slurm node drained, removing from Slurm",
		"node", klog.KObj(node), "slurmNode", slurmNodeName)
	if err := r.slurmControl.RemoveNode(ctx, node); err != nil {
		return false, err
	}
	return true, nil
}
