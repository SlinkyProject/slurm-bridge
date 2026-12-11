// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"testing"

	"sigs.k8s.io/e2e-framework/pkg/env"
	"sigs.k8s.io/e2e-framework/pkg/types"
)

var testEnv = env.NewParallel()

func TestScheduling(t *testing.T) {
	nodeMode, err := parseSlurmNodeModeFromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	requireNvidiaGPU, err := parseMockNVMLFromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseE2ECleanupFromEnvironment(); err != nil {
		t.Fatal(err)
	}

	_ = testEnv.Test(t, testSlurmBridgeReadiness(nodeMode))

	testFeatures := []types.Feature{
		testAdmissionRoutingBoundaries(),
		testSlurmBridgeJobScheduling(),
		testSlurmBridgeParallelJobScheduling(),
		testSlurmBridgeJobSetScheduling(),
		testSlurmBridgeJobSetPodGroupScheduling(),
		testKubernetesPodGroupScheduling(),
		testSchedulerPluginsPodGroupScheduling(),
		testLeaderWorkerSetScheduling(),
		testLeaderWorkerSetPodGroupScheduling(),
		testSlurmJobRoundTrip(),
		testKubernetesCancellation(),
		testSlurmCancellation(),
		testSlurmBridgePodScheduling(),
		testSlurmBridgeDRAResourceScheduling(false, requireNvidiaGPU),
		testSlurmBridgeNvidiaGPUResourceScheduling(requireNvidiaGPU),
	}
	if nodeMode == slurmNodeModeExternal {
		testFeatures = append(testFeatures, testSlurmBridgeDRAResourceScheduling(true, requireNvidiaGPU))
	} else {
		testFeatures = append(testFeatures, testHybridSlurmBatchScheduling())
	}

	_ = testEnv.TestInParallel(t, testFeatures...)
	if nodeMode == slurmNodeModeHybrid {
		// MCS isolation needs a native allocation with spare resources, so run
		// after the other scheduling features have released their allocations.
		_ = testEnv.Test(t, testHybridMCSIsolation())
	}
}
