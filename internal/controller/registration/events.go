// SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
// SPDX-License-Identifier: Apache-2.0

package registration

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/SlinkyProject/slurm-bridge/internal/utils/slurmjob"
)

const registrationEventReminder = 5 * time.Minute

type jobEventKey struct {
	Request
	jobID int32
}

type registrationEvent struct {
	eventType, reason, message string
}

// Allocation keys serialize these calls and include object UIDs and LWS replica
// identities. Expiry permits reminders without retaining completed workloads.
func (r *Reconciler) registrationEvent(key Request, eventType, reason, message string) {
	r.recordEvent(key, 0, eventType, reason, message)
}

func (r *Reconciler) recordEvent(key Request, jobID int32, eventType, reason, message string) {
	if r.eventRecorder == nil {
		return
	}
	ref := &corev1.ObjectReference{APIVersion: "v1", Kind: key.Kind, Namespace: key.Namespace, Name: key.Name, UID: key.UID}
	if key.Kind != "Pod" {
		typeMeta, err := r.typeMeta(key)
		if err != nil {
			return
		}
		ref.APIVersion = typeMeta.APIVersion
	}
	if key.ReplicaHash != "" {
		message = fmt.Sprintf("Replica %s: %s", key.ReplicaHash, message)
	}
	historyKey := jobEventKey{key, jobID}
	event := registrationEvent{eventType, reason, message}
	if previous, found := r.eventHistory.Get(historyKey); found && previous == event {
		return
	}
	r.eventHistory.Set(historyKey, event, registrationEventReminder)
	r.eventRecorder.Eventf(ref, eventType, reason, "%s", message)
}

// reportPendingReason surfaces why Slurm keeps a job pending, such as
// AssocGrpGRES, on the allocation's object.
func (r *Reconciler) reportPendingReason(key Request, job slurmjob.RegisteredJob) {
	record := job.Record
	if !job.Pending || record == nil {
		return
	}
	reason := ptr.Deref(record.StateReason, "")
	switch reason {
	// Bridge registers every allocation held until eligibility is updated, so a
	// hold reason says nothing about why Slurm is not starting the job.
	case "", "None", "JobHeldUser", "JobHeldAdmin":
		return
	case "BadConstraints":
		r.reportBadConstraints(key, job)
		return
	}
	message := fmt.Sprintf("Slurm job %d is pending: %s", job.JobId, reason)
	if description := ptr.Deref(record.StateDescription, ""); description != "" {
		message += ": " + description
	}
	r.recordEvent(key, job.JobId, corev1.EventTypeNormal, "SlurmPending", message)
}

func (r *Reconciler) reportBadConstraints(key Request, job slurmjob.RegisteredJob) {
	record := job.Record
	message := fmt.Sprintf("Slurm job %d is pending: BadConstraints", job.JobId)
	if description := ptr.Deref(record.StateDescription, ""); description != "" {
		message += ": " + description
	}
	if count := record.NodeCount; count != nil && ptr.Deref(count.Set, false) && count.Number != nil {
		message += fmt.Sprintf(", nodes=%d", *count.Number)
	}
	if size := ptr.Deref(record.SegmentSize, 0); size > 0 {
		message += fmt.Sprintf(", segment=%d", size)
	}
	r.recordEvent(key, job.JobId, corev1.EventTypeWarning, "SlurmBadConstraints", message)
}

func (r *Reconciler) clearRegistrationEvent(key Request) {
	if r.eventHistory != nil {
		r.eventHistory.Delete(jobEventKey{key, 0})
	}
}

func (r *Reconciler) registrationReadEvent(key Request, err error) (reconcile.Result, error) {
	result, retryErr := registrationReadResult(err)
	if err != nil {
		if retryErr == nil {
			r.registrationEvent(key, corev1.EventTypeNormal, "WaitingForMembers", err.Error())
		} else {
			r.registrationEvent(key, corev1.EventTypeWarning, "SlurmRegistrationFailed", err.Error())
		}
	}
	return result, retryErr
}
