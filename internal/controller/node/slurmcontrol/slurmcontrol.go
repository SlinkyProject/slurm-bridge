// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package slurmcontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	"k8s.io/utils/set"
	"sigs.k8s.io/controller-runtime/pkg/log"

	api "github.com/SlinkyProject/slurm-client/api/v0044"
	slurmclient "github.com/SlinkyProject/slurm-client/pkg/client"
	slurmerrors "github.com/SlinkyProject/slurm-client/pkg/errors"
	slurmobject "github.com/SlinkyProject/slurm-client/pkg/object"
	slurmutils "github.com/SlinkyProject/slurm-client/pkg/utils"

	nodeutils "github.com/SlinkyProject/slurm-bridge/internal/controller/node/utils"
	"github.com/SlinkyProject/slurm-bridge/internal/dra"
	"github.com/SlinkyProject/slurm-bridge/internal/nodeinfo"
	"github.com/SlinkyProject/slurm-bridge/internal/utils/structutils"
	"github.com/SlinkyProject/slurm-bridge/internal/wellknown"
)

type SlurmControlInterface interface {
	// NodeExists returns true if the Slurm node exists, false if not found.
	NodeExists(ctx context.Context, node *corev1.Node) (bool, error)
	// MakeNodeDrain handles adding the DRAIN state to the Slurm node.
	MakeNodeDrain(ctx context.Context, node *corev1.Node, reason string) error
	// MakeNodeUndrain handles removing the DRAIN state from the Slurm node.
	MakeNodeUndrain(ctx context.Context, node *corev1.Node, reason string) error
	// IsNodeDrain checks if the slurm node has the DRAIN state.
	IsNodeDrain(ctx context.Context, node *corev1.Node) (bool, error)
	// IsNodeDrained checks if the slurm node is DRAINED and eligible for removal.
	IsNodeDrained(ctx context.Context, node *corev1.Node) (bool, error)
	// IsNodeExternal checks if the slurm node is an external node
	IsNodeExternal(ctx context.Context, node *corev1.Node) (bool, error)
	// IsNodeManagedByNodeSet checks if slurm-operator runs the Slurm node's slurmd in a
	// NodeSet pod on this Kubernetes node. slurm-operator then propagates the
	// Kubernetes node's cordons to the Slurm node itself.
	IsNodeManagedByNodeSet(ctx context.Context, node *corev1.Node) (bool, error)
	// CanSkipNodeRegistration reports whether the cached external node needs neither
	// metadata reconciliation nor an undrain. Check for recreation first.
	CanSkipNodeRegistration(ctx context.Context, node *corev1.Node) bool
	// AddNode registers an external Kubernetes node in Slurm, or reconciles
	// bridge-owned metadata when the Slurm node already exists.
	AddNode(ctx context.Context, node *corev1.Node, nodeInfo *nodeinfo.NodeInfo, draInventory []dra.GRESInventory) error
	// UpdateHybridNode reconciles the CPU fingerprint and GRES inventory in Extra
	// for an existing hybrid node. It leaves external nodes unchanged.
	UpdateHybridNode(ctx context.Context, node *corev1.Node, nodeInfo *nodeinfo.NodeInfo, draInventory []dra.GRESInventory) error
	// DisableNodeGRESCompatibility removes the bridge-owned compatibility
	// feature from an existing node without modifying its Extra inventory.
	DisableNodeGRESCompatibility(ctx context.Context, node *corev1.Node) error
	// NodeNeedsRecreate returns true when an external Slurm node's CPU, memory,
	// or GRES configuration must be applied by draining and recreating it. For
	// hybrid nodes, it validates the static GRES and CPU configuration and
	// never requests recreation of the slurmd-managed node.
	NodeNeedsRecreate(ctx context.Context, node *corev1.Node, nodeInfo *nodeinfo.NodeInfo, draInventory []dra.GRESInventory) (bool, error)
	// RemoveNode removes a Kubernetes node from Slurm.
	RemoveNode(ctx context.Context, node *corev1.Node) error
}

// RealPodControl is the default implementation of SlurmControlInterface.
type realSlurmControl struct {
	slurmclient.Client
}

// IncompatibleGRESConfigurationError reports that an existing hybrid Slurm
// node cannot represent the DRA inventory discovered on its Kubernetes node.
// The error includes the minimum gres.conf inventory needed to fix the node.
type IncompatibleGRESConfigurationError struct {
	nodeName string
	current  string
	required string
	gresConf []string
}

func (e *IncompatibleGRESConfigurationError) Error() string {
	return fmt.Sprintf(
		"slurm node %q has GRES %q, which is incompatible with required DRA GRES %q; gres.conf needs equivalent inventory entries (include the File, AutoDetect, and Flags settings appropriate for the hardware):\n%s",
		e.nodeName,
		e.current,
		e.required,
		strings.Join(e.gresConf, "\n"),
	)
}

// SharedGRESIndexSpaceError reports that a device profile which orders its
// devices by an attribute shares its GRES name with other GRES on a hybrid
// Slurm node. Slurm assigns indexes across every type under a GRES name, and
// the bridge cannot see how the types interleave, so it cannot map an index of
// that name to a device.
type SharedGRESIndexSpaceError struct {
	nodeName string
	gres     dra.GRES
	orderBy  string
	others   []string
}

func (e *SharedGRESIndexSpaceError) Error() string {
	return fmt.Sprintf(
		"slurm node %q has GRES %q under the name %q alongside device profile %q, which orders its devices by %q; the bridge cannot tell how Slurm interleaves the indexes of these types, so the profile must be the only GRES type under that name",
		e.nodeName,
		strings.Join(e.others, ","),
		e.gres.Name,
		e.gres.Type,
		e.orderBy,
	)
}

// NodeExists implements SlurmControlInterface.
func (r *realSlurmControl) NodeExists(ctx context.Context, node *corev1.Node) (bool, error) {
	key := slurmobject.ObjectKey(nodeutils.GetSlurmNodeName(node))
	slurmNode := &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

const nodeReasonPrefix = "slurm-bridge:"

// MakeNodeDrain implements SlurmControlInterface.
func (r *realSlurmControl) MakeNodeDrain(ctx context.Context, node *corev1.Node, reason string) error {
	logger := log.FromContext(ctx)

	slurmNode := &api.V0044Node{}
	key := slurmobject.ObjectKey(nodeutils.GetSlurmNodeName(node))
	if err := r.Get(ctx, key, slurmNode); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil
		}
		return err
	}

	if slurmutils.GetStateAsSet(slurmNode.State).Has(api.V0044NodeStateDRAIN) {
		logger.V(1).Info("node is already drained, skipping drain request",
			"node", slurmNode.GetKey(), "nodeState", slurmNode.State)
		return nil
	}

	logger.Info("Make Slurm node drain", "node", klog.KObj(node))
	req := api.V0044UpdateNodeMsg{
		State:  ptr.To([]api.V0044UpdateNodeMsgState{api.V0044UpdateNodeMsgStateDRAIN}),
		Reason: ptr.To(nodeReasonPrefix + " " + reason),
	}
	if err := r.Update(ctx, slurmNode, req); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil
		}
		return err
	}

	return nil
}

// MakeNodeUndrain implements SlurmControlInterface.
func (r *realSlurmControl) MakeNodeUndrain(ctx context.Context, node *corev1.Node, reason string) error {
	logger := log.FromContext(ctx)

	key := slurmobject.ObjectKey(nodeutils.GetSlurmNodeName(node))
	slurmNode := &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil
		}
		return err
	}

	if shouldSkipUndrain(ctx, slurmNode) {
		return nil
	}

	// The cache may only skip an undrain. A direct read must reconfirm bridge ownership first,
	// since an admin may have re-drained the node since the last refresh.
	slurmNode = &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode, &slurmclient.GetOptions{SkipCache: true}); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil
		}
		return err
	}
	if shouldSkipUndrain(ctx, slurmNode) {
		return nil
	}

	logger.Info("Make Slurm node undrain", "node", klog.KObj(node))
	req := api.V0044UpdateNodeMsg{
		State:  ptr.To([]api.V0044UpdateNodeMsgState{api.V0044UpdateNodeMsgStateUNDRAIN}),
		Reason: ptr.To(nodeReasonPrefix + " " + reason),
	}
	if err := r.Update(ctx, slurmNode, req); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil
		}
		return err
	}

	return nil
}

func shouldSkipUndrain(ctx context.Context, slurmNode *api.V0044Node) bool {
	logger := log.FromContext(ctx)
	state := slurmutils.GetStateAsSet(slurmNode.State)
	if !state.Has(api.V0044NodeStateDRAIN) || state.Has(api.V0044NodeStateUNDRAIN) {
		logger.V(1).Info("Node is already undrained, skipping undrain request",
			"node", slurmNode.GetKey(), "nodeState", slurmNode.State)
		return true
	}

	nodeReason := ptr.Deref(slurmNode.Reason, "")
	if nodeReason != "" && !strings.Contains(nodeReason, nodeReasonPrefix) {
		logger.Info("Node was drained but not by slurm-bridge, skipping undrain request",
			"node", slurmNode.GetKey(), "nodeReason", nodeReason)
		return true
	}
	return false
}

// IsNodeDrain implements SlurmControlInterface.
func (r *realSlurmControl) IsNodeDrain(ctx context.Context, node *corev1.Node) (bool, error) {
	key := slurmobject.ObjectKey(nodeutils.GetSlurmNodeName(node))
	slurmNode := &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode); err != nil {
		return false, err
	}

	isDrain := slurmutils.GetStateAsSet(slurmNode.State).Has(api.V0044NodeStateDRAIN)
	return isDrain, nil
}

// IsNodeDrained implements SlurmControlInterface.
func (r *realSlurmControl) IsNodeDrained(ctx context.Context, node *corev1.Node) (bool, error) {
	key := slurmobject.ObjectKey(nodeutils.GetSlurmNodeName(node))
	slurmNode := &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode, &slurmclient.GetOptions{RefreshCache: true}); err != nil {
		return false, err
	}

	state := slurmutils.GetStateAsSet(slurmNode.State)
	isDrain := state.Has(api.V0044NodeStateDRAIN) && !state.Has(api.V0044NodeStateUNDRAIN)
	isBusy := state.HasAny(api.V0044NodeStateALLOCATED, api.V0044NodeStateMIXED, api.V0044NodeStateCOMPLETING)
	return isDrain && !isBusy, nil
}

// IsNodeExternal implements SlurmControlInterface.
func (r *realSlurmControl) IsNodeExternal(ctx context.Context, node *corev1.Node) (bool, error) {
	key := slurmobject.ObjectKey(nodeutils.GetSlurmNodeName(node))
	slurmNode := &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return false, nil
		}
		return false, err
	}

	isNodeExternal := slurmutils.GetStateAsSet(slurmNode.State).Has(api.V0044NodeStateEXTERNAL)
	return isNodeExternal, nil
}

// nodeSetPodInfo is the part of the pod information that slurm-operator writes into
// the Comment of each Slurm node that one of its NodeSet pods registers.
type nodeSetPodInfo struct {
	Namespace string `json:"namespace"`
	PodName   string `json:"podName"`
	Node      string `json:"node"`
}

// parseNodeSetPodInfo reads slurm-operator's pod information from a Slurm node's Comment.
// It returns false for any other comment, such as an administrator's.
func parseNodeSetPodInfo(comment string) (nodeSetPodInfo, bool) {
	podInfo := nodeSetPodInfo{}
	if err := json.Unmarshal([]byte(comment), &podInfo); err != nil {
		return nodeSetPodInfo{}, false
	}
	return podInfo, podInfo.PodName != ""
}

// IsNodeManagedByNodeSet implements SlurmControlInterface.
func (r *realSlurmControl) IsNodeManagedByNodeSet(ctx context.Context, node *corev1.Node) (bool, error) {
	key := slurmobject.ObjectKey(nodeutils.GetSlurmNodeName(node))
	slurmNode := &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return false, nil
		}
		return false, err
	}

	if slurmutils.GetStateAsSet(slurmNode.State).Has(api.V0044NodeStateEXTERNAL) {
		return false, nil
	}
	podInfo, ok := parseNodeSetPodInfo(ptr.Deref(slurmNode.Comment, ""))
	return ok && podInfo.Node == node.Name, nil
}

// NodeNeedsRecreate implements SlurmControlInterface.
func (r *realSlurmControl) NodeNeedsRecreate(ctx context.Context, node *corev1.Node, nodeInfo *nodeinfo.NodeInfo, draInventory []dra.GRESInventory) (bool, error) {
	key := slurmobject.ObjectKey(nodeutils.GetSlurmNodeName(node))
	slurmNode := &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return false, nil
		}
		return false, err
	}

	desiredGRES, err := buildNodeGRESConfig(draInventory, nodeInfo)
	if err != nil {
		return false, err
	}
	if !slurmutils.GetStateAsSet(slurmNode.State).Has(api.V0044NodeStateEXTERNAL) {
		if err := validateHybridNodeGRES(string(key), ptr.Deref(slurmNode.Gres, ""), desiredGRES); err != nil {
			return false, err
		}
		_, err := hybridNodeExtra(slurmNode, nodeInfo, desiredGRES.extra)
		return false, err
	}

	desiredCPU, err := desiredNodeCPUConfig(node, nodeInfo)
	if err != nil {
		return false, err
	}
	desiredMemoryMB := node.Status.Capacity.Memory().Value() / (1024 * 1024)

	desiredGRES.extra, err = nodeInfo.EncodeApplied(desiredGRES.extra)
	if err != nil {
		return false, err
	}
	currentMemoryMB := ptr.Deref(slurmNode.RealMemory, int64(0))
	currentGres := ptr.Deref(slurmNode.Gres, "")
	currentExtra := ptr.Deref(slurmNode.Extra, "")
	if !desiredCPU.fromDRA && strings.HasPrefix(currentExtra, dra.AppliedInventoryExtraPrefix) {
		fingerprint, err := dra.AppliedCPUFingerprint(currentExtra)
		if err != nil {
			return false, err
		}
		if fingerprint != "" {
			return false, fmt.Errorf("applied CPU inventory disappeared; refusing CPU fallback")
		}
	}
	if desiredGRES.extra != "" && currentExtra != "" && !strings.HasPrefix(currentExtra, dra.AppliedInventoryExtraPrefix) {
		return false, fmt.Errorf("cannot record applied DRA inventory on Slurm node %q: Extra field is already in use", key)
	}
	extraChanged := desiredGRES.extra != currentExtra &&
		(desiredGRES.extra != "" || strings.HasPrefix(currentExtra, dra.AppliedInventoryExtraPrefix))
	gresChanged := !gresEqual(desiredGRES.gres, currentGres)

	cpuChanged := desiredCPU.cpus != int(ptr.Deref(slurmNode.Cpus, 0))
	if desiredCPU.fromDRA {
		cpuChanged = cpuChanged ||
			desiredCPU.sockets != int(ptr.Deref(slurmNode.Sockets, 0)) ||
			desiredCPU.coresPerSocket != int(ptr.Deref(slurmNode.Cores, 0)) ||
			desiredCPU.threadsPerCore != int(ptr.Deref(slurmNode.Threads, 0))
	}

	if cpuChanged || desiredMemoryMB != currentMemoryMB || gresChanged || extraChanged {
		return true, nil
	}
	return false, nil
}

// AddNode implements SlurmControlInterface.
func (r *realSlurmControl) AddNode(ctx context.Context, node *corev1.Node, nodeInfo *nodeinfo.NodeInfo, draInventory []dra.GRESInventory) error {
	logger := log.FromContext(ctx)

	slurmNodeName := nodeutils.GetSlurmNodeName(node)
	key := slurmobject.ObjectKey(slurmNodeName)
	gresConfig, err := buildNodeGRESConfig(draInventory, nodeInfo)
	if err != nil {
		return err
	}

	slurmNode := &api.V0044Node{}
	err = r.Get(ctx, key, slurmNode, &slurmclient.GetOptions{SkipCache: true})
	if err == nil {
		return r.updateExistingNode(ctx, node, slurmNode, nodeInfo, gresConfig)
	}
	if err != nil && !errors.Is(err, slurmerrors.ErrNotFound) {
		return err
	}

	cpuConfig, err := desiredNodeCPUConfig(node, nodeInfo)
	if err != nil {
		return err
	}
	memoryBytes := node.Status.Capacity.Memory().Value()
	memoryMB := memoryBytes / (1024 * 1024)

	gresConfig.extra, err = nodeInfo.EncodeApplied(gresConfig.extra)
	if err != nil {
		return err
	}

	annotations := node.GetAnnotations()
	partitions := splitAnnotationList(annotations[wellknown.AnnotationExternalNodePartitions])
	if err := r.validateNodePartitions(ctx, partitions); err != nil {
		return err
	}
	features := strings.Join(desiredNodeFeatures(partitions, annotations), ",")

	// Create node configuration string
	// Format: NodeName=<name> CPUs=<cpus> RealMemory=<memory_mb> State=External [Feature=<features>] [Gres=<gres>] [GresConf=<gresconf>]
	nodeConf := fmt.Sprintf("NodeName=%s Sockets=%d CoresPerSocket=%d ThreadsPerCore=%d CPUs=%d RealMemory=%d State=External",
		slurmNodeName, cpuConfig.sockets, cpuConfig.coresPerSocket, cpuConfig.threadsPerCore, cpuConfig.cpus, memoryMB)
	// Avoids NodeAddr defaulting to NodeName, which slurmctld would then
	// try (and fail) to resolve via DNS on every access.
	if addr := nodeInternalIP(node); addr != "" {
		nodeConf += fmt.Sprintf(" NodeAddr=%s", addr)
	}
	nodeConf += fmt.Sprintf(" Feature=%s", features)
	if topologySpec, ok := annotations[wellknown.AnnotationNodeTopologySpec]; ok && topologySpec != "" {
		nodeConf += fmt.Sprintf(" Topology=%s", topologySpec)
	}
	nodeConf += fmt.Sprintf(" Gres=\"%s\"", gresConfig.gres)
	nodeConf += fmt.Sprintf(" GresConf=\"%s\"", gresConfig.gresConf)

	logger.Info("Adding Kubernetes node to Slurm",
		"node", klog.KObj(node),
		"slurmNode", slurmNodeName,
		"cpus", cpuConfig.cpus,
		"memoryMB", memoryMB,
		"features", features,
		"topology", annotations[wellknown.AnnotationNodeTopologySpec],
		"gres", gresConfig.gres,
		"gresConf", gresConfig.gresConf)

	req := api.V0044OpenapiCreateNodeReq{
		NodeConf: nodeConf,
	}
	slurmNode.Name = ptr.To(slurmNodeName)
	if err := r.Create(ctx, slurmNode, req); err != nil {
		logger.Error(err, "Failed to add node to Slurm", "node", klog.KObj(node),
			"slurmNode", slurmNodeName)
		return err
	}
	// Node creation can't set Comment or Extra. If this update fails, the next
	// reconcile backfills the comment, and a missing fingerprint makes
	// NodeNeedsRecreate drain and replace the node.
	createdNode := &api.V0044Node{Name: ptr.To(slurmNodeName)}
	update := api.V0044UpdateNodeMsg{Comment: ptr.To(wellknown.SlurmNodeComment)}
	if gresConfig.extra != "" {
		update.Extra = ptr.To(gresConfig.extra)
		if cpuConfig.fromDRA {
			update.State = ptr.To([]api.V0044UpdateNodeMsgState{api.V0044UpdateNodeMsgStateDRAIN})
			update.Reason = ptr.To("slurm-bridge: applying CPU topology")
		}
	}
	if err := r.Update(ctx, createdNode, update); err != nil {
		return fmt.Errorf("could not mark Slurm node %q or record its DRA inventory: %w", slurmNodeName, err)
	}

	return nil
}

// CanSkipNodeRegistration implements SlurmControlInterface.
func (r *realSlurmControl) CanSkipNodeRegistration(ctx context.Context, node *corev1.Node) bool {
	key := slurmobject.ObjectKey(nodeutils.GetSlurmNodeName(node))
	cached := &api.V0044Node{}
	nodes := r.GetInformer(cached.GetType())
	if nodes == nil {
		return false
	}
	if synced, err := nodes.HasSynced(); !synced || err != nil {
		return false
	}
	return nodes.Get(ctx, key, cached) == nil &&
		slurmutils.GetStateAsSet(cached.State).Has(api.V0044NodeStateEXTERNAL) &&
		(node.Spec.Unschedulable || shouldSkipUndrain(ctx, cached)) &&
		ptr.Deref(cached.Comment, "") != "" &&
		ptr.Deref(cached.Topology, "") == node.Annotations[wellknown.AnnotationNodeTopologySpec] &&
		nodeFeatureUpdate(node, cached) == nil
}

// UpdateHybridNode implements SlurmControlInterface.
func (r *realSlurmControl) UpdateHybridNode(ctx context.Context, node *corev1.Node, nodeInfo *nodeinfo.NodeInfo, draInventory []dra.GRESInventory) error {
	slurmNodeName := nodeutils.GetSlurmNodeName(node)
	key := slurmobject.ObjectKey(slurmNodeName)
	gresConfig, err := buildNodeGRESConfig(draInventory, nodeInfo)
	if err != nil {
		return err
	}

	slurmNode := &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode, &slurmclient.GetOptions{SkipCache: true}); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil
		}
		return err
	}
	if slurmutils.GetStateAsSet(slurmNode.State).Has(api.V0044NodeStateEXTERNAL) {
		return nil
	}
	return r.reconcileHybridNode(ctx, slurmNode, nodeInfo, gresConfig)
}

// DisableNodeGRESCompatibility implements SlurmControlInterface.
func (r *realSlurmControl) DisableNodeGRESCompatibility(ctx context.Context, node *corev1.Node) error {
	slurmNodeName := nodeutils.GetSlurmNodeName(node)
	key := slurmobject.ObjectKey(slurmNodeName)
	slurmNode := &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode, &slurmclient.GetOptions{SkipCache: true}); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil
		}
		return err
	}
	return r.updateGRESCompatibilityFeature(ctx, slurmNode, false)
}

func (r *realSlurmControl) reconcileHybridNode(
	ctx context.Context,
	slurmNode *api.V0044Node,
	nodeInfo *nodeinfo.NodeInfo,
	gresConfig nodeGRESConfig,
) error {
	if err := validateHybridNodeGRES(string(slurmNode.GetKey()), ptr.Deref(slurmNode.Gres, ""), gresConfig); err != nil {
		return errors.Join(err, r.updateGRESCompatibilityFeature(ctx, slurmNode, false))
	}
	extra, err := hybridNodeExtra(slurmNode, nodeInfo, gresConfig.extra)
	if err != nil {
		return errors.Join(err, r.updateGRESCompatibilityFeature(ctx, slurmNode, false))
	}
	if err := r.updateNodeExtra(ctx, slurmNode, extra); err != nil {
		return errors.Join(err, r.updateGRESCompatibilityFeature(ctx, slurmNode, false))
	}
	return r.updateGRESCompatibilityFeature(ctx, slurmNode, true)
}

type nodeCPUConfig struct {
	sockets        int
	coresPerSocket int
	threadsPerCore int
	cpus           int
	fromDRA        bool
}

// nodeInternalIP returns node's Kubernetes InternalIP, or "" if it has none.
func nodeInternalIP(node *corev1.Node) string {
	for _, addr := range node.Status.Addresses {
		if addr.Type == corev1.NodeInternalIP {
			return addr.Address
		}
	}
	return ""
}

func desiredNodeCPUConfig(node *corev1.Node, nodeInfo *nodeinfo.NodeInfo) (nodeCPUConfig, error) {
	if nodeInfo != nil && len(nodeInfo.CpuMap.AbstractToMachine) > 0 {
		sockets, cores, threads, err := nodeInfo.Geometry()
		if err != nil {
			return nodeCPUConfig{}, err
		}
		return nodeCPUConfig{sockets: sockets, coresPerSocket: cores, threadsPerCore: threads, cpus: sockets * cores * threads, fromDRA: true}, nil
	}
	cpus := int(node.Status.Capacity.Cpu().Value())
	return nodeCPUConfig{sockets: 1, coresPerSocket: cpus, threadsPerCore: 1, cpus: cpus}, nil
}

type nodeGRESConfig struct {
	gres              string
	gresConf          string
	extra             string
	gresConfInventory []string
	// ordered lists the GRES whose devices are ordered by an attribute.
	ordered []orderedGRES
}

// orderedGRES is a GRES whose profile orders its devices by an attribute.
type orderedGRES struct {
	gres    dra.GRES
	entry   string
	orderBy string
}

// buildNodeGRESConfig translates DRA inventory into Slurm GRES bound to the
// cores of each device's NUMA nodes.
func buildNodeGRESConfig(draInventory []dra.GRESInventory, nodeInfo *nodeinfo.NodeInfo) (nodeGRESConfig, error) {
	numaCores := nodeInfo.NUMACores()
	draInventory = slices.Clone(draInventory)
	for i := range draInventory {
		draInventory[i] = draInventory[i].WithNUMACores(numaCores)
	}
	var gresEntries, gresConfEntries, gresConfInventory []string
	var ordered []orderedGRES
	for _, inventory := range draInventory {
		gres, gresConf, err := inventory.SlurmConfig()
		if err != nil {
			return nodeGRESConfig{}, err
		}
		if inventory.OrderBy != "" {
			ordered = append(ordered, orderedGRES{gres: inventory.GRES, entry: gres, orderBy: inventory.OrderBy})
		}
		gresEntries = append(gresEntries, gres)
		gresConfEntries = append(gresConfEntries, gresConf)
		gresConfInventory = append(gresConfInventory, fmt.Sprintf(
			"Name=%s Type=%s Count=%d",
			inventory.GRES.Name,
			inventory.GRES.Type,
			len(inventory.Devices),
		))
	}

	config := nodeGRESConfig{
		gres:              strings.Join(gresEntries, ","),
		gresConf:          strings.Join(gresConfEntries, "+"),
		gresConfInventory: gresConfInventory,
		ordered:           ordered,
	}
	if len(draInventory) > 0 {
		extra, err := dra.EncodeAppliedInventory(draInventory)
		if err != nil {
			return nodeGRESConfig{}, err
		}
		config.extra = extra
	}
	return config, nil
}

func (r *realSlurmControl) updateExistingNode(
	ctx context.Context,
	node *corev1.Node,
	slurmNode *api.V0044Node,
	nodeInfo *nodeinfo.NodeInfo,
	gresConfig nodeGRESConfig,
) error {
	if !slurmutils.GetStateAsSet(slurmNode.State).Has(api.V0044NodeStateEXTERNAL) {
		return r.reconcileHybridNode(ctx, slurmNode, nodeInfo, gresConfig)
	}
	if err := r.markNode(ctx, slurmNode); err != nil {
		return err
	}
	if err := r.updateNodeFeatures(ctx, node, slurmNode); err != nil {
		return err
	}
	return r.updateNodeTopology(ctx, node, slurmNode)
}

// markNode backfills the ownership comment on external nodes registered before
// we set it. An administrator's comment is left alone.
func (r *realSlurmControl) markNode(ctx context.Context, slurmNode *api.V0044Node) error {
	if ptr.Deref(slurmNode.Comment, "") != "" {
		return nil
	}
	req := api.V0044UpdateNodeMsg{Comment: ptr.To(wellknown.SlurmNodeComment)}
	if err := r.Update(ctx, slurmNode, req); err != nil {
		return fmt.Errorf("could not mark Slurm node %q: %w", slurmNode.GetKey(), err)
	}
	return nil
}

// updateGRESCompatibilityFeature adds or removes only the feature owned by
// slurm-bridge, preserving all administrator-managed node features. Slurm
// requires active features to be removed before their available feature.
func (r *realSlurmControl) updateGRESCompatibilityFeature(
	ctx context.Context,
	slurmNode *api.V0044Node,
	compatible bool,
) error {
	available := updateFeatureList(
		ptr.Deref(slurmNode.Features, api.V0044CsvString{}),
		wellknown.SlurmFeatureGRESCompatible,
		compatible,
	)
	active := updateFeatureList(
		ptr.Deref(slurmNode.ActiveFeatures, api.V0044CsvString{}),
		wellknown.SlurmFeatureGRESCompatible,
		compatible,
	)
	availableChanged := !featuresEqual(slurmNode.Features, available)
	activeChanged := !featuresEqual(slurmNode.ActiveFeatures, active)
	if !availableChanged && !activeChanged {
		return nil
	}

	logger := log.FromContext(ctx)
	logger.Info("Updating Slurm node GRES compatibility feature",
		"slurmNode", slurmNode.GetKey(),
		"compatible", compatible)

	updateAvailable := func() error {
		if !availableChanged {
			return nil
		}
		features := api.V0044CsvString(available)
		if err := r.Update(ctx, slurmNode, api.V0044UpdateNodeMsg{Features: ptr.To(features)}); err != nil {
			return fmt.Errorf("could not update node available GRES compatibility feature: %w", err)
		}
		return nil
	}
	updateActive := func() error {
		if !activeChanged {
			return nil
		}
		features := api.V0044CsvString(active)
		if err := r.Update(ctx, slurmNode, api.V0044UpdateNodeMsg{FeaturesAct: ptr.To(features)}); err != nil {
			return fmt.Errorf("could not update node active GRES compatibility feature: %w", err)
		}
		return nil
	}

	if compatible {
		if err := updateAvailable(); err != nil {
			return err
		}
		return updateActive()
	}
	if err := updateActive(); err != nil {
		return err
	}
	return updateAvailable()
}

func updateFeatureList(current []string, feature string, present bool) []string {
	updated := make([]string, 0, len(current)+1)
	for _, currentFeature := range current {
		if currentFeature != feature {
			updated = append(updated, currentFeature)
		}
	}
	if present {
		updated = append(updated, feature)
	}
	return updated
}

// gresEqual ignores the order of GRES entries and socket suffixes such as
// "(S:0-1)", while preserving differences in names, types, counts and multiplicity.
func gresEqual(a, b string) bool {
	entries := func(gres string) []string {
		list := gresEntries(gres)
		slices.Sort(list)
		return list
	}
	return slices.Equal(entries(a), entries(b))
}

// gresEntries splits a Slurm GRES string after removing socket affinity
// suffixes, which may contain commas, e.g. "gpu:a100:4(S:0,2)".
func gresEntries(gres string) []string {
	for {
		before, rest, ok := strings.Cut(gres, "(")
		if !ok {
			break
		}
		_, after, _ := strings.Cut(rest, ")")
		gres = before + after
	}
	entries := strings.Split(gres, ",")
	for i, entry := range entries {
		entries[i] = strings.TrimSpace(entry)
	}
	return entries
}

// validateHybridNodeGRES checks that every DRA-managed GRES entry is present
// exactly as configured on an existing slurmd-registered node. Other GRES
// entries are intentionally ignored so administrators can expose additional
// resources which are not managed by slurm-bridge.
func validateHybridNodeGRES(nodeName, current string, desired nodeGRESConfig) error {
	if desired.gres == "" {
		return nil
	}

	entries := gresEntries(current)
	currentEntries := make(map[string]struct{})
	for _, entry := range entries {
		currentEntries[entry] = struct{}{}
	}
	for required := range strings.SplitSeq(desired.gres, ",") {
		if _, ok := currentEntries[required]; !ok {
			gresConf := make([]string, len(desired.gresConfInventory))
			for i, entry := range desired.gresConfInventory {
				gresConf[i] = fmt.Sprintf("NodeName=%s %s", nodeName, entry)
			}
			return &IncompatibleGRESConfigurationError{
				nodeName: nodeName,
				current:  current,
				required: desired.gres,
				gresConf: gresConf,
			}
		}
	}
	// Slurm assigns indexes across every type under a GRES name, in an order
	// the bridge cannot see. A profile ordered by an attribute maps indexes to
	// devices only when its own devices are the whole index space of its name.
	for _, ordered := range desired.ordered {
		var others []string
		for _, entry := range entries {
			name, _, _ := strings.Cut(entry, ":")
			if name == ordered.gres.Name && entry != ordered.entry {
				others = append(others, entry)
			}
		}
		if len(others) > 0 {
			return &SharedGRESIndexSpaceError{
				nodeName: nodeName,
				gres:     ordered.gres,
				orderBy:  ordered.orderBy,
				others:   others,
			}
		}
	}
	return nil
}

// updateNodeExtra reconciles only the Extra values owned by slurm-bridge. An
// unrelated non-empty value is preserved unless DRA inventory needs the field,
// in which case callers receive an actionable error rather than data loss.
func (r *realSlurmControl) updateNodeExtra(ctx context.Context, slurmNode *api.V0044Node, desired string) error {
	current := ptr.Deref(slurmNode.Extra, "")
	if current == desired || desired == "" && !strings.HasPrefix(current, dra.AppliedInventoryExtraPrefix) {
		return nil
	}
	if current != "" && !strings.HasPrefix(current, dra.AppliedInventoryExtraPrefix) {
		return fmt.Errorf("cannot record applied DRA inventory on Slurm node %q: Extra field is already in use", slurmNode.GetKey())
	}

	logger := log.FromContext(ctx)
	logger.Info("Updating Slurm node applied DRA inventory", "node", slurmNode.GetKey())
	req := api.V0044UpdateNodeMsg{Extra: ptr.To(desired)}
	if err := r.Update(ctx, slurmNode, req); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("could not record applied DRA inventory on Slurm node %q: %w", slurmNode.GetKey(), err)
	}
	return nil
}

// updateNodeTopology updates an existing Slurm node so its dynamic topology
// matches the Kubernetes node topology annotation.
func (r *realSlurmControl) updateNodeTopology(ctx context.Context, node *corev1.Node, slurmNode *api.V0044Node) error {
	logger := log.FromContext(ctx)

	topologySpec := node.GetAnnotations()[wellknown.AnnotationNodeTopologySpec]
	if ptr.Deref(slurmNode.Topology, "") == topologySpec {
		return nil
	}

	req := api.V0044UpdateNodeMsg{
		TopologyStr: ptr.To(topologySpec),
	}
	logger.Info("Updating Slurm node topology to match annotation", "node", klog.KObj(node),
		"slurmNode", slurmNode.GetKey(), "topology", topologySpec)
	if err := r.Update(ctx, slurmNode, req); err != nil {
		return fmt.Errorf("could not update node topology: %w", err)
	}

	return nil
}

// nodeFeatureUpdate computes the annotation-owned feature change without API reads.
func nodeFeatureUpdate(node *corev1.Node, slurmNode *api.V0044Node) *api.V0044UpdateNodeMsg {
	partitions := splitAnnotationList(node.Annotations[wellknown.AnnotationExternalNodePartitions])
	desired := desiredNodeFeatures(partitions, node.Annotations)
	available := ptr.Deref(slurmNode.Features, api.V0044CsvString{})
	active := ptr.Deref(slurmNode.ActiveFeatures, api.V0044CsvString{})
	partitionsMatch := len(partitions) == 0 || featuresEqual(slurmNode.Partitions, partitions)
	if set.New(desired...).Equal(set.New(available...)) && set.New(desired...).Equal(set.New(active...)) && partitionsMatch {
		return nil
	}
	return &api.V0044UpdateNodeMsg{Features: ptr.To(api.V0044CsvString(desired)), FeaturesAct: ptr.To(api.V0044CsvString(desired))}
}

// updateNodeFeatures reconciles features to the partition and feature annotations.
func (r *realSlurmControl) updateNodeFeatures(ctx context.Context, node *corev1.Node, slurmNode *api.V0044Node) error {
	if err := r.validateNodePartitions(ctx, splitAnnotationList(node.Annotations[wellknown.AnnotationExternalNodePartitions])); err != nil {
		return err
	}
	req := nodeFeatureUpdate(node, slurmNode)
	if req == nil {
		return nil
	}
	log.FromContext(ctx).Info("Updating Slurm node features to match annotation", "node", klog.KObj(node),
		"slurmNode", slurmNode.GetKey(), "features", *req.Features)
	if err := r.Update(ctx, slurmNode, *req); err != nil {
		return fmt.Errorf("could not update node features on node %v: %w", ptr.Deref(slurmNode.Name, "name not found"), err)
	}
	return nil
}

// RemoveNode implements SlurmControlInterface.
func (r *realSlurmControl) RemoveNode(ctx context.Context, node *corev1.Node) error {
	logger := log.FromContext(ctx)

	slurmNodeName := nodeutils.GetSlurmNodeName(node)

	key := slurmobject.ObjectKey(slurmNodeName)
	slurmNode := &api.V0044Node{}
	if err := r.Get(ctx, key, slurmNode, &slurmclient.GetOptions{SkipCache: true}); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil
		}
		return err
	}

	logger.Info("Removing Kubernetes node from Slurm", "node", klog.KObj(node),
		"slurmNode", slurmNodeName)
	if err := r.Delete(ctx, slurmNode); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("could not remove node from Slurm: %w", err)
	}

	return nil
}

func desiredNodeFeatures(partitions []string, annotations map[string]string) []string {
	features := splitAnnotationList(annotations[wellknown.AnnotationNodeFeaturesSpec])
	return structutils.SortedDedup(structutils.MergeList(partitions, features, []string{wellknown.SlurmFeatureGRESCompatible}))
}

func (r *realSlurmControl) validateNodePartitions(ctx context.Context, partitions []string) error {
	for _, partition := range partitions {
		if err := r.validatePartitionExists(ctx, partition); err != nil {
			return fmt.Errorf("could not validate partition %q: %w", partition, err)
		}
	}
	return nil
}

// validatePartitionExists checks if a Slurm partition exists using the GetPartitionInfo API.
func (r *realSlurmControl) validatePartitionExists(ctx context.Context, partitionName string) error {
	partition := &api.V0044PartitionInfo{}
	key := slurmobject.ObjectKey(partitionName)
	opts := &slurmclient.GetOptions{}
	if informer := r.GetInformer(partition.GetType()); informer != nil {
		synced, err := informer.HasSynced()
		opts.RefreshCache = !synced || err != nil
	}
	if err := r.Get(ctx, key, partition, opts); err != nil {
		if errors.Is(err, slurmerrors.ErrNotFound) {
			return fmt.Errorf("partition not found")
		}
		return err
	}
	return nil
}

// featuresEqual reports whether the Slurm node's features (nil or *[]string) match the
// desired partition list. Comparison is order-independent.
func featuresEqual(current *api.V0044CsvString, desired []string) bool {
	var cur []string
	if current != nil {
		cur = *current
	}
	if len(cur) != len(desired) {
		return false
	}
	curSorted := make([]string, len(cur))
	copy(curSorted, cur)
	desSorted := make([]string, len(desired))
	copy(desSorted, desired)
	sort.Strings(curSorted)
	sort.Strings(desSorted)
	for i := range curSorted {
		if curSorted[i] != desSorted[i] {
			return false
		}
	}
	return true
}

// splitAnnotationList splits a comma-separated annotation value into a slice of strings.
func splitAnnotationList(value string) []string {
	if value == "" {
		return nil
	}
	var out []string
	for _, s := range strings.Split(value, ",") {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

var _ SlurmControlInterface = &realSlurmControl{}

func NewControl(client slurmclient.Client) SlurmControlInterface {
	return &realSlurmControl{
		Client: client,
	}
}
