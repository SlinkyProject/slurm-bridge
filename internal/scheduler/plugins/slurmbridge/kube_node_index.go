// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package slurmbridge

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/cache"

	nodeutils "github.com/SlinkyProject/slurm-bridge/internal/controller/node/utils"
)

// kubeNodeNameIndex uses the scheduler's existing Node watch. Lookups require
// initial synchronization and accept the informer's temporary staleness.
type kubeNodeNameIndex struct {
	index     cache.Indexer
	hasSynced cache.InformerSynced
}

func newKubeNodeNameIndex(informer cache.SharedIndexInformer) (*kubeNodeNameIndex, error) {
	if _, exists := informer.GetIndexer().GetIndexers()[nodeutils.IndexFieldSlurmNodeName]; !exists {
		if err := informer.AddIndexers(cache.Indexers{
			nodeutils.IndexFieldSlurmNodeName: func(obj any) ([]string, error) {
				node, ok := obj.(*corev1.Node)
				if !ok {
					return nil, fmt.Errorf("expected Kubernetes Node, got %T", obj)
				}
				return nodeutils.IndexNodeBySlurmName(node), nil
			},
		}); err != nil {
			return nil, fmt.Errorf("index Kubernetes nodes by Slurm name: %w", err)
		}
	}
	return &kubeNodeNameIndex{index: informer.GetIndexer(), hasSynced: informer.HasSynced}, nil
}

func (c *kubeNodeNameIndex) lookup(ctx context.Context, slurmNodes []string) (sets.Set[string], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !c.hasSynced() {
		return nil, fmt.Errorf("kubernetes node informer is not synced")
	}
	names := sets.New[string]()
	for _, name := range slurmNodes {
		nodes, err := c.index.ByIndex(nodeutils.IndexFieldSlurmNodeName, name)
		if err != nil {
			return nil, err
		}
		if len(nodes) > 1 {
			return nil, fmt.Errorf("slurm node %q maps to multiple Kubernetes nodes", name)
		}
		if len(nodes) == 1 {
			names.Insert(nodes[0].(*corev1.Node).Name)
			continue
		}
		// Preserve the existing fallback to an exact Kubernetes name, using
		// the same informer store instead of an API request.
		_, exists, err := c.index.GetByKey(name)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, fmt.Errorf("%w: %s", ErrorNoKubeNodeMatch, name)
		}
		names.Insert(name)
	}
	return names, nil
}

func (sb *SlurmBridge) slurmToKubeNodes(ctx context.Context, slurmNodes []string) (sets.Set[string], error) {
	names, err := sb.kubeNodeIndex.lookup(ctx, slurmNodes)
	if !errors.Is(err, ErrorNoKubeNodeMatch) {
		return names, err
	}

	nodes := &corev1.NodeList{}
	if err := sb.List(ctx, nodes); err != nil {
		return nil, err
	}
	liveNames := sets.New[string]()
	for _, node := range nodes.Items {
		liveNames.Insert(nodeutils.GetSlurmNodeName(&node), node.Name)
	}
	for _, name := range slurmNodes {
		if !liveNames.Has(name) {
			return nil, fmt.Errorf("%w: %s", ErrorNoKubeNodeMatch, name)
		}
	}
	return nil, fmt.Errorf("allocated nodes exist in Kubernetes but are not yet reflected in the node informer cache")
}

// slurmName reads the same Node watch used for placement. Binding still verifies
// the live Slurm allocation separately. This lookup only translates node names.
func (c *kubeNodeNameIndex) slurmName(name string) (string, error) {
	if c == nil || !c.hasSynced() {
		return "", fmt.Errorf("kubernetes node informer is not synced")
	}
	obj, exists, err := c.index.GetByKey(name)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", apierrors.NewNotFound(corev1.Resource("nodes"), name)
	}
	return nodeutils.GetSlurmNodeName(obj.(*corev1.Node)), nil
}
