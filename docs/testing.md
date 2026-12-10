# Developing Slurm Bridge

## Local Kind cluster

The workstation needs Make, Docker, Kind, Skaffold, Helm, kubectl, and Go.
Create a development cluster and deploy the complete bridge stack:

```sh
make kind-start
```

Kind 0.33.0 is required. The script selects a digest-pinned Kubernetes 1.35 node
image and the matching Kind configuration, independently of Kind's default
image. Inspect the selected image without creating a cluster:

```sh
make kind-image
```

`KUBERNETES_VERSION` accepts a minor selector such as `v1.35` or a patch
selector such as `v1.35.0`; both select the pinned image for that minor. Use
`KIND_NODE_IMAGE` to select a specific image and `KIND_CONFIG` (or `--config`)
to override the configuration. Other Kubernetes minors require both overrides.
Image selection only affects newly created clusters; use a new cluster name or
`--recreate` to replace an existing cluster (which deletes its workloads).

Use `make deploy` for a one-time rebuild. Delete the cluster with:

```sh
make kind-stop
```

The generated `helm/slurm-bridge/values-dev.yaml` file is a sparse, untracked
override. Add only values needed for development. Skaffold resets the release to
the current chart defaults before applying these overrides. If an older file is
a full copy of `values.yaml`, replace it with `{}` so it does not pin defaults
from an older checkout.

## End-to-end tests

The release 1.1 suite uses an existing cluster and the branch's Kubernetes 1.35
dependencies. Select the cluster explicitly when creating the stack and running
the tests:

```sh
export MOCK_NVML=true
export KIND_CLUSTER_NAME=slurm-bridge-e2e
export KUBECONFIG=/tmp/slurm-bridge-e2e.kubeconfig
export BUILDX_CONFIG=/tmp/slurm-bridge-e2e-buildx
export SKAFFOLD_CACHE_FILE=/tmp/slurm-bridge-e2e-skaffold-cache
make kind-start test-e2e
```

`kind-start` installs the CPU and NVIDIA GPU DRA drivers. For hybrid workers,
use a separate cluster because an installed cluster cannot switch node modes:

```sh
export MOCK_NVML=true
export KIND_CLUSTER_NAME=slurm-bridge-hybrid-e2e
export KUBECONFIG=/tmp/slurm-bridge-hybrid-e2e.kubeconfig
export BUILDX_CONFIG=/tmp/slurm-bridge-hybrid-e2e-buildx
export SKAFFOLD_CACHE_FILE=/tmp/slurm-bridge-hybrid-e2e-skaffold-cache
export SLURM_NODE_MODE=hybrid
make kind-start test-e2e
```

After checking that workers are ready in the requested mode, independent
workload features run in parallel. Coverage includes admission routing, Pods,
Jobs, parallel Jobs, JobSets, LeaderWorkerSets, scheduler-plugins PodGroups,
Slurm annotations and resources, cancellation in both directions, and CPU and
NVIDIA GPU DRA allocation and cleanup. Hybrid runs also submit a native Slurm
batch job.

Slurm may queue work while the suite needs more nodes than are available. Each
feature allows up to ten minutes for an allocation. JUnit results, JSON test
output, and failure diagnostics are saved under `e2e-artifacts/` by default;
override this with `E2E_ARTIFACTS_DIR`.

Use `E2E_RUN` to select a feature and `E2E_CLEANUP=false` to retain its
resources:

```sh
E2E_RUN='TestScheduling/Non-exclusive_DRA_resources_allocated_to_container$' \
E2E_CLEANUP=false \
make test-e2e
```

Cancellation features still delete their workload because deletion is the
behavior they validate. The suite never deletes the cluster; run
`make kind-stop` with the same cluster name and environment when finished.

## Remote cluster

Install a compatible released Slinky stack first. The workstation running the
deployment needs Kubernetes API access, push access to a registry, and a
registry namespace that the cluster can pull from.

Select the Kubernetes context and registry, then deploy the local checkout:

```sh
export SKAFFOLD_KUBE_CONTEXT=my-remote-cluster
export SKAFFOLD_DEFAULT_REPO=ghcr.io/my-user
make deploy
```

Skaffold builds and pushes the bridge images, then Helm upgrades Slurm Bridge
using the current chart defaults and `values-dev.yaml` overrides. Existing
release values are not retained, so add any required cluster-specific values to
`values-dev.yaml` before deploying.

## Specialized fixtures

Install the default Kind DRA drivers:

```sh
./hack/kind.sh --extras slurm-bridge-dev
```

This installs the CPU and NVIDIA GPU DRA drivers. For a cluster using the
example GPU driver, select `--dra-example-driver` individually. Use one GPU
driver per worker on release 1.1. If an existing Kind cluster still has the old
default installed, remove it with
`helm uninstall dra-example-driver -n dra-example-driver` before switching to
NVIDIA.

NVIDIA GPU DRA normally requires GPU-equipped workers with the NVIDIA driver
installed on the host. For local testing without GPUs, set `MOCK_NVML=true` to
install
[`nvml-mock`](https://github.com/NVIDIA/k8s-test-infra/tree/main/deployments/nvml-mock)
on the managed Kind workers before the NVIDIA DRA driver:

```sh
MOCK_NVML=true make kind-start
```

Examples remain individually selectable:

```sh
kubectl apply -f hack/examples/job/single.yaml
kubectl apply -f hack/examples/dra/nvidia/job.yaml
```

## Demo

Create the core stack and run the demo workloads. The demo uses mock NVIDIA GPUs
by default. Set `MOCK_NVML=false` to use physical GPUs.

```sh
make demo-start
```

Watch the workloads and their corresponding Slurm jobs until interrupted with
`Ctrl+C`:

```sh
./hack/demo_watch.sh
```

Stopping the watcher does not remove the demo workloads. Remove them with:

```sh
make demo-stop
```

The cluster remains available for development. Delete it with `make kind-stop`.

Optional system diagnostics remain a direct command:

```sh
sudo ./hack/sysctl.sh
```
