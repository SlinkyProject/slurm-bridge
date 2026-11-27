// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	flowv1 "k8s.io/api/flowcontrol/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/testutils"
)

func TestSchedulerFlowSchemas(t *testing.T) {
	ctx := t.Context()
	root := filepath.Join("..", "..")
	env := &envtest.Environment{BinaryAssetsDirectory: testutils.GetEnvTestBinary(root)}
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, env.Stop()) })
	admin, err := kubernetes.NewForConfig(cfg)
	require.NoError(t, err)
	objects, err := client.New(cfg, client.Options{})
	require.NoError(t, err)

	helm := os.Getenv("HELM")
	if helm == "" {
		helm = "helm"
	}
	cmd := exec.CommandContext(ctx, helm, "template", "demo", filepath.Join(root, "helm", "slurm-bridge"), //nolint:gosec // The test runner selects its Helm binary. Chart arguments are fixed.
		"--kube-version", "1.37.0", "--set", "scheduler.apiPriority.enabled=true",
		"--show-only", "templates/scheduler/flowschema.yaml", "--show-only", "templates/scheduler/rbac.yaml")
	rendered, err := cmd.Output()
	require.NoError(t, err)
	docs := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(rendered), 4096)
	for {
		var obj unstructured.Unstructured
		err := docs.Decode(&obj)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		require.NoError(t, objects.Create(ctx, &obj))
	}

	_, err = admin.CoreV1().ServiceAccounts("default").Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "default"},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	_, err = admin.CoreV1().Pods("default").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "sample"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "test", Image: "example.invalid/test"}}},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	user, err := env.ControlPlane.AddUser(envtest.User{
		Name:   "system:serviceaccount:default:slurm-bridge-scheduler",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:default"},
	}, nil)
	require.NoError(t, err)
	httpClient, err := rest.HTTPClientFor(user.Config())
	require.NoError(t, err)

	schemas := admin.FlowcontrolV1().FlowSchemas()
	check := func(method, path, body, flow string) {
		t.Helper()
		expected, err := schemas.Get(ctx, flow, metav1.GetOptions{})
		require.NoError(t, err)
		level, err := admin.FlowcontrolV1().PriorityLevelConfigurations().Get(ctx, expected.Spec.PriorityLevelConfiguration.Name, metav1.GetOptions{})
		require.NoError(t, err)
		// Each API server applies FlowSchema updates asynchronously.
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(cfg.Host, "/")+path, strings.NewReader(body))
			require.NoError(c, err)
			req.Header.Set("Content-Type", "application/json")
			res, err := httpClient.Do(req)
			require.NoError(c, err)
			defer res.Body.Close()
			if res.StatusCode >= http.StatusMultipleChoices {
				message, err := io.ReadAll(res.Body)
				require.NoError(c, err)
				c.Errorf("API server returned %s: %s", res.Status, message)
			}
			assert.Equal(c, string(expected.UID), res.Header.Get(flowv1.ResponseHeaderMatchedFlowSchemaUID))
			assert.Equal(c, string(level.UID), res.Header.Get(flowv1.ResponseHeaderMatchedPriorityLevelConfigurationUID))
		}, 20*time.Second, 100*time.Millisecond, "%s %s should match %s", method, path, flow)
	}
	const prefix = "demo-slurm-bridge-scheduler"
	const stock = "service-accounts"
	const leasePath = "/apis/coordination.k8s.io/v1/namespaces/default/leases?dryRun=All"
	const lease = `{"apiVersion":"coordination.k8s.io/v1","kind":"Lease","metadata":{"name":"slurm-bridge-scheduler"}}`
	const eventPath = "/api/v1/namespaces/default/events?dryRun=All"
	const event = `{
		"metadata":{"name":"sample"},
		"involvedObject":{"kind":"Pod","name":"sample","namespace":"default"},
		"reason":"Test","message":"test","source":{"component":"scheduler"}
	}`
	const schedulingEvent = `{
		"metadata":{"name":"sample"},
		"regarding":{"kind":"Pod","name":"sample","namespace":"default"},
		"eventTime":"2026-01-01T00:00:00.000000Z","action":"Bind","reason":"Scheduled","type":"Normal",
		"reportingController":"example.test/scheduler","reportingInstance":"test"
	}`
	check(http.MethodPost, leasePath, lease, prefix+"-leader-election")
	check(http.MethodPost, eventPath, event, prefix+"-events")
	check(http.MethodPost, "/apis/events.k8s.io/v1/namespaces/default/events?dryRun=All", schedulingEvent, prefix+"-events")
	check(http.MethodPost, "/api/v1/namespaces/default/pods/sample/binding?dryRun=All",
		`{"apiVersion":"v1","kind":"Binding","metadata":{"name":"sample"},"target":{"kind":"Node","name":"node"}}`, prefix)
	check(http.MethodGet, "/api/v1/nodes", "", stock)
	check(http.MethodGet, "/version", "", stock)

	events, err := schemas.Get(ctx, prefix+"-events", metav1.GetOptions{})
	require.NoError(t, err)
	events.Spec.PriorityLevelConfiguration.Name = "missing-level"
	_, err = schemas.Update(ctx, events, metav1.UpdateOptions{})
	require.NoError(t, err)
	check(http.MethodPost, eventPath, event, stock)

	leases, err := schemas.Get(ctx, prefix+"-leader-election", metav1.GetOptions{})
	require.NoError(t, err)
	site := &flowv1.FlowSchema{ObjectMeta: metav1.ObjectMeta{Name: "site-leases"}, Spec: leases.Spec}
	site.Spec.MatchingPrecedence = 700
	site.Spec.PriorityLevelConfiguration.Name = "workload-low"
	_, err = schemas.Create(ctx, site, metav1.CreateOptions{})
	require.NoError(t, err)
	check(http.MethodPost, leasePath, lease, site.Name)
}
