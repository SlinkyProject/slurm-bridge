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
    - [Configuring accounting and limits](#configuring-accounting-and-limits)
    - [Exclusive and non-exclusive workloads](#exclusive-and-non-exclusive-workloads)
    - [Limitations](#limitations)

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

Slurm-bridge does not enforce quota itself. Each workload becomes a Slurm
external job owned by the user and account in its
`slurmjob.slinky.slurm.net/user-id` and `slurmjob.slinky.slurm.net/account`
annotations. Slurm applies that account's limits to the job, as it does for
native Slurm jobs. A workload over a limit stays `Pending` until the tenant's
other workloads release resources.

This requires [Slurm accounting][slurm-accounting]. Without it, Slurm accepts
any account name and applies no limits.

### Configuring accounting and limits

Enable accounting and limit enforcement in the Slurm Helm chart values:

```yaml
accounting:
  enabled: true
  storageConfig:
    host: mariadb
    database: slurm_acct_db
    username: slurm
    passwordKeyRef:
      name: mariadb-password
      key: password
controller:
  extraConfMap:
    AccountingStorageEnforce:
      - limits
      - qos
    AccountingStorageTRES:
      - gres/gpu
```

- `accounting` deploys slurmdbd, which stores the accounts and their limits in
  the MariaDB or MySQL database named in `storageConfig`.
- `AccountingStorageEnforce` makes Slurm reject jobs whose user does not belong
  to the requested account, and apply account and QOS limits.
- `AccountingStorageTRES` adds GPUs to the resources Slurm tracks, so they can
  be limited.

Create an account with its limits, and add the tenant's users to it:

```bash
sacctmgr add account research GrpTRES=cpu=64,gres/gpu=8
sacctmgr add user alice account=research
```

`GrpTRES` limits what the account's running jobs can hold at one time. See
[Slurm resource limits][slurm-resource-limits] for the other limits.
Slurm-bridge does not create users or accounts; create them with `sacctmgr`, for
example from the [IDP connection script](#idp-connection-script). Each user name
must also resolve on the slurmrestd and slurmctld hosts.

Set the tenant's identity on its Pods:

```yaml
metadata:
  annotations:
    slurmjob.slinky.slurm.net/user-id: alice
    slurmjob.slinky.slurm.net/account: research
```

Set these annotations with an
[admission policy](#automated-user-isolation-with-connection-to-an-idp) so that
tenants cannot choose another account. A Pod without a `user-id` annotation is
submitted as the Slurm user of the bridge's token. Do not add that user to an
account: Slurm then rejects such Pods instead of running them outside every
limit.

### Exclusive and non-exclusive workloads

How much a Pod counts against a limit depends on the
`slurmjob.slinky.slurm.net/exclusive` annotation:

- **Exclusive (default):** Slurm allocates the whole node to the Pod. All of the
  node's CPUs and GPUs count against the limit, whatever the Pod requests.
- **Non-exclusive (`exclusive: "false"`):** the Pod shares its node. Only the
  Pod's own CPU, memory, and GPUs count. Slurm-bridge uses the larger of the
  request and the limit, rounded up to whole CPUs.

For example, on nodes with four GPUs, an account with `GrpTRES=gres/gpu=8` can
run two exclusive Pods, or eight non-exclusive Pods that request one GPU each.
Size the limits of exclusive workloads in whole nodes. Each Pod of a multi-Pod
workload counts the same way.

### Limitations

- **Pods need CPU and memory requests.** Without them, Slurm counts one CPU and
  the partition's default memory, which does not match what the Pod can use. Add
  a `LimitRange` to tenant namespaces to set default requests.

- **The `cpu-per-task`, `mem-per-node`, and `gres` annotations replace the Pod's
  requests** in the Slurm job. Prevent tenants from setting them with an
  admission policy.

- **Slurm only counts Pods that Slurm-bridge schedules.** Any other Pod that
  tolerates the `slinky.slurm.net/managed-node` taint can run on a bridged node
  without counting against any limit. This includes Pods in managed namespaces
  that name another scheduler. Restrict that toleration with an admission
  policy, or add a Kubernetes `ResourceQuota`.

- **The Pod does not show which limit blocks it.** Read the reason from Slurm
  with the job ID in the Pod's `scheduler.slinky.slurm.net/slurm-jobid` label:

  ```bash
  squeue --jobs=<job-id> --Format=JobID,Account,State,Reason
  ```

<!-- Links -->

[kyverno]: https://kyverno.io/
[kyverno-customize-permissions]: https://kyverno.io/docs/installation/customization/#customizing-permissions
[slurm-accounting]: https://slurm.schedmd.com/accounting.html
[slurm-resource-limits]: https://slurm.schedmd.com/resource_limits.html
