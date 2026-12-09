# Built-in PodGroup

## Table of Contents

<!-- mdformat-toc start --slug=github --no-anchors --maxlevel=6 --minlevel=1 -->

- [Built-in PodGroup](#built-in-podgroup)
  - [Table of Contents](#table-of-contents)
  - [Overview](#overview)
  - [Field handling](#field-handling)
  - [Upgrading from Kubernetes 1.36 to 1.37](#upgrading-from-kubernetes-136-to-137)

<!-- mdformat-toc end -->

## Overview

See [Workloads](workload.md) for shared scheduler and resource configuration.

`slurm-bridge` supports built-in Workload and PodGroup APIs on Kubernetes **1.36
and 1.37**. Enable the **`GenericWorkload`** feature gate and the API version
for your cluster:

| Kubernetes | Workload and PodGroup `apiVersion` | Kind configuration                              |
| ---------- | ---------------------------------- | ----------------------------------------------- |
| 1.36       | `scheduling.k8s.io/v1alpha2`       | [`hack/kind-1.36.yaml`](../hack/kind-1.36.yaml) |
| 1.37       | `scheduling.k8s.io/v1beta1`        | [`hack/kind.yaml`](../hack/kind.yaml)           |

Helm discovers native scheduling support on each install and upgrade. On
Kubernetes 1.36 or newer it enables `GenericWorkload` when discovery advertises
both Workload and PodGroup in the same supported API version. On 1.37 or newer
it also enables `CompositePodGroup` and its `TopologyAwareWorkloadScheduling`
prerequisite when the cluster serves
`scheduling.k8s.io/v1alpha3/CompositePodGroup`. The release notes show the
selected mode.

For offline renders, supply the kinds your cluster serves, for example:

```sh
helm template slurm-bridge ./helm/slurm-bridge --kube-version 1.36.0 \
  --api-versions scheduling.k8s.io/v1alpha2/Workload \
  --api-versions scheduling.k8s.io/v1alpha2/PodGroup
```

Explicit booleans under `scheduler.featureGates` override discovery. To require
composites in an offline deployment, set both `GenericWorkload=true` and
`CompositePodGroup=true` and supply the target Kubernetes version. To use
ordinary native groups only, set `CompositePodGroup=false`. Setting
`GenericWorkload=false` disables both modes.

When native scheduling is enabled, the scheduler verifies the Workload and
PodGroup APIs at startup, preferring `v1beta1` over `v1alpha2`. Its client
converts alpha objects and status conditions to the scheduler's beta types and
converts status writes back to the served version. Standalone binaries default
to enabled. On clusters without the APIs, pass
`--scheduler-feature-gates=GenericWorkload=false`. The scheduler then skips
Workload discovery and registration. Pods that reference a built-in PodGroup
through `spec.schedulingGroup.podGroupName` are rejected with a clear scheduling
failure before Slurm operations. Ordinary Pods, Jobs, JobSets, LeaderWorkerSets,
and scheduler-plugins PodGroups retain their existing behavior when they do not
reference a built-in PodGroup.

For local Kubernetes 1.35 testing, use the `kubernetes-1-35` Skaffold profile.
The CI matrix's `KUBERNETES_VERSION=v1.35.x` environment setting activates this
profile automatically.

After slurm-bridge assigns nodes to the gang, it sets `PodGroupScheduled=True`
on 1.36 or `PodGroupInitiallyScheduled=True` on 1.37. These conditions record
gang admission, independently of Job completion.

A [**Workload**][workload-api] defines **`podGroupTemplates`** (gang or basic
scheduling). Workload controllers create runtime **`PodGroup`** objects from
those templates. Pods opt in with **`spec.schedulingGroup.podGroupName`**
pointing at their **`PodGroup`**. For a **Gang** policy, `slurm-bridge` groups
pods by scheduling group and applies the same external-job flow as other
co-scheduled workload types, including the `minCount` check.

For a **Basic** policy, pods follow their normal owner-based scheduling path.
Jobs and standalone Pods receive independent Slurm allocations, while
LeaderWorkerSets retain their existing group scheduling. PodGroup and Workload
annotations still apply with the precedence described below. This also covers
the Basic PodGroups that Kubernetes 1.37 creates automatically for ordinary Jobs
when `WorkloadWithJob` is enabled: completed or failed sibling Pods do not
increase the allocation requested for the next Job Pod.

Example manifest excerpts for Kubernetes **1.37**:

```yaml
apiVersion: scheduling.k8s.io/v1beta1
kind: Workload
metadata:
  name: training-workload
spec:
  controllerRef:
    apiGroup: batch
    kind: Job
    name: training-job
  podGroupTemplates:
    - name: workers
      schedulingPolicy:
        gang:
          minCount: 2
---
apiVersion: scheduling.k8s.io/v1beta1
kind: PodGroup
metadata:
  name: training-job-workers
spec:
  workloadRef:
    workloadName: training-workload
    templateName: workers
  schedulingPolicy:
    gang:
      minCount: 2
---
apiVersion: batch/v1
kind: Job
metadata:
  name: training-job
spec:
  template:
    metadata:
      annotations:
        slurmjob.slinky.slurm.net/job-name: training-job
        slurmjob.slinky.slurm.net/timelimit: "5"
    spec:
      schedulerName: slurm-bridge-scheduler
      schedulingGroup:
        podGroupName: training-job-workers
```

For Kubernetes **1.36**, set `apiVersion: scheduling.k8s.io/v1alpha2` on both
the Workload and PodGroup, and replace the PodGroup's `spec.workloadRef` with
`spec.podGroupTemplateRef`:

```yaml
spec:
  podGroupTemplateRef:
    workload:
      workloadName: training-workload
      podGroupTemplateName: workers
```

Keep `spec.schedulingPolicy` and the Job's
`spec.template.spec.schedulingGroup.podGroupName` unchanged. The complete
manifests in
[`hack/examples/workload/`](https://github.com/SlinkyProject/slurm-bridge/tree/main/hack/examples/workload)
use this 1.36 form.

Ref: [Workload API][workload-api]

To override Slurm submission parameters, add optional
`slurmjob.slinky.slurm.net/*` annotations to the Pod template of the selected
controller (**Job** or **JobSet**). Pods in one gang must carry matching
annotations. Without them, the Slurm job name for a Gang policy defaults to the
**PodGroup object name** (not the Workload name); Basic policies retain the
normal workload's naming behavior. The partition defaults to the scheduler
configuration. See [Annotations](workload.md#annotations) for the full key list.

In the example above, the PodGroup is named `training-job-workers` but the Job's
Pod template sets `slurmjob.slinky.slurm.net/job-name: training-job`, so Slurm
receives **`training-job`**. For per-gang names, give each gang's Pod template
its own `job-name`.

Annotations on the Workload, runtime PodGroup, or selected controller metadata
are deprecated. They still apply as defaults, in the order **selected controller
-> PodGroup -> Workload**, and Pod annotations override all of them; see
[Resolution rules](workload.md#resolution-rules). Move them to the Pod template.

A Workload may define several `podGroupTemplates`, each producing a runtime
PodGroup. Each gang submits a separate Slurm external job, with a distinct job
ID on its Pods.

## Field handling

| PodGroup field                        | How Slurm-bridge uses it                                                                                                              |
| ------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------- |
| `metadata.name`                       | Default Slurm job name for a gang.                                                                                                    |
| `metadata.annotations`                | Deprecated source of Slurm job defaults. Set [Slurm job annotations](workload.md#annotations) on the Pods through their Pod template. |
| `spec.schedulingPolicy.gang.minCount` | Quorum for gang scheduling. The gang needs at least this many Pods.                                                                   |
| `spec.schedulingPolicy.gang`          | Groups Pods into a single Slurm job, subject to any parent CompositePodGroup policy.                                                  |
| `spec.schedulingPolicy.basic`         | Uses the normal owner-based scheduling path for each Pod, subject to any parent CompositePodGroup policy.                             |
| `spec.workloadRef`                    | Reads default Slurm job annotations from the referenced Workload on Kubernetes 1.37. This annotation lookup is deprecated.            |
| `spec.podGroupTemplateRef`            | Reads default Slurm job annotations from the referenced Workload on Kubernetes 1.36. This annotation lookup is deprecated.            |
| `spec.parentCompositePodGroupName`    | Used when building a CompositePodGroup hierarchy and checking readiness.                                                              |
| `spec.schedulingConstraints.topology` | A nonempty value prevents the bridge from scheduling the group. Use Slurm partitions or constraints for placement.                    |
| `spec.resourceClaims`                 | A nonempty value prevents the bridge from scheduling the group. Request devices through DeviceClass extended resources on Pods.       |
| `spec.disruptionMode`                 | Unused by Slurm-bridge.                                                                                                               |
| `spec.priorityClassName`              | Unused by Slurm-bridge.                                                                                                               |
| `spec.priority`                       | Unused by Slurm-bridge.                                                                                                               |
| `spec.preemptionPolicy`               | Unused by Slurm-bridge.                                                                                                               |
| `status.conditions`                   | Records the PodGroup's scheduling status.                                                                                             |
| `status.resourceClaimStatuses`        | Unused by Slurm-bridge.                                                                                                               |

Once a gang meets quorum, Slurm-bridge sizes the job for the eligible pending
Pods present at submission. Each submission fixes the job's size and membership.

On Kubernetes 1.36, `minCount` is immutable. On Kubernetes 1.37, Slurm-bridge
uses the updated quorum on subsequent checks. Lowering it can make a waiting
gang eligible for submission. Raising it above the size of a submitted batch can
trigger cancellation if the scheduler rechecks the batch and confirms the
shortfall. See
[Scaling and failure behavior](workload.md#scaling-and-failure-behavior).

## Upgrading from Kubernetes 1.36 to 1.37

Kubernetes 1.37 does not serve `scheduling.k8s.io/v1alpha2`, so Workloads and
PodGroups created on 1.36 are not available after the upgrade. A Pod's
`spec.schedulingGroup.podGroupName` cannot change. Running Pods keep running
with their Slurm jobs. Pending Pods wait until a PodGroup with that name exists
again.

1. Before the upgrade, save the objects you want to keep:

   ```sh
   kubectl get workloads.scheduling.k8s.io,podgroups.scheduling.k8s.io \
     --all-namespaces --output yaml > workloads-v1alpha2.yaml
   ```

1. Upgrade the cluster. Enable `scheduling.k8s.io/v1beta1` and the
   `GenericWorkload` gate, as in [`hack/kind.yaml`](../hack/kind.yaml).

1. Restart the scheduler so it discovers `v1beta1`:

   ```sh
   kubectl --namespace slurm rollout restart deployment/slurm-bridge-scheduler
   ```

1. Convert the saved objects and apply them with the same names and namespaces.
   Pending Pods then join their groups.

   - Set `apiVersion: scheduling.k8s.io/v1beta1`.
   - In PodGroups, replace
     `spec.podGroupTemplateRef.workload.{workloadName,podGroupTemplateName}`
     with `spec.workloadRef.{workloadName,templateName}`.
   - In PodGroups and in each Workload `spec.podGroupTemplates` entry, replace
     `disruptionMode: Pod` with `disruptionMode: {single: {}}` and
     `disruptionMode: PodGroup` with `disruptionMode: {all: {}}`.
   - Remove `status`, `metadata.resourceVersion`, and `metadata.uid`.

See [Scaling and failure behavior](workload.md#scaling-and-failure-behavior) for
changing gang membership and releasing allocations.

<!-- Links -->

[workload-api]: https://kubernetes.io/docs/concepts/workloads/workload-api/
