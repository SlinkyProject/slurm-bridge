# Jobs

## Table of Contents

<!-- mdformat-toc start --slug=github --no-anchors --maxlevel=6 --minlevel=1 -->

- [Jobs](#jobs)
  - [Table of Contents](#table-of-contents)
  - [Overview](#overview)
  - [Field handling](#field-handling)
  - [Deadlines](#deadlines)
  - [Gang retries and completion](#gang-retries-and-completion)
  - [Suspension and recovery](#suspension-and-recovery)

<!-- mdformat-toc end -->

## Overview

The Kubernetes Job controller creates Pods and tracks their completion. Slurm
Bridge requests resources for each Pod that uses its scheduler. For example, a
Job with `parallelism: 2` and `completions: 3` can run two Pods concurrently.
With Basic scheduling and three successful Pods, Slurm sees three independent
allocations over the life of the Job. With a native Gang PodGroup, the submitted
members share an allocation.

## Field handling

The fields below follow the Kubernetes 1.38 [JobSpec][job-spec] and
[JobStatus][job-status] definitions.

| Job field                                                                 | Effect on scheduling and allocation                                                                                                                                                                                                                                                                                                                          |
| ------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `metadata.annotations`                                                    | Reading top-level `slurmjob.slinky.slurm.net/*` annotations from the Job is deprecated. Move them to `spec.template.metadata.annotations`, where they take precedence.                                                                                                                                                                                       |
| `spec.parallelism`, `spec.completions`, `spec.completionMode`             | Kubernetes sets concurrency, counts completions, and assigns indexes for Indexed Jobs. Scaling changes which Pods need allocations. Membership of a submitted gang is fixed.                                                                                                                                                                                 |
| `spec.template`                                                           | Pod resource requests and limits, including supported devices, determine the Slurm request. Set the scheduler on the Pod template and put Slurm annotations in `spec.template.metadata.annotations`.                                                                                                                                                         |
| `spec.scheduling`                                                         | With `WorkloadWithJob` enabled, the Job controller expresses Basic or Gang policy through a runtime PodGroup. The bridge applies the group's policy and quorum. Nonempty group topology constraints and shared resource claims make its Pods unschedulable. The bridge has no Slurm mapping for group disruption mode. See [Built-in PodGroup](podgroup.md). |
| `spec.activeDeadlineSeconds`                                              | Kubernetes enforces the deadline across all Pods and retries. For ordinary Job Pods, the bridge also uses it as the default Slurm [time limit](#deadlines).                                                                                                                                                                                                  |
| `spec.backoffLimit`, `spec.backoffLimitPerIndex`, `spec.maxFailedIndexes` | Kubernetes counts failures across the Job or per index. Exceeding `maxFailedIndexes` terminates remaining Pods. A permitted retry can still wait for [gang quorum](#gang-retries-and-completion).                                                                                                                                                            |
| `spec.podFailurePolicy`, `spec.successPolicy`                             | The Job controller matches exit codes and Pod conditions to failure actions, and evaluates successful indexes. With the Kubernetes 1.38 `PodFailurePolicyName` gate, a named `FailJob` rule appears in the failure message. Meeting the success policy or matching a `FailJob` rule terminates remaining Pods.                                               |
| `spec.suspend`, `spec.podReplacementPolicy`                               | Suspending a Job deletes its active Pods. Replacement policy controls when Kubernetes creates a new Pod. A new Pod cannot take a departed member's place in a submitted allocation.                                                                                                                                                                          |
| `spec.selector`, `spec.manualSelector`, `spec.managedBy`                  | These control Job membership and controller ownership in Kubernetes. The bridge uses the Pod's controller owner reference to find the Job.                                                                                                                                                                                                                   |
| `spec.ttlSecondsAfterFinished`, `status`                                  | Kubernetes records conditions, indexes and Pod counts, and handles TTL deletion. The bridge can release finished Pods' allocations before the Job object is deleted.                                                                                                                                                                                         |

## Deadlines

The Kubernetes Job controller terminates active Pods and fails the Job with
`DeadlineExceeded` when `spec.activeDeadlineSeconds` expires.

For ordinary Job Pods, including JobSet child Jobs and standalone Basic
PodGroups, the bridge uses a positive Job deadline as each allocation's time
limit, rounded up to whole minutes. A 90-second Job requests two minutes from
Slurm for each Pod, even for a retry near the end of the Job. Native Gang
PodGroups skip this translation.

To set a Slurm time limit explicitly, put `slurmjob.slinky.slurm.net/timelimit`
in `spec.template.metadata.annotations`. Its value overrides the derived limit.

## Gang retries and completion

Slurm Bridge records the member Pod UIDs when it submits a gang. For example, in
a four-index Job with `minCount: 4`, three indexes can succeed and one can fail.
Even if the Job has retries left, the replacement has a new UID. It waits for
the old allocation to finish, then needs four eligible Pods for a new
allocation. With only one index left to run, the Job can stay pending.

`podFailurePolicy` actions such as `Ignore` and `Count` affect the retry budget.
`FailIndex` stops retries for that index. `podReplacementPolicy` controls when a
replacement appears. `TerminatingOrFailed` can create it while the old Pod is
terminating, and `Failed` waits for a terminal failure. Both require a new
allocation. A Job with `podFailurePolicy` uses `Failed`.

When `successPolicy` is met, a `FailJob` rule matches, or a Job-wide failure
limit is exceeded, Kubernetes terminates the Job's remaining Pods. A
single-component gang keeps its full Slurm allocation while any bound member is
still active. In a running heterogeneous Slurm job, the bridge can release a
finished nonzero component while other components continue running.

## Suspension and recovery

Suspending a Job deletes its active Pods. If two Jobs share a gang allocation,
bound Pods from the other Job can keep the allocation running. The bridge
cancels a pending allocation once all its member Pods have finished or been
deleted, or are marked for deletion before binding. On resume, Kubernetes resets
the Job's deadline clock and creates new Pods. A resumed gang must meet quorum
again for a fresh allocation.

If Slurm preempts a running allocation, the bridge deletes its non-terminal
bound Pods. Under the default Job failure policy this can consume a retry, so a
Job with `backoffLimit: 0` can fail on its first preemption. A container restart
within the same Pod keeps its allocation. See
[Workload preemption](workload.md#workload-preemption) and
[scale-down and resource release](workload.md#scale-down-and-resource-release).

<!-- Links -->

[job-spec]: https://github.com/kubernetes/api/blob/v0.38.0-rc.0/batch/v1/types.go#L331
[job-status]: https://github.com/kubernetes/api/blob/v0.38.0-rc.0/batch/v1/types.go#L596
