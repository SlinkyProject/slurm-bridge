// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package slurmbridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/wait"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"k8s.io/klog/v2"
	fwk "k8s.io/kube-scheduler/framework"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/dynamicresources"
	"k8s.io/kubernetes/pkg/scheduler/util/assumecache"
	"k8s.io/utils/ptr"
	kubeclient "sigs.k8s.io/controller-runtime/pkg/client"
	kubefake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	nodeutils "github.com/SlinkyProject/slurm-bridge/internal/controller/node/utils"
	"github.com/SlinkyProject/slurm-bridge/internal/features"
	"github.com/SlinkyProject/slurm-bridge/internal/scheduler/plugins/slurmbridge/slurmcontrol"
	"github.com/SlinkyProject/slurm-bridge/internal/wellknown"
)

type nodeIndexTestHandle struct {
	fwk.Handle
	factory    informers.SharedInformerFactory
	draManager fwk.SharedDRAManager
}

func (h *nodeIndexTestHandle) SharedInformerFactory() informers.SharedInformerFactory {
	return h.factory
}

func (h *nodeIndexTestHandle) SharedDRAManager() fwk.SharedDRAManager { return h.draManager }

func (h *nodeIndexTestHandle) KubeConfig() *rest.Config {
	return &rest.Config{Host: "https://kubernetes.test", Transport: kubeRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("unexpected Kubernetes request: %s", req.URL)
	})}
}

func TestNewInitializesIndexes(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.GenericWorkload, false)
	var lists atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/slurm/v0.0.44/nodes/" {
			_, _ = io.WriteString(w, `{"nodes":[{"name":"node1","partitions":["batch"]}]}`)
			return
		}
		if r.URL.Path != "/slurm/v0.0.44/jobs/" {
			t.Errorf("unexpected Slurm request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		lists.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jobs":[{"job_id":7,"admin_comment":"{\"pods\":\"ns/pod/pod-uid\"}","job_state":["RUNNING"]}]}`)
	}))
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("test-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SLURM_JWT_FILE", tokenFile)
	originalConfigFile := ConfigFile
	t.Cleanup(func() { ConfigFile = originalConfigFile })
	ConfigFile = filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(ConfigFile, []byte("schedulerName: slurm-bridge\nslurmRestApi: "+server.URL+"\nmcsLabel: test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	factory := informers.NewSharedInformerFactory(fake.NewClientset(), 0)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	claims := assumecache.NewAssumeCache(klog.Background(), factory.Resource().V1().ResourceClaims().Informer(), "claims", "", nil)
	draManager := dynamicresources.NewDRAManager(ctx, claims, nil, factory)
	plugin, err := New(ctx, nil, &nodeIndexTestHandle{factory: factory, draManager: draManager})
	if err != nil {
		t.Fatal(err)
	}
	if plugin.(*SlurmBridge).kubeNodeIndex == nil {
		t.Fatal("indexed lookup is not configured")
	}
	if _, registered := factory.Core().V1().Nodes().Informer().GetIndexer().GetIndexers()[nodeutils.IndexFieldSlurmNodeName]; !registered {
		t.Fatal("Node index is not registered")
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "pod", UID: "pod-uid"}}
	sb := plugin.(*SlurmBridge)
	if sb.claimTracker != draManager.ResourceClaims() {
		t.Fatal("shared claim tracker is not configured")
	}
	if lists.Load() != 0 {
		t.Fatal("standby scheduler started polling jobs")
	}
	sb.allocationObserver.start()
	if err := wait.PollUntilContextCancel(ctx, time.Millisecond, true, func(context.Context) (bool, error) {
		if !sb.allocationObserver.jobs.HasStarted() {
			return false, nil
		}
		return sb.allocationObserver.jobs.HasSynced()
	}); err != nil {
		t.Fatal(err)
	}
	jobs, err := plugin.(*SlurmBridge).slurmControl.GetJobsForPods(ctx, pod)
	if err != nil {
		t.Fatalf("initial job lookup: %v", err)
	}
	if job, ok := slurmcontrol.JobForPod(*jobs, pod); !ok || job.JobId != 7 {
		t.Fatalf("initial job lookup = %v, want job 7", jobs)
	}
	if got := lists.Load(); got != 1 {
		t.Fatalf("initial Slurm lists = %d, want 1", got)
	}
	nodes, err := sb.slurmControl.GetNodeNames(ctx, ptr.To("batch"))
	if err != nil || len(nodes) != 1 || nodes[0] != "node1" {
		t.Fatalf("initial node lookup = %v, %v; want node1", nodes, err)
	}
}

// testKubeNodeIndex seeds a synchronized index from existing scheduler fixtures.
// The informer lifecycle itself is exercised in TestIndexedSlurmToKubeNodes.
func testKubeNodeIndex(t *testing.T, reader kubeclient.Reader) *kubeNodeNameIndex {
	t.Helper()
	nodes := &corev1.NodeList{}
	if err := reader.List(t.Context(), nodes); err != nil {
		t.Fatal(err)
	}
	factory := informers.NewSharedInformerFactory(fake.NewClientset(), 0)
	index, err := newKubeNodeNameIndex(factory.Core().V1().Nodes().Informer())
	if err != nil {
		t.Fatal(err)
	}
	for i := range nodes.Items {
		if err := index.index.Add(&nodes.Items[i]); err != nil {
			t.Fatal(err)
		}
	}
	index.hasSynced = func() bool { return true }
	return index
}

func TestIndexedSlurmToKubeNodes(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
		Name: "worker-a", Labels: map[string]string{wellknown.LabelSlurmNodeName: "cn1"},
	}}
	cs := fake.NewClientset(node, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-b"}})
	factory := informers.NewSharedInformerFactory(cs, 0)
	informer := factory.Core().V1().Nodes().Informer()
	index, err := newKubeNodeNameIndex(informer)
	if err != nil {
		t.Fatal(err)
	}
	// Profiles share an informer, so registering the same index again is valid.
	if _, err := newKubeNodeNameIndex(informer); err != nil {
		t.Fatal(err)
	}
	if _, err := index.lookup(ctx, []string{"cn1"}); err == nil {
		t.Fatal("unsynced lookup succeeded")
	}
	factory.Start(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), informer.HasSynced) {
		t.Fatal("node informer did not sync")
	}
	cs.ClearActions()
	got, err := index.lookup(ctx, []string{"cn1", "worker-b", "cn1"})
	if err != nil || !got.Equal(sets.New("worker-a", "worker-b")) {
		t.Fatalf("lookup = %v, %v", got, err)
	}
	// Exact Kubernetes names remain valid even when the Node has a Slurm alias.
	got, err = index.lookup(ctx, []string{"worker-a"})
	if err != nil || !got.Equal(sets.New("worker-a")) {
		t.Fatalf("name fallback = %v, %v", got, err)
	}
	if _, err := index.lookup(ctx, []string{"missing"}); !errors.Is(err, ErrorNoKubeNodeMatch) {
		t.Fatalf("missing node error = %v", err)
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if _, err := index.lookup(canceled, []string{"cn1"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup error = %v", err)
	}

	eventually := func(check func() bool) {
		t.Helper()
		if err := wait.PollUntilContextTimeout(ctx, 10*time.Millisecond, 5*time.Second, true,
			func(context.Context) (bool, error) { return check(), nil }); err != nil {
			t.Fatal(err)
		}
	}
	updated := node.DeepCopy()
	updated.Labels[wellknown.LabelSlurmNodeName] = "cn2"
	if _, err := cs.CoreV1().Nodes().Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(func() bool {
		_, oldErr := index.lookup(ctx, []string{"cn1"})
		got, err := index.lookup(ctx, []string{"cn2"})
		return errors.Is(oldErr, ErrorNoKubeNodeMatch) && err == nil && got.Has("worker-a")
	})

	duplicate := updated.DeepCopy()
	duplicate.Name = "worker-c"
	if _, err := cs.CoreV1().Nodes().Create(ctx, duplicate, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(func() bool {
		_, err := index.lookup(ctx, []string{"cn2"})
		return err != nil && strings.Contains(err.Error(), "multiple Kubernetes nodes")
	})
	if err := cs.CoreV1().Nodes().Delete(ctx, "worker-a", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(func() bool {
		got, err := index.lookup(ctx, []string{"cn2"})
		_, deletedErr := index.lookup(ctx, []string{"worker-a"})
		return err == nil && got.Equal(sets.New("worker-c")) && errors.Is(deletedErr, ErrorNoKubeNodeMatch)
	})
	// Removing an alias restores the Node's own name as its indexed Slurm name.
	unlabeled := duplicate.DeepCopy()
	delete(unlabeled.Labels, wellknown.LabelSlurmNodeName)
	if _, err := cs.CoreV1().Nodes().Update(ctx, unlabeled, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(func() bool {
		_, aliasErr := index.lookup(ctx, []string{"cn2"})
		got, err := index.lookup(ctx, []string{"worker-c"})
		return errors.Is(aliasErr, ErrorNoKubeNodeMatch) && err == nil && got.Equal(sets.New("worker-c"))
	})
	for _, action := range cs.Actions() {
		if action.GetVerb() == "get" || action.GetVerb() == "list" {
			t.Fatalf("unexpected live node read after informer sync: %s", action.GetVerb())
		}
	}
}

func TestCachedSlurmNodeName(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker", Labels: map[string]string{wellknown.LabelSlurmNodeName: "cn1"}}}
	reader := kubefake.NewClientBuilder().WithObjects(node).Build()
	index := testKubeNodeIndex(t, reader)
	if got, err := index.slurmName("worker"); err != nil || got != "cn1" {
		t.Fatalf("lookup=%q,%v", got, err)
	}
	changed := node.DeepCopy()
	changed.Labels[wellknown.LabelSlurmNodeName] = "cn2"
	if err := index.index.Update(changed); err != nil {
		t.Fatal(err)
	}
	if got, err := index.slurmName("worker"); err != nil || got != "cn2" {
		t.Fatalf("updated lookup=%q,%v", got, err)
	}
	if err := index.index.Delete(changed); err != nil {
		t.Fatal(err)
	}
	if _, err := index.slurmName("worker"); !apierrors.IsNotFound(err) {
		t.Fatalf("deleted node: %v", err)
	}
	index.hasSynced = func() bool { return false }
	if _, err := index.slurmName("worker"); err == nil {
		t.Fatal("unsynced cache accepted")
	}
}
