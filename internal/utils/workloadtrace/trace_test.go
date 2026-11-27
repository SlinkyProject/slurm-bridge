// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package workloadtrace

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func TestOptInConcurrentRecords(t *testing.T) {
	var output bytes.Buffer
	previous := logger.Writer()
	logger.SetOutput(&output)
	t.Cleanup(func() { logger.SetOutput(previous) })
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "member", Namespace: "probe", UID: "uid", Annotations: map[string]string{}}, Spec: corev1.PodSpec{SchedulingGroup: &corev1.PodSchedulingGroup{PodGroupName: ptr.To("gang")}}}
	Emit(nil, "ignored")
	Emit(pod, "ignored")
	if output.Len() != 0 {
		t.Fatal("untraced workload emitted a record")
	}
	pod.Annotations[Annotation] = "true"
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() { Emit(pod, "bind-complete", "jobID", 17) })
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 64 {
		t.Fatalf("got %d records", len(lines))
	}
	for _, line := range lines {
		_, data, ok := strings.Cut(line, "WORKLOAD_TRACE ")
		if !ok {
			t.Fatal(line)
		}
		var r map[string]any
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			t.Fatal(err)
		}
		if r["workload"] != "gang" || r["podUID"] != "uid" || r["jobID"] != float64(17) || r["stage"] != "bind-complete" {
			t.Fatal(r)
		}
		if _, err := time.Parse(time.RFC3339Nano, r["at"].(string)); err != nil {
			t.Fatal(err)
		}
	}
	if len(pod.Annotations) != 1 || len(pod.Labels) != 0 {
		t.Fatal("trace mutated Pod metadata")
	}
}
