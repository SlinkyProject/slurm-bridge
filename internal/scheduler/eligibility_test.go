// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package scheduler

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/rest"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	fwk "k8s.io/kube-scheduler/framework"
	"k8s.io/kubernetes/cmd/kube-scheduler/app"
	"k8s.io/kubernetes/pkg/features"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	kubefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	slurmfake "github.com/SlinkyProject/slurm-client/pkg/client/fake"

	"github.com/SlinkyProject/slurm-bridge/internal/controller/registration"
	"github.com/SlinkyProject/slurm-bridge/internal/scheduler/plugins/slurmbridge"
)

type eligibilityTestManager struct {
	manager.Manager
	added int
}

func (m *eligibilityTestManager) Add(r manager.Runnable) error {
	m.added++
	return m.Manager.Add(r)
}

func TestSetupControllerEligibility(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.GenericWorkload, false)
	for _, tc := range []struct {
		name, extenders string
		controllers     int
	}{
		{"in-process", "", 1},
		{"extender", "extenders:\n- urlPrefix: http://extender.test\n  filterVerb: filter\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := schedulerConfigFile(t, tc.extenders+`profiles:
- schedulerName: bridge
  plugins:
    queueSort:
      enabled:
      - name: SlurmBridge
    preFilter:
      enabled:
      - name: NodeResourcesFit
      - name: SlurmBridge
    filter:
      enabled:
      - name: NodeResourcesFit
      - name: SlurmBridge
    bind:
      enabled:
      - name: DefaultBinder
    multiPoint:
      disabled:
      - name: '*'
`)
			runnable, err := NewRunnable(config, "", app.WithPlugin(slurmbridge.Name, func(context.Context, runtime.Object, fwk.Handle) (fwk.Plugin, error) {
				return &slurmbridge.SlurmBridge{}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			runnable.opts.Master = "http://127.0.0.1:1"
			controller := registration.NewReconciler(kubefake.NewClientBuilder().Build(), slurmfake.NewFakeClient(), "bridge", nil, nil, "", "")
			mgr, err := ctrl.NewManager(&rest.Config{Host: runnable.opts.Master}, ctrl.Options{
				Controller: ctrlconfig.Controller{SkipNameValidation: ptr.To(true)},
			})
			if err != nil {
				t.Fatal(err)
			}
			recording := &eligibilityTestManager{Manager: mgr}
			if err := runnable.SetupEligibilityController(recording, controller); err != nil {
				t.Fatal(err)
			}
			if recording.added != tc.controllers {
				t.Fatalf("registered %d controllers, want %d", recording.added, tc.controllers)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, sched, err := runnable.setup(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer sched.Profiles.Close()
			defer sched.SchedulingQueue.Close()
			if sched.APIDispatcher != nil {
				defer sched.APIDispatcher.Close()
			}
			if got, want := runnable.enableEligibility != nil, tc.extenders == ""; got != want {
				t.Fatalf("controller owns eligibility = %v, want %v", got, want)
			}
		})
	}
}
