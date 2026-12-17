## v1.1.7

### Fixed

- GO-2026-6974 GO-2026-6974 GO-2026-6975.
- Use NVIDIA as the default Kind GPU driver to keep worker registration stable.
- GO-2026-7037 GO-2026-7038 GO-2026-7039 GO-2026-7049 GO-2026-7051 GO-2026-7051
  GO-2026-7052 GO-2026-7052.
- GO-2026-7138.

### Changed

- Build bridge images with Go 1.27.

## v1.1.6

### Fixed

- Pin Kind images to Kubernetes versions supported by the release.
- GO-2026-5932.
- Correct release 1.1 installation instructions.
- GO-2026-6769 GO-2026-6783 GO-2026-6785 GO-2026-6789 GO-2026-6795 GO-2026-6800
  GO-2026-6804.
- GO-2026-6859.

## v1.1.5

### Added

- Stop Slurm Bridge before Helm upgrades.

### Fixed

- GO-2026-6505 GO-2026-6505 GO-2026-6505.
- Isolate non-exclusive Kubernetes jobs from native Slurm workloads.
- Render GHFM alerts correctly in generated docs.
- GO-2026-6599 GO-2026-6600 GO-2026-6603 GO-2026-6603 GO-2026-6604 GO-2026-6605
  GO-2026-6607 GO-2026-6608 GO-2026-6609 GO-2026-6610 GO-2026-6610 GO-2026-6611
  GO-2026-6611 GO-2026-6612 GO-2026-6612 GO-2026-6613 GO-2026-6617 GO-2026-6617.
- Preserve MCS isolation when updating pending bridge jobs.
- Avoid redundant node patches during taint reconciliation.
- Preserve concurrent node taint changes during reconciliation.
- Skip Slurm node drain for Bridge-drained nodes.
- Use cluster credentials for the pre-upgrade shutdown hook.
- Prevent retained terminal pods from blocking bridge upgrades.
- GO-2026-6809.
- Stop Kind setup when cluster discovery fails.
- Recomputed Slurm allocations after an allocated Kubernetes node is deleted.
- GO-2026-6860 GO-2026-6866.

### Changed

- Reduce no-op node reconcile latency.
- Scope admission webhooks to bridge-managed pods.
- Use the upstream Kubernetes image for upgrade hooks.

## v1.1.4

### Fixed

- GO-2026-6354 GO-2026-6355.
- Apply controllers.resources to the controllers container.
- GO-2026-4958.
- GO-2026-6348 GO-2026-6441 GO-2026-6443.
- Match Slurm host-list expansion for scheduling and device allocations.
- Ensure annotatePodsWithNodes is idempotent.
- Exclude development files from the packaged Helm chart.

## v1.1.3

### Fixed

- Add a 5m timeout to all slurm rest calls.
- GO-2026-5026 GO-2026-5942 GO-2026-5972 GO-2026-6088 GO-2026-6089 GO-2026-6090
  GO-2026-6091 GO-2026-6218.
- GO-2026-6094 GO-2026-6095 GO-2026-6107 GO-2026-6112 GO-2026-6274 GO-2026-6275.
- External jobs should not require all nodes.
- GO-2026-6303.

### Changed

- PostFilter now uses list to scan slurm nodes.
- Limit excluded nodes to nodes belonging to the target slurm partition.

## v1.1.2

### Added

- Added configurable ImagePullPolicy.
- Slurm-minimum-version annotation in helm chart.

### Fixed

- Fixed nodeSelector and affinity fields for deployments.
- Omit empty CPU DRA requests and fail on incomplete allocations.
- Resolved DRA prebind when kube and Slurm node names differ and allocation
  pools do not match node names.
- Fix external job update code path from being unreachable.
- Protect against a race condition where an external job update may occur but
  the external job has started.
- Allow pods to be annotated if an external job update race occurs and the job
  is already running.
- Fix pods going into unschedulable queue for situations in which they should
  stay in the backoffq/activeq.
- Fix namespace override.
- Fixed config changes not rolling out after a helm upgrade.
- Skip empty DRA claims and use pod resource names in mappings.
- Match DRA mappings only to full device class names.
- Delete bound pods after their Slurm placeholder job stops running.
- Reject unsupported DRA DeviceClass requests from multiple containers.
- Keep DRA GPU request names consistent across claims, mappings, and
  allocations.
- Limit DRA claims and allocations to the GRES requested by each pod.
- Fixed repeated termination of jobs.
- The node controller will watch resourceslices for changes to external nodes in
  order to update them.
- Replace /readyz probe with StartedChecker instead of a ping.
- Correct the readinessProbe to use /readyz.
- GO-2026-5942 GO-2026-5970.
- GO-2026-5158.
- GO-2026-4970 GO-2026-5856 GO-2026-6061.
- Set the Helm chart appVersion to the slurm-bridge release version.

### Changed

- Disabled SchedulerPopFromBackoffQ.

## v1.1.1

### Added

- Added pods/finalizers resource to RBAC rules.
- Use cosign to sign image artifacts.

### Fixed

- Update opentelemetry to resolve CVE-2026-39883.
- Fixed reconciliation of Slurm nodes to prevent the deletion of non-external
  nodes.
- GO-2026-4918 GO-2026-4971 GO-2026-4976 GO-2026-4977 GO-2026-4980 GO-2026-4981
  GO-2026-4982 GO-2026-4986.
- GO-2026-5005 GO-2026-5006 GO-2026-5013 GO-2026-5014 GO-2026-5015 GO-2026-5016
  GO-2026-5017 GO-2026-5018 GO-2026-5019 GO-2026-5020 GO-2026-5021 GO-2026-5023
  GO-2026-5024 GO-2026-5025 GO-2026-5026 GO-2026-5027 GO-2026-5028 GO-2026-5029
  GO-2026-5030 GO-2026-5033.
- Prevent pods with non-existent resource requests from being bound by
  slurm-bridge.
- Fixes bug whereby multiple ResourceClaims were created after claim bind
  failures.
- GO-2026-5037 GO-2026-5038 GO-2026-5039.
- Removed namespace from jwtKeyRef.

### Changed

- Slurm-bridge is now deployed to the slurm namespace instead of slinky.

## v1.1.0

### Fixed

- Updated google.golang.org/grpc to v1.79.3 to address CVE-2026-33186.
- Fixed cases where an out of bounds panic could occur.
- Fix external node creation with correct CPU topology.
- Don't delete placeholder jobs for terminating pods.

## v1.1.0-rc1

### Added

- Documented use of Kyverno policies for Slurm-bridge
- Added support for DRA CPU driver `dra-driver-cpu`.
- The node controller will register labeled k8s nodes as Slurm external nodes.
- Add an annotation to control if a placeholder job runs in exclusive mode.
- Add in NVIDIA GPU handling for the NVIDIA GPU driver.

### Fixed

- Update go toolchain to 1.25.5.
- Upgrade containerd to address CVE-2024-40635, CVE-2024-25621, and
  CVE-2025-64329.
- Fixed edge case where the Kubernetes API drops reconcile requests such that
  the slurm-bridge controllers are unable to use that trigger to synchronize
  workloads, causing a desynchronized state and slurm-bridge scheduling may
  halt.
- Admission controller will process pods that have explicitly set schedulerName
  to the slurm-bridge scheduler.
- Mutating webhook unsets nodeName, if pre-defined, to ensure that we schedule.
- Don't return reconcile errors for benign not found errors.

### Changed

- Use CycleState to store slurmJobIR instead of repopulating slurmJobIR in the
  various scheduler plugins.
- Set enabled and disabled scheduler plugins explicitly and disable all by
  default with multipoint.
- Update slurm-client version to v1.0.1.
- Set the default managedNamespace to slurm-bridge.
- Update slurm-client to v1.1.0-rc1.
