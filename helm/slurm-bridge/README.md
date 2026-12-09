# slurm-bridge

![Version: 1.4.0-rc1](https://img.shields.io/badge/Version-1.4.0--rc1-informational?style=flat-square) ![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square) ![AppVersion: 1.4.0-rc1](https://img.shields.io/badge/AppVersion-1.4.0--rc1-informational?style=flat-square)

Slurm as a Kubernetes Scheduler

**Homepage:** <https://slinky.schedmd.com/>

## Maintainers

| Name | Email | Url |
| ---- | ------ | --- |
| SchedMD LLC. | <slinky@schedmd.com> | <https://support.schedmd.com/> |

## Source Code

* <https://github.com/SlinkyProject/slurm-bridge>

## Requirements

Kubernetes: `>= 1.34.0-0`

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| admission.affinity | object | `{}` | Set affinity for Kubernetes Pod scheduling. Ref: https://kubernetes.io/docs/concepts/scheduling-eviction/assign-pod-node/#affinity-and-anti-affinity |
| admission.certManager.duration | string | `"43800h0m0s"` | Duration of certificate life. |
| admission.certManager.enabled | bool | `true` | Enables cert-manager for certificate management. |
| admission.certManager.renewBefore | string | `"8760h0m0s"` | Certificate renewal time. Should be before the expiration. |
| admission.enabled | bool | `true` | Enables admission controller. |
| admission.featureGates | object | `{"LegacyLWSGangs":true,"Legacyv1alpha1PodGroups":true}` | Admission feature gates. Keep legacy workload support enabled to warn; disable either gate to reject new usage on create/update while allowing updates to Pods already using that feature. |
| admission.image | object | `{"pullPolicy":"IfNotPresent","repository":"ghcr.io/slinkyproject/slurm-bridge-admission","tag":""}` | The image to use, `${repository}:${tag}`. Ref: https://kubernetes.io/docs/concepts/containers/images/#image-names |
| admission.image.pullPolicy | string | `"IfNotPresent"` | Image pull policy. |
| admission.managedNamespaceSelector | object | `{}` | A label selector to select namespaces to be monitored by the pod admission controller. If this is set, managedNamespaces will be ignored. Ref: https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/#label-selectors |
| admission.managedNamespaces | list | `["slurm-bridge"]` | List of namespaces to be monitored by the pod admission controller. Pods created in any of these namespaces will have their `.spec.schedulerName` changed to slurm-bridge. |
| admission.nodeSelector | map[string]string | `{}` | Node label selector for pod assignment. Ref: https://kubernetes.io/docs/concepts/scheduling-eviction/assign-pod-node/#nodeselector |
| admission.pdb | object | `{"enabled":false,"maxUnavailable":null,"minAvailable":1}` | PodDisruptionBudget for the admission deployment |
| admission.pdb.enabled | bool | `false` | Enable PodDisruptionBudget. Only rendered when `replicas` is greater than 1, since a PDB over a single replica blocks node drains. |
| admission.pdb.maxUnavailable | string | `nil` | Maximum pods that may be unavailable (int or quoted percent). Rendered only when set, and takes precedence over `minAvailable`. |
| admission.pdb.minAvailable | int | `1` | Minimum pods that must remain available after eviction (int or quoted percent). |
| admission.priorityClassName | string | `""` | Set the priority class to use. Ref: https://kubernetes.io/docs/concepts/scheduling-eviction/pod-priority-preemption/#priorityclass |
| admission.replicas | int | `1` | Set the number of replicas to deploy. |
| admission.resources | object | `{}` | Set container resource requests and limits for Kubernetes Pod scheduling. Ref: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/#resource-requests-and-limits-of-pod-and-container |
| admission.strictPodValidation | bool | `true` | Reject unsupported scheduling requests when creating bridge pods. Set to false to issue warnings. |
| admission.tls.caBundle | string | `""` | Base64 encoded PEM CA bundle that validates the serving certificate, written into both webhook configurations. |
| admission.tls.existingSecret | string | `""` | Name of an existing `kubernetes.io/tls` Secret holding the webhook serving certificate. Requires `certManager.enabled` to be false. |
| admission.tolerations | list | `[]` | Configure pod tolerations. Ref: https://kubernetes.io/docs/concepts/scheduling-eviction/taint-and-toleration/ |
| admission.workloadAnnotationAction | string | `"Warn"` | Action on creation for deprecated top-level Slurm workload annotations in managed namespaces: Warn or Deny. |
| extraObjects | list | `[]` | Extra Kubernetes objects to deploy alongside the chart. Each entry is rendered as a standalone Kubernetes object. Supports Helm templating (e.g. {{ .Release.Namespace }}). |
| fullnameOverride | string | `""` | Overrides the full name of the release. |
| nameOverride | string | `""` | Overrides the name of the release. |
| namespaceOverride | string | `""` | Overrides the namespace of the release. |
| scheduler.affinity | object | `{}` | Set affinity for Kubernetes Pod scheduling. Ref: https://kubernetes.io/docs/concepts/scheduling-eviction/assign-pod-node/#affinity-and-anti-affinity |
| scheduler.apiPriority.enabled | bool | `false` | Opt in to cluster-wide API Priority and Fairness rules for high-scale scheduling. |
| scheduler.apiPriority.eventsPriorityLevelConfigurationName | string | `"workload-low"` | Existing priority level for Event writes. |
| scheduler.apiPriority.priorityLevelConfigurationName | string | `"workload-high"` | Existing priority level for Pod binding requests. |
| scheduler.controllers | list | `["node","registration"]` | Controllers to enable: node, registration, or [] to disable both. |
| scheduler.eligibilityWorkers | int | `nil` | Max concurrent pending allocation eligibility workers. Unset keeps the default (10). |
| scheduler.extraEnv | list | `[]` | Additional environment variables for the scheduler container. |
| scheduler.featureGates | object | `{"CompositePodGroup":true,"DRAExtendedResource":true,"DynamicResourceAllocation":true,"GenericWorkload":true,"SchedulerPopFromBackoffQ":false,"TopologyAwareWorkloadScheduling":true}` | Scheduler feature gates. GenericWorkload enables native group scheduling and controller registration by default, requiring the built-in Workload and PodGroup APIs on Kubernetes 1.36 or newer. Automatically disabled on Kubernetes 1.35. CompositePodGroup and TopologyAwareWorkloadScheduling require Kubernetes 1.37 and are only enabled when GenericWorkload is enabled. |
| scheduler.image | object | `{"pullPolicy":"IfNotPresent","repository":"ghcr.io/slinkyproject/slurm-bridge-scheduler","tag":""}` | The image to use, `${repository}:${tag}`. Ref: https://kubernetes.io/docs/concepts/containers/images/#image-names |
| scheduler.image.pullPolicy | string | `"IfNotPresent"` | Image pull policy. |
| scheduler.nodeSelector | map[string]string | `{}` | Node label selector for pod assignment. Ref: https://kubernetes.io/docs/concepts/scheduling-eviction/assign-pod-node/#nodeselector |
| scheduler.nodeWorkers | integer | `nil` | Max concurrent node reconciliation workers. Unset uses the scheduler default. |
| scheduler.pdb | object | `{"enabled":false,"maxUnavailable":null,"minAvailable":1}` | PodDisruptionBudget for the scheduler deployment |
| scheduler.pdb.enabled | bool | `false` | Enable PodDisruptionBudget. Only rendered when `replicaCount` is greater than 1, since a PDB over a single replica blocks node drains. |
| scheduler.pdb.maxUnavailable | string | `nil` | Maximum pods that may be unavailable (int or quoted percent). Rendered only when set, and takes precedence over `minAvailable`. |
| scheduler.pdb.minAvailable | int | `1` | Minimum pods that must remain available after eviction (int or quoted percent). |
| scheduler.podWorkers | int | `nil` | Deprecated; allocation lifecycle uses registrationWorkers. Accepted for compatibility. |
| scheduler.priorityClassName | string | `""` | Set the priority class to use. Ref: https://kubernetes.io/docs/concepts/scheduling-eviction/pod-priority-preemption/#priorityclass |
| scheduler.registrationWorkers | int | `nil` | Max concurrent allocation lifecycle workers. Unset keeps the default (10). |
| scheduler.replicaCount | int | `1` | Set the number of replicas to deploy. |
| scheduler.resources | object | `{}` | Set container resource requests and limits for Kubernetes Pod scheduling. Ref: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/#resource-requests-and-limits-of-pod-and-container |
| scheduler.tolerations | list | `[]` | Configure pod tolerations. Ref: https://kubernetes.io/docs/concepts/scheduling-eviction/taint-and-toleration/ |
| scheduler.verbosity | string | `nil` | Set the scheduler log level (debug, info, error, or an integer). |
| schedulerConfig.clientBurst | integer | `400` | Set the Kubernetes client Burst for kube-scheduler and the scheduler plugin. Unset uses the kube-scheduler default of 100. |
| schedulerConfig.clientQPS | float | `200` | Set the Kubernetes client QPS for kube-scheduler and the scheduler plugin. Large gangs bind one API call per pod, so the kube-scheduler default of 50 slows them. Unset uses that default. |
| schedulerConfig.leaderElection.leaseDuration | string | `"15s"` | Time a candidate waits after the last observed lease renewal before it can acquire leadership. |
| schedulerConfig.leaderElection.renewDeadline | string | `"10s"` | Time the leader retries renewing its lease before stepping down. |
| schedulerConfig.leaderElection.retryPeriod | string | `"2s"` | Interval between attempts to acquire or renew the lease. |
| schedulerConfig.mcsLabel | string | `"kubernetes"` | Set the Slurm MCS Label to use for external jobs. Ref: https://slurm.schedmd.com/sbatch.html#OPT_mcs-label |
| schedulerConfig.parallelism | integer | `nil` | Kubernetes scheduler parallelism, including asynchronous API workers. Unset uses the Kubernetes default. |
| schedulerConfig.partition | string | `"slurm-bridge"` | Set the default Slurm partition to use for external jobs. Ref: https://slurm.schedmd.com/sbatch.html#OPT_partition |
| schedulerConfig.schedulerName | string | `"slurm-bridge-scheduler"` | Set the name of the scheduler. |
| sharedConfig.deviceProfiles | string | `nil` | DRA DeviceProfiles recognized by Slurm Bridge. A DeviceClass resolves to a profile when its single CEL selector exactly matches `selector`. `name` becomes the Slurm GRES type and must remain stable while allocations using the profile exist. `driver` must be a Kubernetes DRA driver name and `backend.type` must be `core-bitmap` or `indexed-gres`; indexed GRES names must be DNS-1123 labels of at most 60 characters. An indexed GRES profile orders its devices into Slurm GRES indexes by name; set `backend.orderBy` to a string device attribute, such as `resource.kubernetes.io/pciBusID`, to order by that attribute instead. Leave this `null` to use the built-in profiles shown below, or set it to `[]` to disable all DeviceProfiles explicitly. |
| sharedConfig.slurmJwtSecret | corev1.SecretKeySelector | `{"key":"SLURM_JWT","name":"slurm-bridge-token"}` | The Secret and key containing the Slurm JWT. The token is mounted and read before each Slurm REST API request to support rotation. |
| sharedConfig.slurmRestApi | string | `"http://slurm-restapi.slurm:6820"` | The Slurm REST API URL in the form of: `[protocol]://[host]:[port]` |
| upgradeHook.activeDeadlineSeconds | int | `300` | Maximum hook runtime in seconds, including pod scheduling and shutdown. Set the Helm timeout higher than this. |
| upgradeHook.enabled | bool | `true` | Enable the pre-upgrade shutdown hook. If disabled, stop the bridge manually before upgrading. |
| upgradeHook.image.pullPolicy | string | `"IfNotPresent"` | Image pull policy for the upgrade hook. |
| upgradeHook.image.repository | string | `"registry.k8s.io/kubectl"` | Kubectl image for the upgrade hook. |
| upgradeHook.image.tag | string | `"v1.36.0"` | Kubectl image tag. Use a version compatible with the Kubernetes API server. |
| upgradeHook.nodeSelector | object | `{}` | Node selector for the upgrade hook. |
| upgradeHook.resources | object | `{}` | Resource requests and limits for the upgrade hook. |
| upgradeHook.skipPendingCheck | bool | `false` | Skip the pending Pod check while retaining coordinated shutdown. Pending workloads across upgrades remain unsupported; verify the queue manually before bypassing this check. |
| upgradeHook.tolerations | list | `[]` | Tolerations for the upgrade hook. |

