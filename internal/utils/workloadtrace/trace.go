// SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package workloadtrace records opt-in scheduling diagnostics without API writes.
package workloadtrace

import (
	"encoding/json"
	"log"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/SlinkyProject/slurm-bridge/internal/wellknown"
)

const Annotation = wellknown.SchedulerPrefix + "trace"

var logger = log.New(os.Stderr, "WORKLOAD_TRACE ", 0)

// Enabled reports whether the Pod has opted in to phase tracing.
func Enabled(pod *corev1.Pod) bool {
	return pod != nil && pod.Annotations[Annotation] == "true"
}

// Emit deliberately uses the standard logger so an explicitly traced workload
// remains observable when the controller's ordinary log level is error.
// Repeated stages are retained: the analyzer distinguishes retries and job IDs.
func Emit(pod *corev1.Pod, stage string, fields ...any) {
	if !Enabled(pod) {
		return
	}
	workload := pod.Name
	if pod.Spec.SchedulingGroup != nil && pod.Spec.SchedulingGroup.PodGroupName != nil {
		workload = *pod.Spec.SchedulingGroup.PodGroupName
	}
	record := map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "stage": stage,
		"namespace": pod.Namespace, "workload": workload, "pod": pod.Name, "podUID": string(pod.UID),
		"jobID": pod.Labels[wellknown.LabelExternalJobId]}
	for i := 0; i+1 < len(fields); i += 2 {
		if key, ok := fields[i].(string); ok {
			record[key] = fields[i+1]
		}
	}
	if data, err := json.Marshal(record); err == nil {
		logger.Printf("%s", data)
	}
}
