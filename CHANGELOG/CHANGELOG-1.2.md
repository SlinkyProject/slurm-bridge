## v1.2.6

### Fixed

- GO-2026-6974 GO-2026-6974 GO-2026-6975.
- Use NVIDIA as the default Kind GPU driver to keep worker registration stable.
- GO-2026-7037 GO-2026-7038 GO-2026-7039 GO-2026-7049 GO-2026-7051 GO-2026-7051
  GO-2026-7052 GO-2026-7052.
- GO-2026-7138.

### Changed

- Build bridge images with Go 1.27.

## v1.2.5

### Fixed

- Pin Kind images to Kubernetes versions supported by the release.
- GO-2026-5932.
- Correct release 1.2 installation instructions.
- GO-2026-6769 GO-2026-6783 GO-2026-6785 GO-2026-6789 GO-2026-6795 GO-2026-6800
  GO-2026-6804.
- GO-2026-6859.

## v1.2.4

### Added

- Stop Slurm Bridge before Helm upgrades.

### Fixed

- GO-2026-6505 GO-2026-6505 GO-2026-6505.
- Isolate non-exclusive Kubernetes jobs from native Slurm workloads.
- Render GHFM alerts correctly in generated docs.
- GO-2026-6599 GO-2026-6600 GO-2026-6603 GO-2026-6603 GO-2026-6604 GO-2026-6605
  GO-2026-6607 GO-2026-6608 GO-2026-6609 GO-2026-6610 GO-2026-6610 GO-2026-6611
  GO-2026-6611 GO-2026-6612 GO-2026-6612 GO-2026-6613 GO-2026-6617 GO-2026-6617.
- Avoid redundant node patches during taint reconciliation.
- Preserve concurrent node taint changes during reconciliation.
- Preserve MCS isolation when updating pending bridge jobs.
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

## v1.2.3

### Fixed

- GO-2026-6354 GO-2026-6355.
- Apply controllers.resources to the controllers container.
- Schedule pods across nodes with different GPU resources.
- GO-2026-6348 GO-2026-6441 GO-2026-6443.
- Match Slurm host-list expansion for scheduling and device allocations.
- Ensure annotatePodsWithNodes is idempotent.
- Exclude development files from the packaged Helm chart.

## v1.2.2

### Fixed

- Add a 5m timeout to all slurm rest calls.
- GO-2026-5026 GO-2026-5942 GO-2026-5972 GO-2026-6088 GO-2026-6089 GO-2026-6090
  GO-2026-6091 GO-2026-6218.
- Slurm annotations can now be set on jobsets with PodGroups.
- GO-2026-6094 GO-2026-6095 GO-2026-6107 GO-2026-6112 GO-2026-6274 GO-2026-6275.
- External jobs shouldn't require all nodes.
- GO-2026-6303.

### Changed

- PostFilter now uses list to scan slurm nodes.
- Limit excluded nodes to nodes belonging to the target slurm partition.

## v1.2.1

### Added

- Added configurable ImagePullPolicy.
- Slurm-minimum-version annotation in helm chart.

### Fixed

- Delete bound pods after their Slurm placeholder job stops running.
- Mark assigned PodGroups as scheduled.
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
- GO-2026-6061.
- GO-2026-4970 GO-2026-5856.
- Set the Helm chart appVersion to the slurm-bridge release version.
- Pods with some invalid owners in the owner tree can now be scheduled.

### Changed

- Update Jobset and DRA APIs.

## v1.2.0

### Fixed

- Fixed kind.sh nodes not having the necessary GresType for the example gpu dra
  driver.
- Omit empty CPU DRA requests and fail on incomplete allocations.
- Adds namespace:get RBAC to admission controller.
- Remove pod RBAC for admission controller.
- Remove node:update RBAC for node controller.
- Removed deviceclasses RBAC from node controller.
- Removed pods:update RBAC for pod controller.
- Added pods/finalizers rbac to pod controller.
- Removed unnecessary core RBAC.
- Removed volumeattachment RBAC.
- Removed RBAC for bindings.
- Removed RBAC for NodeResourceTopologies.
- Remove RBAC for workload status subresources.
- Remove create/list/watch from workload RBAC.
- Fix apigroup for SubjectAccessReviews.
- Removed node:patch RBAC from scheduler.
- Removed pod:delete RBAC from scheduler.
- Removed pods/finalizers:update RBAC from scheduler.
- Removed pods/status:update RBAC from scheduler.
- Removed resourceclaims/binding RBAC from scheduler.
- Removed resourceclaims/status:update RBAC from scheduler.
- Fix pods going into unschedulable queue for situations in which they should
  stay in the backoffq/activeq.
- Resolved DRA prebind when kube and Slurm node names differ and allocation
  pools do not match node names.
- Fixed config changes not rolling out after a helm upgrade.
- Skip empty DRA claims and use pod resource names in mappings.
- Match DRA mappings only to full device class names.

### Changed

- Disabled SchedulerPopFromBackoffQ.

## v1.2.0-rc1

### Added

- Added pods/finalizers resource to RBAC rules.
- Use cosign to sign image artifacts.
- Generate an SBOM that is included in OCI artifacts.
- Added priority as an annotation for workloads scheduled by Slurm-bridge.
- Added Helm unittests.
- Add dynamic topology reconciliation for external Slurm nodes.
- Added Kind topology example configuration for external and hybrid bridge
  nodes.
- Merge Slurm job annotations from Workload, Job, and PodGroup for PodGroup
  scheduling.
- Add documentation to support hybrid or external node configuration.

### Fixed

- Don't delete placeholder jobs for terminating pods.
- Updated google.golang.org/grpc to v1.79.3 to address CVE-2026-33186.
- Fixed cases where an out of bounds panic could occur.
- Fix external node creation with correct CPU topology.
- Update opentelemetry to resolve CVE-2026-39883.
- Fixed reconciliation of Slurm nodes to prevent the deletion of non-external
  nodes.
- GO-2026-4864 GO-2026-4865 GO-2026-4866 GO-2026-4869 GO-2026-4870 GO-2026-4946
  GO-2026-4947.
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
- Fixed nodeSelector and affinity fields for deployments.
- Fix behavior so that external node feature update no longer triggers
  reconfigure.
- Fix namespace override.
- Fix external job update code path from being unreachable.
- Protect against a race condition where an external job update may occur but
  the external job has started.
- Allow pods to be annotated if an external job update race occurs and the job
  is already running.

### Changed

- Slurm-bridge is now deployed to the slurm namespace instead of slinky.
