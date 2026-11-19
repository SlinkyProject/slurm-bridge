// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package node

import (
	"context"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/SlinkyProject/slurm-bridge/internal/controller/node/slurmcontrol"
	"github.com/SlinkyProject/slurm-bridge/internal/wellknown"
)

const (
	reasonSlurmGRESCompatible        = "SlurmGRESCompatible"
	reasonIncompatibleSlurmGRES      = "IncompatibleSlurmGRES"
	reasonSharedSlurmGRESIndexSpace  = "SharedSlurmGRESIndexSpace"
	reasonSlurmGRESVerificationError = "SlurmGRESVerificationError"
)

func (r *NodeReconciler) setSlurmGRESCompatibilityCondition(
	ctx context.Context,
	node *corev1.Node,
	status corev1.ConditionStatus,
	reason string,
	message string,
) error {
	condition := findNodeCondition(node.Status.Conditions, wellknown.NodeConditionSlurmGRESCompatible)
	if condition != nil && condition.Status == status && condition.Reason == reason && condition.Message == message {
		return nil
	}

	now := metav1.Now()
	updated := corev1.NodeCondition{
		Type:               wellknown.NodeConditionSlurmGRESCompatible,
		Status:             status,
		Reason:             reason,
		Message:            message,
		LastHeartbeatTime:  now,
		LastTransitionTime: now,
	}
	if condition != nil && condition.Status == status {
		updated.LastTransitionTime = condition.LastTransitionTime
	}
	// Conditions merge by type under a strategic merge patch, so the cached
	// node is a sufficient base: the patch only touches this condition.
	patched := node.DeepCopy()
	setNodeCondition(&patched.Status.Conditions, updated)
	if err := r.Status().Patch(ctx, patched, client.StrategicMergeFrom(node)); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("patching Slurm GRES compatibility condition on Kubernetes node %q: %w", node.Name, err)
	}
	return nil
}

func (r *NodeReconciler) clearSlurmGRESCompatibilityCondition(ctx context.Context, node *corev1.Node) error {
	if findNodeCondition(node.Status.Conditions, wellknown.NodeConditionSlurmGRESCompatible) == nil {
		return nil
	}
	patched := node.DeepCopy()
	patched.Status.Conditions = slices.DeleteFunc(patched.Status.Conditions, func(c corev1.NodeCondition) bool {
		return c.Type == wellknown.NodeConditionSlurmGRESCompatible
	})
	if err := r.Status().Patch(ctx, patched, client.StrategicMergeFrom(node)); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("clearing Slurm GRES compatibility condition on Kubernetes node %q: %w", node.Name, err)
	}
	return nil
}

// incompatibleSlurmGRESReason returns the condition reason for an error which
// reports that the node's Slurm GRES configuration cannot represent its DRA
// inventory, or false for any other error.
func incompatibleSlurmGRESReason(err error) (string, bool) {
	if _, ok := errors.AsType[*slurmcontrol.IncompatibleGRESConfigurationError](err); ok {
		return reasonIncompatibleSlurmGRES, true
	}
	if _, ok := errors.AsType[*slurmcontrol.SharedGRESIndexSpaceError](err); ok {
		return reasonSharedSlurmGRESIndexSpace, true
	}
	return "", false
}

func (r *NodeReconciler) recordSlurmGRESCompatibilityError(ctx context.Context, node *corev1.Node, err error) error {
	if reason, ok := incompatibleSlurmGRESReason(err); ok {
		conditionErr := r.setSlurmGRESCompatibilityCondition(
			ctx,
			node,
			corev1.ConditionFalse,
			reason,
			err.Error(),
		)
		return errors.Join(err, conditionErr)
	}

	conditionErr := r.setSlurmGRESCompatibilityCondition(
		ctx,
		node,
		corev1.ConditionUnknown,
		reasonSlurmGRESVerificationError,
		fmt.Sprintf("Could not verify Slurm GRES compatibility: %v", err),
	)
	return errors.Join(err, conditionErr)
}

func (r *NodeReconciler) recordIncompatibleSlurmGRESError(ctx context.Context, node *corev1.Node, err error) error {
	if _, ok := incompatibleSlurmGRESReason(err); !ok {
		return err
	}
	// A labeled node that is also slurmd-registered may already carry the
	// compatibility feature from an earlier, compatible reconcile. Strip it
	// so Slurm stops placing bridge jobs on the node while it is incompatible.
	// This is a no-op for missing Slurm nodes.
	disableErr := r.slurmControl.DisableNodeGRESCompatibility(ctx, node)
	return errors.Join(r.recordSlurmGRESCompatibilityError(ctx, node, err), disableErr)
}

func findNodeCondition(conditions []corev1.NodeCondition, conditionType corev1.NodeConditionType) *corev1.NodeCondition {
	for i := range conditions {
		if conditions[i].Type == conditionType {
			return &conditions[i]
		}
	}
	return nil
}

func setNodeCondition(conditions *[]corev1.NodeCondition, condition corev1.NodeCondition) {
	for i := range *conditions {
		if (*conditions)[i].Type == condition.Type {
			(*conditions)[i] = condition
			return
		}
	}
	*conditions = append(*conditions, condition)
}
