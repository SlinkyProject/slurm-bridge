# Built-in Workload

## Table of Contents

<!-- mdformat-toc start --slug=github --no-anchors --maxlevel=6 --minlevel=1 -->

- [Built-in Workload](#built-in-workload)
  - [Table of Contents](#table-of-contents)
  - [Overview](#overview)
  - [Field handling](#field-handling)

<!-- mdformat-toc end -->

## Overview

Creating a `scheduling.k8s.io` Workload does not submit a Slurm job. Slurm
Bridge determines allocations from Pods and their
[runtime PodGroups](podgroup.md). It reads the Workload only for legacy Slurm
annotation defaults.

## Field handling

| Workload field                                                  | How Slurm Bridge uses it                                                                                                                                                                            |
| --------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `metadata.name`, `metadata.namespace`                           | The bridge looks up the Workload named by the PodGroup's `spec.workloadRef.workloadName` in the same namespace. If the Workload is missing, scheduling continues with the other annotation sources. |
| `metadata.annotations`                                          | Reading top-level `slurmjob.slinky.slurm.net/*` annotations from the Workload is deprecated. Place them on the Pod template. Pod values take precedence.                                            |
| `spec.controllerRef`                                            | Ignored. The bridge follows Pod owner references to find the controller.                                                                                                                            |
| `spec.podGroupTemplates[]`, `spec.compositePodGroupTemplates[]` | Ignored. The bridge reads scheduling policy and group membership from runtime objects.                                                                                                              |

See the [Kubernetes 1.38 WorkloadSpec][workload-spec] for field definitions and
[annotation resolution](workload.md#resolution-rules) for legacy precedence.

<!-- Links -->

[workload-spec]: https://github.com/kubernetes/api/blob/v0.38.0-rc.0/scheduling/v1beta1/types.go#L133
