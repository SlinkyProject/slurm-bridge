# User Management in Slurm-bridge

## Table of Contents

<!-- mdformat-toc start --slug=github --no-anchors --maxlevel=6 --minlevel=1 -->

- [User Management in Slurm-bridge](#user-management-in-slurm-bridge)
  - [Table of Contents](#table-of-contents)
  - [Overview](#overview)
  - [Using Kyverno Policies with Slurm-bridge](#using-kyverno-policies-with-slurm-bridge)
    - [Overview of Kyverno](#overview-of-kyverno)
    - [Configuring Kyverno for use with Slurm-Bridge](#configuring-kyverno-for-use-with-slurm-bridge)
    - [Example Kyverno Policies for Slurm-bridge](#example-kyverno-policies-for-slurm-bridge)
    - [Automated user isolation with connection to an IDP](#automated-user-isolation-with-connection-to-an-idp)
      - [Requirements](#requirements)
      - [IDP connection script](#idp-connection-script)
      - [Kyverno MutatingPolicy to set `slurmjob.slinky.slurm.net/account` and `slurmjob.slinky.slurm.net/user-id` on the user's behalf](#kyverno-mutatingpolicy-to-set-slurmjobslinkyslurmnetaccount-and-slurmjobslinkyslurmnetuser-id-on-the-users-behalf)
      - [Kyverno ValidatingPolicy to ensure users are submitting to a specific partition](#kyverno-validatingpolicy-to-ensure-users-are-submitting-to-a-specific-partition)
  - [Tenant Quota Enforcement](#tenant-quota-enforcement)
    - [Required Slurm setup](#required-slurm-setup)
    - [What Slurm charges for a workload](#what-slurm-charges-for-a-workload)
    - [Pods without CPU or memory requests](#pods-without-cpu-or-memory-requests)
    - [Limits that were verified](#limits-that-were-verified)
    - [What Slurm limits do not cover](#what-slurm-limits-do-not-cover)
    - [Pairing with ResourceQuota](#pairing-with-resourcequota)
    - [Diagnosing a workload blocked by a limit](#diagnosing-a-workload-blocked-by-a-limit)

<!-- mdformat-toc end -->

## Overview

Slurm-bridge uses [external jobs](scheduler.md) to represent Kubernetes
workloads in Slurm for scheduling purposes. External jobs are submitted using
the JWT in the existing Secret selected by `sharedConfig.slurmJwtSecret`. The
chart does not generate this token; provision it with `scontrol` or a
slurm-operator `Token`, as shown in the [quickstart](quickstart.md). By default,
jobs use the Slurm identity authenticated by that token (the quickstart uses
`slurm`), but they may be submitted as another user by using the
`slurmjob.slinky.slurm.net/user-id` annotation.

Container users are determined by the Pod's security context and container
image. The Slurm `user-id` annotation does not change the container's runtime
user.

## Using Kyverno Policies with Slurm-bridge

### Overview of Kyverno

[Kyverno] is a cloud-native policy engine, which can be used to enforce security
policies using a Kubernetes admission controller. When running Slurm-bridge in a
multi-tenant production environment, it may be desirable to prevent unprivileged
users from modifying certain fields of Kubernetes objects, in order to prevent
users from using accounts for which they are not authorized.

### Configuring Kyverno for use with Slurm-Bridge

The admission policies below read the `user-data` ConfigMap in the workload's
namespace. Ensure that the Kyverno admission controller can read that ConfigMap.
If its existing roles do not grant access, add the following ClusterRole using
[Kyverno's role aggregation][kyverno-customize-permissions]:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: kyverno:read-slurm-user-data
  labels:
    rbac.kyverno.io/aggregate-to-admission-controller: 'true'
rules:
  - apiGroups:
      - ""
    resources:
      - configmaps
    resourceNames:
      - user-data
    verbs:
      - get
```

After applying this ClusterRole, confirm that the Kyverno admission controller's
top-level ClusterRole has successfully aggregated your new permissions:

```bash
kubectl get clusterrole kyverno:admission-controller -o yaml
```

### Example Kyverno Policies for Slurm-bridge

Below are some example Kyverno policies that can be used with Slurm-bridge.

### Automated user isolation with connection to an IDP

Kyverno policies can be used to automatically configure the annotations on
Slurm-bridge workloads based on data retrieved from an Identity Provider (IDP).
With per-user namespaces, this approach can enforce Slurm user and account
assignments. The examples below mutate and validate Pod annotations, including
controller-created Pods, so the namespace policy takes precedence over legacy
workload defaults.

The process described here uses a script to configure Kubernetes based on data
from the IDP, and a Kyverno policy to set certain Slinky annotations based on
that data.

#### Requirements

- Usernames in Slurm, Kubernetes, and the IDP should match
- Kyverno must be installed on the Kubernetes cluster
- Configure Kyverno to evaluate controller-created resources in the workload
  namespace as well as user requests, including generated Pods. Check
  `excludeGroups` and `excludeUsernames` in the Kyverno ConfigMap for the
  identities used by those controllers.

#### IDP connection script

A script should be used as an intermediary between the IDP and Kubernetes to
synchronize data about users and groups. This script should be run frequently
and automatically using a tool like cron. This script should:

- Fetch users from IDP
- Create a per-user (and/or per-group) namespace based on the users' information
  from the IDP
- Create a ConfigMap in the user's namespace with their Slurm username and
  account information. Users should not be able to modify this ConfigMap.
- Create RoleBindings to grant users permissions within their (or their groups')
  namespace

Below is an example of the ConfigMap created by the script in the user `alice`'s
namespace. The `user` and `account` fields must correspond to a valid Slurm user
and account:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: user-data
  namespace: alice-hpc
data:
  user: "alice"
  account: "slinky-dev"
  qos: "standard"
  partition: "cpu"
```

This diagram provides a visual reference for the operations of this script:

![Script Diagram](./_static/images/slurm-bridge_kyverno-script.svg)

#### Kyverno MutatingPolicy to set `slurmjob.slinky.slurm.net/account` and `slurmjob.slinky.slurm.net/user-id` on the user's behalf

A Kyverno MutatingPolicy should be created that reads the Slurm user & account
data from the ConfigMap in each user's namespace, and sets the
`slurmjob.slinky.slurm.net/user-id` and `slurmjob.slinky.slurm.net/account`
annotations on Pods created in that namespace. Because this policy sets the
Slurm user and account from the administrator-managed ConfigMap on both `CREATE`
and `UPDATE`, users cannot override those assignments for workloads covered by
the policy.

This diagram illustrates how this MutatingPolicy impacts the job submission
flow:

![Script Diagram](./_static/images/slurm-bridge_kyverno-job-flow.svg)

```yaml
apiVersion: policies.kyverno.io/v1
kind: MutatingPolicy
metadata:
  name: slinky-policies
spec:
  evaluation:
    admission:
      enabled: true
  variables:
  - name: slurmConfigmap
    expression: >-
      resource.Get("v1", "configmaps", object.metadata.namespace, "user-data")
  matchConstraints:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: alice-hpc
    resourceRules:
      - apiGroups:
        - ''
        apiVersions:
        - 'v1'
        resources:
        - pods
        operations:
        - CREATE
        - UPDATE
  mutations:
    - patchType: ApplyConfiguration
      applyConfiguration:
        expression: >
          Object{
            metadata: Object.metadata{
              annotations: {
                'slurmjob.slinky.slurm.net/user-id': string(variables.slurmConfigmap.data.user),
                'slurmjob.slinky.slurm.net/account': string(variables.slurmConfigmap.data.account),
                'slurmjob.slinky.slurm.net/qos': string(has(object.metadata.annotations) && 'slurmjob.slinky.slurm.net/qos' in object.metadata.annotations ? object.metadata.annotations['slurmjob.slinky.slurm.net/qos'] : variables.slurmConfigmap.data.qos),
                'slurmjob.slinky.slurm.net/partition': string(has(object.metadata.annotations) && 'slurmjob.slinky.slurm.net/partition' in object.metadata.annotations ? object.metadata.annotations['slurmjob.slinky.slurm.net/partition'] : variables.slurmConfigmap.data.partition)
              }
            }
          }
```

When this policy is active, the `user-id` and `account` annotations used by
Slurm-bridge will be automatically populated based on the data from the user's
ConfigMap.

Missing `qos` and `partition` annotations are populated from the ConfigMap,
including on controller-created Pods. Supplied values are preserved so the
validation policies below can reject values that the namespace does not permit.
Install the mutation and validation policies together.

Below is a snippet of a Pod with annotations set by the policy:

```console
Name:             job-sleep-single-abcde
Namespace:        alice-hpc
...
Annotations:      slurmjob.slinky.slurm.net/account: slinky-dev
                  slurmjob.slinky.slurm.net/user-id: alice
```

#### Kyverno ValidatingPolicy to ensure users are submitting to a specific partition

In some cases it may be necessary to ensure that users are only running
workloads within a specific qos or partition. Kyverno policies can also be used
for this purpose. These policies assume that the IDP connection script provides
a string with a qos or partition within the user's ConfigMap. They validate Pod
annotations on both creation and update, matching the mutation policy.

```yaml
apiVersion: policies.kyverno.io/v1
kind: ValidatingPolicy
metadata:
  name: enforce-qos-limits
spec:
  evaluation:
    admission:
      enabled: true
    background:
      enabled: false
  variables:
  - name: slurmConfigmap
    expression: >-
      resource.Get("v1", "configmaps", object.metadata.namespace, "user-data")
  validationActions:
    - Deny
  matchConstraints:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: alice-hpc
    resourceRules:
      - apiGroups:
        - ''
        apiVersions:
        - v1
        operations:
        - CREATE
        - UPDATE
        resources:
        - pods
  validations:
    - message: provided qos is not a permitted qos for user
      expression: >-
        has(object.metadata.annotations) && 'slurmjob.slinky.slurm.net/qos' in object.metadata.annotations && object.metadata.annotations['slurmjob.slinky.slurm.net/qos'] == variables.slurmConfigmap.data.qos

---
apiVersion: policies.kyverno.io/v1
kind: ValidatingPolicy
metadata:
  name: enforce-part-limits
spec:
  evaluation:
    admission:
      enabled: true
    background:
      enabled: false
  variables:
  - name: slurmConfigmap
    expression: >-
      resource.Get("v1", "configmaps", object.metadata.namespace, "user-data")
  validationActions:
    - Deny
  matchConstraints:
    namespaceSelector:
      matchLabels:
        kubernetes.io/metadata.name: alice-hpc
    resourceRules:
      - apiGroups:
        - ''
        apiVersions:
        - 'v1'
        operations:
        - CREATE
        - UPDATE
        resources:
        - pods
  validations:
    - message: provided partition is not a permitted partition for user
      expression: >-
        has(object.metadata.annotations) && 'slurmjob.slinky.slurm.net/partition' in object.metadata.annotations && object.metadata.annotations['slurmjob.slinky.slurm.net/partition'] == variables.slurmConfigmap.data.partition
```

Users who attempt to submit or update a covered workload with a qos or partition
that does not match the data in their `user-data` ConfigMap will be unable to do
so, and will see the following message:

```bash
❯ kubectl apply -f hack/examples/pod/sleep.yaml
Error from server: error when creating "hack/examples/pod/sleep.yaml":
admission webhook "vpol.validate.kyverno.svc-fail" denied the request:
Policy enforce-part-limits failed: provided partition is not a permitted partition for user;
Policy enforce-qos-limits failed: provided qos is not a permitted qos for user
```

## Tenant Quota Enforcement

Slurm-bridge does not enforce quota itself. It passes the tenant identity to
Slurm through the `user-id`, `account`, and `qos` annotations, and Slurm applies
the limits stored in slurmdbd for that association and QOS. The behavior below
was verified on Slurm 26.05 with `select/cons_tres` and `CR_CORE_MEMORY`, on
Kind clusters with mocked GPUs.

### Required Slurm setup

- **slurmdbd is required.** Without it (`AccountingStorageType` unset), Slurm
  accepts any `account` value, including accounts that do not exist, and applies
  no limits.
- Set `AccountingStorageEnforce=limits,qos` in `slurm.conf`. `limits` implies
  `associations`.
- Add every GRES you want to limit to `AccountingStorageTRES`, for example
  `AccountingStorageTRES=gres/gpu`. To limit one GPU type, add the typed TRES as
  well, for example `gres/gpu:gpu.nvidia.com`.
- The tenant's Slurm user must resolve to a UID on the slurmctld host, and must
  have an association with the account. Slurm-bridge does not create users,
  accounts, or QOS; the [IDP connection script](#idp-connection-script) or
  another administrator process must create them with `sacctmgr`.
- Do not give the bridge's own Slurm identity (the user of the JWT in
  `sharedConfig.slurmJwtSecret`) an association. Workloads without a `user-id`
  annotation are submitted as that identity, so without an association Slurm
  rejects them. With an association, they run under that account and outside
  every tenant limit.
- Set the `user-id` and `account` annotations with an admission policy, as shown
  [above](#automated-user-isolation-with-connection-to-an-idp). Slurm rejects an
  account or QOS the user has no association for, but it cannot tell which
  Kubernetes user wrote the annotation.

### What Slurm charges for a workload

Slurm charges the resources it allocates to the external job, not the resources
the pods use. Each pod of a group is placed on its own node, and the job
requests the largest pod's CPU, memory, and GRES on every node.

| Workload                             | Charged TRES                                             |
| ------------------------------------ | -------------------------------------------------------- |
| Pod, `exclusive: "false"`            | The pod's CPU, memory, and GRES                          |
| Pod, exclusive (default)             | Every CPU and GRES on the node, and the pod's memory     |
| Job, JobSet                          | One Slurm job per pod, each charged as a pod             |
| Gang PodGroup, LeaderWorkerSet group | Largest pod's CPU, memory, and GRES × the number of pods |
| CompositePodGroup                    | One job component per PodGroup, each charged as a group  |

- **Exclusive is the default and charges whole nodes.** On 8-CPU nodes with four
  GPUs of each of two types, a pod requesting 2 CPUs was charged `cpu=8` and
  `gres/gpu=8`. An account with `GrpTRES=cpu=16` ran two such pods. Size CPU and
  GRES limits in whole nodes for exclusive workloads, or require
  `slurmjob.slinky.slurm.net/exclusive: "false"`. An exclusive job never starts
  under a limit smaller than one node. This includes pods that request no GPU:
  on nodes with four GPUs, an exclusive CPU-only pod never started under
  `GrpTRES=gres/gpu=3`.
- **Groups are charged the maximum, not the sum.** A gang PodGroup with pods
  requesting 1, 4, and 1 CPUs was charged `cpu=12` and 3 × the largest memory
  request. A LeaderWorkerSet group with a 4-CPU leader and two 1-CPU workers was
  also charged `cpu=12`. The charge is never below the sum of the pods'
  requests.
- CompositePodGroup job components were allocated without a `billing` TRES, so
  the account's `billing` usage did not include them. Limit `cpu`, `mem`, and
  GRES instead.
- CPU is the larger of the pod's request and limit, rounded up to a whole CPU
  (`500m` is charged as 1, `2500m` as 3).
- Memory is the larger of the pod's request and limit, rounded down to a whole
  mebibyte.
- The `cpu-per-task` and `mem-per-node` annotations replace the values computed
  from the pod. A pod with a 4-CPU, 256Mi limit and `cpu-per-task: "1"`,
  `mem-per-node: 64Mi` ran and was charged `cpu=1,mem=64M`. Prevent tenants from
  setting them with an admission policy.
- The `gres` annotation cannot lower a DRA device request. The admission
  controller rejects a pod whose `gres` annotation conflicts with it, including
  pods created from a workload's Pod template. A deprecated top-level workload
  annotation is not checked at admission: the pod never binds, but the Slurm job
  keeps and is charged for the smaller allocation until the workload is deleted.

### Pods without CPU or memory requests

When a pod has no CPU request or limit, the job requests Slurm's default of one
CPU. The pod has no CPU limit in Kubernetes, so it can use more CPU than Slurm
charges.

When a pod has no memory request or limit, the job uses the partition default.
With no `DefMemPerCPU` or `DefMemPerNode`, Slurm allocates all of the node's
memory to the job: the tenant is charged a whole node of memory, other jobs
cannot use that node's memory, and the job never starts under a `GrpTRES` memory
limit smaller than one node. With a default set, the tenant is charged the
default while the pod's memory use is unbounded.

Slurm-bridge accepts these pods. To make the charge match usage, add a
`LimitRange` with `defaultRequest` and `default` to each tenant namespace.
Kubernetes applies it before the pod reaches Slurm-bridge, so the Slurm job
requests the defaulted values and Slurm enforces the account's limits against
them. Alternatively, reject pods without requests with a validating admission
policy.

### Limits that were verified

| Limit                             | Result when exceeded                             |
| --------------------------------- | ------------------------------------------------ |
| Account `GrpTRES=cpu=N`           | Job pends with `AssocGrpCpuLimit`                |
| Account `GrpTRES=mem=N`           | Job pends with `AssocGrpMemLimit`                |
| Account `GrpTRES=gres/gpu=N`      | Job pends with `AssocGrpGRES`                    |
| Account `GrpTRES` on a typed GRES | Job pends with `AssocGrpGRES`                    |
| Account `GrpTRESMins=gres/gpu=N`  | Job pends with `AssocGrpGRESMinutes`             |
| QOS `MaxTRESPerUser=cpu=N`        | Job pends with `QOSMaxCpuPerUserLimit`           |
| QOS `MaxTRESPerUser=gres/gpu=N`   | Job pends with `QOSMaxGRESPerUser`               |
| Account the user is not in        | Submission rejected, pod stays `SchedulingGated` |
| QOS the association cannot use    | Submission rejected, pod stays `SchedulingGated` |

A pending job starts when a running workload of the same tenant ends. Completed
workloads are recorded in `sacct` with their allocated TRES and elapsed time, so
usage-based limits and fair-share use the charged values described above.

A `GrpTRESMins` limit also ends running workloads. When the account's usage
passed the limit, Slurm ended the job as `TIMEOUT` and Slurm-bridge deleted its
pod. Slurm checks usage every `PriorityCalcPeriod` (5 minutes by default), so
usage can pass the limit before the job ends: a 2-GPU pod with 3 GPU-minutes
left ran for 5.5 minutes.

### What Slurm limits do not cover

Slurm only accounts for pods that Slurm-bridge schedules.

- In a managed namespace, the admission controller moves pods that use the
  default scheduler to Slurm-bridge and clears `spec.nodeName` on creation. A
  pod that names any other scheduler is left alone.
- In other namespaces, a pod that tolerates the `slinky.slurm.net/managed-node`
  taint can be scheduled to a bridged node by the default scheduler. Slurm does
  not see it and still reports the node's resources as free.

Restrict that toleration and custom scheduler names to trusted namespaces with
an admission policy.

### Pairing with ResourceQuota

A Kubernetes `ResourceQuota` counts the pods' requests and is independent of
Slurm's limits. It does not see what Slurm charges.

- A `ResourceQuota` also counts pods that Slurm-bridge does not schedule, and
  rejects a pod over quota when it is created. Use it in namespaces where
  tenants can create such pods.
- Set the quota to no more than the Slurm limit, and count it in the same units.
  With the exclusive default, Slurm charges a whole node for a pod that requests
  less, so the quota undercounts what the tenant uses. Require
  `exclusive: "false"` in namespaces that use a `ResourceQuota`.

### Diagnosing a workload blocked by a limit

A pod whose Slurm job is waiting on a limit stays `Pending` with a generic
`FailedScheduling` event; the Slurm reason is not copied to the pod. Read it
from Slurm using the job ID in the pod's
`scheduler.slinky.slurm.net/slurm-jobid` label:

```bash
squeue --jobs=<job-id> --Format=JobID,Account,State,Reason,tres-alloc
scontrol show assoc_mgr flags=assoc accounts=<account>
```

A pod whose submission was rejected stays `SchedulingGated` and has a
`SlurmRegistrationRejected` event. Slurm-bridge retries the submission.

<!-- Links -->

[kyverno]: https://kyverno.io/
[kyverno-customize-permissions]: https://kyverno.io/docs/installation/customization/#customizing-permissions
