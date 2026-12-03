// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package scheduler

import (
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	schedulinglisters "k8s.io/client-go/listers/scheduling/v1beta1"
	"k8s.io/client-go/tools/events"
	"k8s.io/klog/v2"
)

// kube-scheduler v1.37 can wrap a PlacementFeasible failure when reporting it
// for a placement or propagating it to a Pod. Each pattern consumes one prefix.
var gangFailureWrappers = []string{
	`pod group is unschedulable, `,
	`0/[1-9][0-9]* placements are available, first placement status: `,
}

// TODO: Have kube-scheduler record gang failures on the PodGroup upstream,
// where it still knows which Pods failed individually.
var gangSizeFailure = regexp.MustCompile(`^(?:` + strings.Join(gangFailureWrappers, "|") + `)*` +
	`minCount \([0-9]+\) cannot be satisfied: [0-9]+ scheduled, [0-9]+ remaining(?:, .*)?$`)

// The framework repeats a gang-size failure for each remaining Pod. Refer those
// events to the group so the existing broadcaster aggregates them into a series.
// Keep specific Pod failures, including the cause of a failed gang, on the Pod.
type gangEventRecorder struct {
	events.EventRecorderLogger
	groups     schedulinglisters.PodGroupLister
	apiVersion string
}

func newGangEventRecorder(recorder events.EventRecorderLogger, groups schedulinglisters.PodGroupLister, apiVersion string) events.EventRecorderLogger {
	return &gangEventRecorder{EventRecorderLogger: recorder, groups: groups, apiVersion: apiVersion}
}

func (r *gangEventRecorder) WithLogger(logger klog.Logger) events.EventRecorderLogger {
	copy := *r
	copy.EventRecorderLogger = r.EventRecorderLogger.WithLogger(logger)
	return &copy
}

func (r *gangEventRecorder) Eventf(regarding, related runtime.Object, eventType, reason, action, note string, args ...interface{}) {
	pod, ok := regarding.(*corev1.Pod)
	if ok && eventType == corev1.EventTypeWarning && reason == "FailedScheduling" && action == "Scheduling" && related == nil &&
		pod.Spec.SchedulingGroup != nil && pod.Spec.SchedulingGroup.PodGroupName != nil && len(args) == 0 && gangSizeFailure.MatchString(note) {
		group, err := r.groups.PodGroups(pod.Namespace).Get(*pod.Spec.SchedulingGroup.PodGroupName)
		if err == nil && group.UID != "" && group.Spec.SchedulingPolicy.Gang != nil && group.DeletionTimestamp == nil {
			regarding = &corev1.ObjectReference{
				APIVersion: r.apiVersion, Kind: "PodGroup",
				Namespace: group.Namespace, Name: group.Name, UID: group.UID,
			}
			// The series spans retries, and the unmet requirement can belong to a parent group.
			note = "A gang scheduling requirement blocked pods in this group."
		}
	}
	r.EventRecorderLogger.Eventf(regarding, related, eventType, reason, action, note, args...)
}
