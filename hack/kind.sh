#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
# SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0

# https://kind.sigs.k8s.io/docs/user/quick-start/

set -euo pipefail

ROOT_DIR="$(readlink -f "$(dirname "$0")/..")"
SCRIPT_DIR="$(readlink -f "$(dirname "$0")")"
SLURM_BRIDGE_TMP="$(mktemp -d)"
trap 'rm -rf "$SLURM_BRIDGE_TMP"' EXIT
SLURM_NODE_MODE_EXTERNAL="external"
SLURM_NODE_MODE_HYBRID="hybrid"
DRANET_INTERFACE_NAME="dranet0"
SRIOV_FAKE_SYS_PATH="/var/lib/sriov-dra/fake-sys"
BRIDGE_CHART="oci://ghcr.io/slinkyproject/charts/slurm-bridge"
LOCAL_PATH_PROVISIONER_CHART="oci://ghcr.io/rancher/local-path-provisioner/charts/local-path-provisioner"
LOCAL_PATH_PROVISIONER_VERSION="0.0.34"
KWOK_CHART_REPO="https://kwok.sigs.k8s.io/charts/"
KWOK_CHART_VERSION="0.3.0"
KUBE_PROMETHEUS_STACK_CHART_REPO="https://prometheus-community.github.io/helm-charts"
KUBE_PROMETHEUS_STACK_CHART_VERSION="88.6.2"

KIND_VERSION="0.33.0"
MIN_SKAFFOLD_VERSION="2.18.0"

function tool::version_ge() {
	local have="$1"
	local need="$2"
	[[ "$(printf '%s\n' "$need" "$have" | sort -V | head -1)" == "$need" ]]
}

function tool::version() {
	local name="$1"
	case "$name" in
	kind)
		kind version 2>/dev/null | awk '{print $2}' | sed 's/^v//'
		;;
	skaffold)
		skaffold version 2>/dev/null | sed 's/^v//'
		;;
	*)
		echo "unknown tool: $name" >&2
		return 1
		;;
	esac
}

function tool::require_version() {
	local name="$1"
	local required_version="$2"
	local url="$3"
	local match="${4:-minimum}"
	if ! command -v "$name" >/dev/null 2>&1; then
		echo "'$name' is required: $url" >&2
		return 1
	fi
	local have
	if ! have="$(tool::version "$name")" || [ -z "$have" ]; then
		echo "Could not determine '$name' version." >&2
		return 1
	fi
	if [ "$match" = exact ]; then
		if [ "$have" != "$required_version" ]; then
			echo "'$name' $have is unsupported (need exactly $required_version): $url" >&2
			return 1
		fi
	elif ! tool::version_ge "$have" "$required_version"; then
		echo "'$name' $have is too old (need >= $required_version): $url" >&2
		return 1
	fi
}

# This section will make sure you don't run into issues from insufficient resources
# and have needed installed base software

function sys::check() {
	local fail=false
	if ! command -v docker >/dev/null 2>&1 && ! command -v podman >/dev/null 2>&1; then
		echo "'docker' or 'podman' is required:"
		echo "docker: https://www.docker.com/"
		echo "podman: https://podman.io/"
		fail=true
	fi
	if ! command -v go >/dev/null 2>&1; then
		echo "'go' is required: https://go.dev/"
		fail=true
	fi
	if ! command -v helm >/dev/null 2>&1; then
		echo "'helm' is required: https://helm.sh/"
		fail=true
	fi
	if ! tool::require_version skaffold "$MIN_SKAFFOLD_VERSION" "https://skaffold.dev/"; then
		fail=true
	fi
	if ! command -v kubectl >/dev/null 2>&1; then
		echo "'kubectl' is recommended: https://kubernetes.io/docs/reference/kubectl/"
	fi
	if [[ $OSTYPE == "linux"* ]] && command -v sysctl >/dev/null 2>&1; then
		if [ "$(sysctl -n kernel.keys.maxkeys)" -lt 2000 ]; then
			echo "Recommended to increase 'kernel.keys.maxkeys':"
			echo "  $ sudo sysctl -w kernel.keys.maxkeys=2000"
		fi
		if [ "$(sysctl -n fs.file-max)" -lt 10000000 ]; then
			echo "Recommended to increase 'fs.file-max':"
			echo "  $ sudo sysctl -w fs.file-max=10000000"
		fi
		if [ "$(sysctl -n fs.inotify.max_user_instances)" -lt 65535 ]; then
			echo "Recommended to increase 'fs.inotify.max_user_instances':"
			echo "  $ sudo sysctl -w fs.inotify.max_user_instances=65535"
		fi
		if [ "$(sysctl -n fs.inotify.max_user_watches)" -lt 1048576 ]; then
			echo "Recommended to increase 'fs.inotify.max_user_watches':"
			echo "  $ sudo sysctl -w fs.inotify.max_user_watches=1048576"
		fi
	elif [[ $OSTYPE == "darwin"* ]]; then
		# macOS: host file limits (Kind runs in a Linux VM; these affect host-side tooling).
		if [ "$(sysctl -n kern.maxfiles 2>/dev/null)" -lt 65536 ] 2>/dev/null; then
			echo "Recommended to increase 'kern.maxfiles':"
			echo "  $ sudo sysctl -w kern.maxfiles=65536"
		fi
		if [ "$(sysctl -n kern.maxfilesperproc 2>/dev/null)" -lt 65536 ] 2>/dev/null; then
			echo "Recommended to increase 'kern.maxfilesperproc':"
			echo "  $ sudo sysctl -w kern.maxfilesperproc=65536"
		fi
	fi

	if $fail; then
		exit 1
	fi
}

function kind::defaults() {
	export KUBERNETES_VERSION="${KUBERNETES_VERSION:-v1.37}"
	# CI node image pins for Kind v0.33.0. Update these with KIND_VERSION.
	case "$KUBERNETES_VERSION" in
	v1.35 | v1.35.*)
		KIND_NODE_IMAGE="${KIND_NODE_IMAGE:-kindest/node:v1.35.8@sha256:07b2536e30b803ed61d1677a79df6115f798ce64c80f9e22f6ed45afd09323c0}"
		OPT_CONFIG="${OPT_CONFIG:-$SCRIPT_DIR/kind-1.35.yaml}"
		;;
	v1.36 | v1.36.*)
		KIND_NODE_IMAGE="${KIND_NODE_IMAGE:-kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed}"
		OPT_CONFIG="${OPT_CONFIG:-$SCRIPT_DIR/kind-1.36.yaml}"
		;;
	v1.37 | v1.37.*)
		KIND_NODE_IMAGE="${KIND_NODE_IMAGE:-kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5}"
		OPT_CONFIG="${OPT_CONFIG:-$SCRIPT_DIR/kind.yaml}"
		;;
	*)
		if [ -z "${KIND_NODE_IMAGE:-}" ] || [ -z "$OPT_CONFIG" ]; then
			echo "Unsupported KUBERNETES_VERSION '$KUBERNETES_VERSION'; select v1.35, v1.36 or v1.37, or set KIND_NODE_IMAGE and KIND_CONFIG." >&2
			return 1
		fi
		;;
	esac
}

function kind::start() {
	sys::check
	local cluster_name="${1:-"kind"}"
	local kind_config="${2:-"$SCRIPT_DIR/kind.yaml"}"
	local clusters
	clusters="$(kind get clusters)" || return $?
	if ! grep -Fxq -- "$cluster_name" <<<"$clusters"; then
		kind create cluster --name "$cluster_name" --config "$kind_config" --image "$KIND_NODE_IMAGE"
	fi
	kubectl config use-context kind-"$cluster_name"
	slurm-stack::check_node_mode "$OPT_SLURM_NODE_MODE"
	kind::configure_nodes "$OPT_SLURM_NODE_MODE"
	if $OPT_DRANET; then
		kind::configure_dranet_interfaces
	fi
	if $OPT_DRA_DRIVER_GOOGLE_TPU; then
		kind::configure_tpu_devices
	fi
	if $OPT_DRA_DRIVER_SRIOV; then
		kind::configure_sriov_devices
	fi
	kubectl cluster-info --context kind-"$cluster_name"
}

function kind::configure_tpu_devices() {
	local bridge_nodes bridge_node
	bridge_nodes=$(kubectl get nodes -l scheduler.slinky.slurm.net/slurm-bridge=worker -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')
	for bridge_node in $bridge_nodes; do
		# Match upstream's fake v4 device nodes.
		docker exec "$bridge_node" sh -ec 'for i in 0 1 2 3; do
            test -b /dev/accel$i || mknod /dev/accel$i b 100 "$i"
            chmod 666 /dev/accel$i
        done'
	done
}

function kind::delete() {
	local cluster_name="${1:-kind}"
	kind delete cluster --name "$cluster_name"
}

function cluster::use_existing() {
	sys::check
	echo "[cluster] Using current kubectl context: $(kubectl config current-context)"
	if [ -z "$OPT_REGISTRY" ]; then
		echo "[cluster] WARNING: no --registry or SKAFFOLD_DEFAULT_REPO was provided; local images will only be available if Skaffold can load them into a kind context." >&2
	fi
	if $OPT_CORE || $OPT_PREREQS; then
		slurm-stack::check_node_mode "$OPT_SLURM_NODE_MODE"
		# Only kind nodes carry the demo labels; leave real cluster nodes alone.
		if [[ "$(kubectl config current-context)" == kind-* ]]; then
			kind::configure_nodes "$OPT_SLURM_NODE_MODE"
		fi
	fi
	kubectl cluster-info
}

function helm::find() {
	local item="$1"
	if [ -z "$item" ]; then
		return 0
	elif [ "$(helm list --all-namespaces --short --filter="^${item}$" | wc -l)" -eq 0 ]; then
		return 1
	fi
	return 0
}

function kind::configure_nodes() {
	local mode="$1"

	if [ "$mode" = "$SLURM_NODE_MODE_EXTERNAL" ]; then
		kubectl label nodes -l scheduler.slinky.slurm.net/slurm-bridge=worker \
			scheduler.slinky.slurm.net/external-node=true --overwrite
		# Annotate external nodes with partition list (Kind node config does not support annotations).
		kubectl annotate nodes -l scheduler.slinky.slurm.net/external-node=true \
			scheduler.slinky.slurm.net/external-node-partitions=slurm-bridge --overwrite
	fi

	local bridge_nodes
	local bridge_node
	local node_index=0
	bridge_nodes="$(kubectl get nodes -l scheduler.slinky.slurm.net/slurm-bridge=worker -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' | sort)"
	for bridge_node in $bridge_nodes; do
		node_index=$((node_index + 1))
		if [ "$node_index" -le 2 ]; then
			kubectl annotate node "$bridge_node" \
				topology.slinky.slurm.net/spec=topo-switch:s1 --overwrite
		else
			kubectl annotate node "$bridge_node" \
				topology.slinky.slurm.net/spec=topo-switch:s2 --overwrite
		fi
	done
}

function kind::configure_dranet_interfaces() {
	local bridge_nodes
	local bridge_node

	bridge_nodes="$(kubectl get nodes -l scheduler.slinky.slurm.net/slurm-bridge=worker \
		-o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' | sort)"
	for bridge_node in $bridge_nodes; do
		if ! docker exec "$bridge_node" ip link show "$DRANET_INTERFACE_NAME" >/dev/null 2>&1; then
			docker exec "$bridge_node" ip link add "$DRANET_INTERFACE_NAME" type dummy
		fi
		docker exec "$bridge_node" ip link set dev "$DRANET_INTERFACE_NAME" up
	done
}

function kind::configure_sriov_devices() {
	local bridge_nodes
	local bridge_node

	bridge_nodes="$(kubectl get nodes -l scheduler.slinky.slurm.net/slurm-bridge=worker \
		-o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' | sort)"
	for bridge_node in $bridge_nodes; do
		if ! docker exec "$bridge_node" test -x /opt/cni/bin/ptp; then
			echo "[sriov] Kind node $bridge_node does not contain the PTP CNI plugin." >&2
			exit 1
		fi

		# Kind has no PCI VFs. Create the minimum sysfs shape needed for the
		# upstream SR-IOV DRA driver's discovery path. The driver pod mounts this
		# PCI and network subtrees over sysfs; no host kernel device is created. Update in place
		# so reruns do not temporarily remove devices from a running driver.
		docker exec "$bridge_node" sh -ceu '
			fake_sys="$1"
			mkdir -p \
				"$fake_sys/bus/pci/devices/0000:01:00.0/net/fakepf0" \
				"$fake_sys/bus/pci/devices/0000:01:00.1" \
				"$fake_sys/bus/pci/drivers" \
				"$fake_sys/class/net/fakepf0" \
				"$fake_sys/class/infiniband"
			printf "%s\n" "pci:v00008086d00001572sv00008086sd00000000bc02sc00i00" >"$fake_sys/bus/pci/devices/0000:01:00.0/modalias"
			printf "%s\n" "0" >"$fake_sys/bus/pci/devices/0000:01:00.0/numa_node"
			printf "%s\n" "pci:v00008086d0000154Csv00008086sd00000000bc02sc00i00" >"$fake_sys/bus/pci/devices/0000:01:00.1/modalias"
			printf "%s\n" "0x154c" >"$fake_sys/bus/pci/devices/0000:01:00.1/device"
			printf "%s\n" "0" >"$fake_sys/bus/pci/devices/0000:01:00.1/numa_node"
			printf "%s\n" "1" >"$fake_sys/class/net/fakepf0/type"
			ln -sfn "../0000:01:00.1" "$fake_sys/bus/pci/devices/0000:01:00.0/virtfn0"
			ln -sfn "../0000:01:00.0" "$fake_sys/bus/pci/devices/0000:01:00.1/physfn"
		' sh "$SRIOV_FAKE_SYS_PATH"
	done
}

function slurm-stack::installed_node_mode() {
	if ! helm::find slurm; then
		return 0
	fi

	if kubectl get nodesets.slinky.slurm.net -n slurm \
		-o go-template='{{ range .items }}{{ .spec.scalingMode }} {{ index .spec.template.spec.nodeSelector "scheduler.slinky.slurm.net/slurm-bridge" }}{{ "\n" }}{{ end }}' 2>/dev/null |
		grep -q '^DaemonSet worker$'; then
		echo "$SLURM_NODE_MODE_HYBRID"
		return 0
	fi

	# Not piped to grep -q: with pipefail, a large fleet's output can fail kubectl with SIGPIPE.
	if [ -n "$(kubectl get nodes \
		-l scheduler.slinky.slurm.net/slurm-bridge=worker,scheduler.slinky.slurm.net/external-node=true \
		-o name 2>/dev/null)" ]; then
		echo "$SLURM_NODE_MODE_EXTERNAL"
		return 0
	fi

	echo "unknown"
}

function slurm-stack::check_node_mode() {
	local mode="$1"
	local installed_mode
	installed_mode="$(slurm-stack::installed_node_mode)"

	if [ -z "$installed_mode" ] || [ "$installed_mode" = "$mode" ]; then
		return 0
	fi
	if [ "$installed_mode" = "unknown" ]; then
		echo "[slurm] Slurm is already installed, but the slurm node mode could not be inferred." >&2
	else
		echo "[slurm] Existing slurm node mode is $installed_mode, requested $mode." >&2
	fi
	echo "[slurm] Recreate the kind cluster before switching slurm node modes." >&2
	echo "[slurm]   $(basename "$0") --recreate --slurm-node-mode=$mode" >&2
	exit 1
}

function git::checkout() {
	local name="$1"
	local repo="$2"
	local ref="$3"
	local path="${SLURM_BRIDGE_TMP}/${name}"

	mkdir -p "$SLURM_BRIDGE_TMP"
	if [ ! -d "$path/.git" ]; then
		echo "[git] Cloning ${name} ${ref} to ${path}..." >&2
		git clone -b "$ref" "$repo" "$path" >&2
	else
		local cached_repo
		cached_repo="$(git -C "$path" remote get-url origin 2>/dev/null || true)"
		if [ "$cached_repo" != "$repo" ]; then
			echo "[git] Cached ${name} checkout at ${path} uses a different origin." >&2
			echo "[git]   cached: ${cached_repo:-<none>}" >&2
			echo "[git]   requested: ${repo}" >&2
			echo "[git] Remove the cached checkout and retry:" >&2
			echo "[git]   rm -rf ${path}" >&2
			exit 1
		fi
		echo "[git] Updating ${name} ${ref} in ${path}..." >&2
		if ! (
			git -C "$path" fetch --tags origin &&
				git -C "$path" checkout "$ref" &&
				{
					# Tags leave the checkout detached, so only pull branch refs.
					if [ -n "$(git -C "$path" branch --show-current)" ]; then
						git -C "$path" pull --ff-only
					fi
				}
		) >&2; then
			echo "[git] Failed to update ${name} checkout at ${path}." >&2
			echo "[git] Remove the cached checkout and retry:" >&2
			echo "[git]   rm -rf ${path}" >&2
			exit 1
		fi
	fi

	echo "$path"
}

function slurm-bridge::install() {
	slurm-bridge::prerequisites
	if [ -n "$OPT_BRIDGE_VERSION" ]; then
		echo "[slurm-bridge] Installing released slurm-bridge chart $OPT_BRIDGE_VERSION..."
		helm upgrade --install slurm-bridge "$BRIDGE_CHART" \
			--version "$OPT_BRIDGE_VERSION" \
			--namespace slurm --create-namespace \
			--wait --timeout 300s
		return 0
	fi
	echo "[slurm-bridge] Running skaffold (build and deploy slurm-bridge)..."
	(
		cd "$ROOT_DIR/helm/slurm-bridge"
		skaffold run
	)
}

function slurm-bridge::prerequisites() {
	scheduler-plugins::install
	jobset::install
	lws::install
	storage::install_default_local_path

	echo "[slurm-bridge] Installing slurm (operator + slurm chart)..."
	slurm-stack::install
	echo "[slurm-bridge] Creating slurm-bridge secret and namespace..."
	slurm-bridge::secret
	kubectl create namespace slurm-bridge || true
}

function scheduler-plugins::install() {
	local chartName
	chartName="scheduler-plugins"
	if ! helm::find "$chartName"; then
		echo "[slurm-bridge] Installing scheduler-plugins..."
		helm install "$chartName" "$chartName" \
			--repo https://scheduler-plugins.sigs.k8s.io \
			--namespace "$chartName" --create-namespace \
			--set 'plugins.enabled={CoScheduling}' \
			--set 'scheduler.replicaCount=0'
	fi
}

function jobset::install() {
	local chartName
	chartName="jobset"
	if ! helm::find "$chartName"; then
		echo "[slurm-bridge] Installing jobset..."
		local version="0.13.0"
		helm install "$chartName" oci://registry.k8s.io/jobset/charts/jobset \
			--version "$version" --namespace "${chartName}-system" --create-namespace
	fi
}

function lws::install() {
	local chartName
	chartName="lws"
	if ! helm::find "$chartName"; then
		echo "[slurm-bridge] Installing lws (LeaderWorkerSet)..."
		local version="1.0.0"
		local install_args=(--version "$version" --namespace "${chartName}-system" --create-namespace
			--wait --timeout 300s)
		local resources
		if resources="$(kubectl get --raw /apis/scheduling.k8s.io/v1beta1 2>/dev/null)" &&
			[[ $resources =~ \"name\"[[:space:]]*:[[:space:]]*\"workloads\" ]] &&
			[[ $resources =~ \"name\"[[:space:]]*:[[:space:]]*\"podgroups\" ]]; then
			install_args+=(--set featureGates.WorkloadAwareScheduling=true
				--set gangSchedulingManagement.schedulerProvider=kubernetes)
		fi
		helm install "$chartName" oci://registry.k8s.io/lws/charts/lws \
			"${install_args[@]}"
	fi
}

function kuberay::install() {
	local chart="kuberay-operator"
	local install_args=(--namespace kuberay-system --create-namespace --wait --timeout 300s)
	local resources
	if resources="$(kubectl get --raw /apis/scheduling.k8s.io/v1alpha3 2>/dev/null)" &&
		[[ $resources =~ \"name\"[[:space:]]*:[[:space:]]*\"podgroups\" ]]; then
		# Released KubeRay 1.7.1 only supports the v1alpha2 native API.
		local source_dir image context cluster
		source_dir=$("$SCRIPT_DIR/kuberay/build.sh" --prepare)
		chart="$source_dir/helm-chart/kuberay-operator"
		if $OPT_EXISTING_CLUSTER; then
			if [[ -z ${KUBERAY_IMAGE:-} ]]; then
				echo "Set KUBERAY_IMAGE to a tagged build of hack/kuberay/build.sh available to this cluster." >&2
				return 1
			fi
			image="$KUBERAY_IMAGE"
		else
			"$SCRIPT_DIR/kuberay/build.sh" --build
			image=$("$SCRIPT_DIR/kuberay/build.sh" --image)
			context=$(kubectl config current-context)
			cluster="${context#kind-}"
			if [[ $context == "$cluster" ]]; then
				echo "KubeRay image loading requires an explicitly selected Kind context." >&2
				return 1
			fi
			kind load docker-image --name "$cluster" "$image"
		fi
		if [[ $image == *@* || ${image##*/} != *:* ]]; then
			echo "KUBERAY_IMAGE must use an explicit repository:tag for the pinned chart." >&2
			return 1
		fi
		install_args+=(--set-string "image.repository=${image%:*}"
			--set-string "image.tag=${image##*:}" --set image.pullPolicy=IfNotPresent
			--set 'featureGates[0].name=KubernetesWAS' --set 'featureGates[0].enabled=true')
	else
		install_args+=(--repo https://ray-project.github.io/kuberay-helm/ --version 1.7.1)
		if resources="$(kubectl get --raw /apis/scheduling.k8s.io/v1alpha2 2>/dev/null)" &&
			[[ $resources =~ \"name\"[[:space:]]*:[[:space:]]*\"podgroups\" ]]; then
			install_args+=(--set 'featureGates[0].name=KubernetesWAS' --set 'featureGates[0].enabled=true')
		fi
	fi
	echo "[kuberay] Installing KubeRay operator..."
	helm upgrade --install kuberay-operator "$chart" "${install_args[@]}"
}

function storage::has_default_class() {
	kubectl get storageclass \
		-o go-template='{{range .items}}{{if or (eq (index .metadata.annotations "storageclass.kubernetes.io/is-default-class") "true") (eq (index .metadata.annotations "storageclass.beta.kubernetes.io/is-default-class") "true")}}{{.metadata.name}}{{"\n"}}{{end}}{{end}}' 2>/dev/null |
		grep -q .
}

function storage::install_default_local_path() {
	if storage::has_default_class; then
		echo "[storage] Default StorageClass already exists."
		return
	fi

	echo "[storage] No default StorageClass found; installing local-path provisioner..."
	helm upgrade --install local-path-provisioner "$LOCAL_PATH_PROVISIONER_CHART" \
		--version "$LOCAL_PATH_PROVISIONER_VERSION" \
		--namespace local-path-storage --create-namespace \
		--set storageClass.defaultClass=true \
		--set storageClass.provisionerName=rancher.io/local-path \
		--wait --timeout=120s
	if ! storage::has_default_class; then
		echo "[storage] local-path provisioner installed, but no default StorageClass was found." >&2
		exit 1
	fi
}

function kwok::install() {
	echo "[kwok] Installing the KWOK controller and fast stage configuration..."
	helm repo add kwok "$KWOK_CHART_REPO" --force-update
	local workers="${KWOK_WORKERS:-16}" node_stage_workers="${KWOK_NODE_STAGE_WORKERS:-4}"
	[[ $workers =~ ^[1-9][0-9]*$ && $node_stage_workers =~ ^[1-9][0-9]*$ ]] || {
		echo "KWOK_WORKERS and KWOK_NODE_STAGE_WORKERS must be positive integers" >&2
		return 1
	}
	# The pinned chart embeds the controller configuration directly.
	helm pull kwok/kwok --version "$KWOK_CHART_VERSION" --untar --untardir "$SLURM_BRIDGE_TMP"
	sed -i.bak \
		-e "s/nodeLeaseParallelism: 4/nodeLeaseParallelism: $workers/" \
		-e "s/podPlayStageParallelism: 4/podPlayStageParallelism: $workers/" \
		-e "s/nodePlayStageParallelism: 4/nodePlayStageParallelism: $node_stage_workers/" \
		"$SLURM_BRIDGE_TMP/kwok/conf/kwok.yaml"
	# The config is mounted via subPath, so a config change must roll the controller.
	local deployment="$SLURM_BRIDGE_TMP/kwok/templates/deployment.yaml"
	awk '{print}
		/^spec:$/ {print "  strategy: {type: Recreate}"}
		/^    metadata:$/ {
			print "      annotations:"
			print "        checksum/config: {{ .Files.Get \"conf/kwok.yaml\" | sha256sum }}"
		}' "$deployment" >"$SLURM_BRIDGE_TMP/kwok-deployment.yaml"
	mv "$SLURM_BRIDGE_TMP/kwok-deployment.yaml" "$deployment"
	# Helm's server-side apply keeps API-defaulted rollingUpdate fields on upgrades.
	local strategy
	strategy=$(kubectl get deployment kwok-controller -n kube-system --ignore-not-found -o jsonpath='{.spec.strategy.type}')
	if [[ $strategy == RollingUpdate ]]; then
		kubectl patch deployment kwok-controller -n kube-system --type=merge \
			-p '{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null}}}'
	fi
	# Kind has a schedulable control-plane node. Existing clusters choose their own placement.
	local controller_values=(--set hostNetwork=true)
	if ! $OPT_EXISTING_CLUSTER; then
		controller_values+=(--set-string 'nodeSelector.node-role\.kubernetes\.io/control-plane=')
	fi
	helm upgrade --install kwok "$SLURM_BRIDGE_TMP/kwok" \
		--namespace kube-system --create-namespace \
		"${controller_values[@]}" \
		--wait --timeout=120s
	helm upgrade --install kwok-stage-fast kwok/stage-fast \
		--version "$KWOK_CHART_VERSION" \
		--namespace kube-system --create-namespace \
		--wait --timeout=120s
	kubectl apply -f "$SCRIPT_DIR/kwok-stages.yaml"
	kubectl rollout status deployment/kwok-controller \
		--namespace kube-system --timeout=120s
}

function metrics::install() {
	local config_dir="$SCRIPT_DIR/metrics"

	echo "[metrics] Installing kube-prometheus-stack..."
	helm repo add prometheus-community "$KUBE_PROMETHEUS_STACK_CHART_REPO" --force-update
	helm upgrade --install prometheus prometheus-community/kube-prometheus-stack \
		--version "$KUBE_PROMETHEUS_STACK_CHART_VERSION" \
		--namespace monitoring --create-namespace \
		--values "$config_dir/values.yaml" \
		--wait --timeout=300s
	kubectl apply --kustomize "$config_dir"
	kubectl wait --for=create pod \
		--namespace monitoring \
		--selector=app.kubernetes.io/name=prometheus \
		--timeout=120s
	kubectl wait --for=condition=Ready pod \
		--namespace monitoring \
		--selector=app.kubernetes.io/name=prometheus \
		--timeout=300s
	kubectl wait --for=condition=Available deployment/prometheus-grafana \
		--namespace monitoring \
		--timeout=300s
	echo "[metrics] Ready. Forward the Prometheus UI with:"
	echo "kubectl --namespace monitoring port-forward service/prometheus-kube-prometheus-prometheus 9090:9090"
	echo "[metrics] Forward the Grafana UI with:"
	echo "kubectl --namespace monitoring port-forward service/prometheus-grafana 3000:80"
	echo "[metrics] Grafana username: admin"
	echo "[metrics] Read the Grafana password with:"
	echo "kubectl --namespace monitoring get secret prometheus-grafana --output=jsonpath='{.data.admin-password}' | base64 --decode"
}

function slurm-stack::prerequisites() {
	local chartName
	chartName="cert-manager"
	if ! helm::find "$chartName"; then
		echo "[slurm] Installing cert-manager..."
		helm install "$chartName" oci://quay.io/jetstack/charts/cert-manager \
			--namespace "$chartName" --create-namespace \
			--set 'crds.enabled=true'
	fi
}

function slurm-stack::install() {
	local operator_path
	local ref="$OPT_SLURM_OPERATOR_REF"
	local repo="$OPT_SLURM_OPERATOR_REPO"

	slurm-stack::prerequisites

	operator_path="$(git::checkout slurm-operator "$repo" "$ref")"
	make -C "$operator_path" values-dev
	slurm-operator-crds::install_from_source "$operator_path"
	slurm-operator::install_from_source "$operator_path"
	slurm::install_from_source "$operator_path"

	slurm::configure_for_bridge "$operator_path/helm/slurm"
}

function slurm-operator-crds::install_from_source() {
	local operator_path="$1"

	echo "[slurm] Installing slurm-operator CRDs..."
	(
		cd "$operator_path/helm/slurm-operator-crds"
		skaffold run
	)
}

function slurm-operator::install_from_source() {
	local operator_path="$1"

	echo "[slurm] Installing slurm-operator..."
	(
		cd "$operator_path/helm/slurm-operator"
		skaffold run
	)
	slurm-operator::wait
}

function slurm-operator::wait() {
	kubectl wait --for=condition=Available deployment/slurm-operator-webhook \
		-n slinky --timeout=120s || return 1

	# Pod readiness can precede Service routing updates. Exercise admission from
	# the API server without persisting a resource or requiring a running Slurm.
	echo "[slurm] Waiting for slurm-operator webhook admission..."
	local deadline=$((SECONDS + 120))
	local output=""
	local request_timeout
	while ((SECONDS < deadline)); do
		request_timeout=$((deadline - SECONDS))
		if ((request_timeout <= 0)); then
			break
		fi
		if ((request_timeout > 10)); then
			request_timeout=10
		fi
		if output="$(
			kubectl create --dry-run=server --namespace=slinky \
				--request-timeout="${request_timeout}s" -f - 2>&1 <<-EOF
					apiVersion: slinky.slurm.net/v1beta1
					kind: RestApi
					metadata:
					  generateName: slurm-operator-webhook-check-
					spec:
					  controllerRef:
					    name: slurm-operator-webhook-check
				EOF
		)"; then
			echo "[slurm] Slurm-operator webhook admission is ready."
			return 0
		fi
		sleep 2
	done

	echo "[slurm] Timed out waiting for slurm-operator webhook admission after 120s." >&2
	printf '%s\n' "$output" >&2
	return 1
}

function slurm::install_from_source() {
	local operator_path="$1"

	echo "[slurm] Installing Slurm..."
	(
		cd "$operator_path/helm/slurm"
		skaffold run
	)
}

function slurm::configure_for_bridge() {
	local chart="$1"
	local chartName="slurm"
	local mode_values="$SCRIPT_DIR/slurm-bridge-${OPT_SLURM_NODE_MODE}.yaml"
	if [[ $OPT_SLURM_NODE_MODE == "$SLURM_NODE_MODE_HYBRID" ]] &&
		helm::find dra-driver-nvidia-gpu && ! helm::find dra-example-driver; then
		# Example GPUs occupy the first Slurm GPU indices in the shared fixture.
		# Drop them from both gres.conf and the NodeSet when only NVIDIA supplies GPUs.
		local nvidia_values="$SLURM_BRIDGE_TMP/slurm-bridge-hybrid-nvidia.yaml"
		sed -E \
			-e '/Name=gpu Type=gpu\.example\.com /d' \
			-e 's/gpu:gpu\.example\.com:[0-9]+,//' \
			-e 's/,gpu:gpu\.example\.com:[0-9]+$//' \
			"$mode_values" >"$nvidia_values"
		mode_values="$nvidia_values"
	fi
	local values_args=(
		--values "$SCRIPT_DIR/slurm-bridge-common.yaml"
		--values "$mode_values"
	)
	if [[ -n ${SLURM_VALUES:-} ]]; then
		values_args+=(--values "$SLURM_VALUES")
	fi

	echo "[slurm] Configuring Slurm for slurm-bridge..."
	case "$OPT_SLURM_NODE_MODE" in
	"$SLURM_NODE_MODE_EXTERNAL")
		helm upgrade "$chartName" "$chart" \
			--namespace slurm --create-namespace \
			--reuse-values \
			--wait \
			"${values_args[@]}"
		;;
	"$SLURM_NODE_MODE_HYBRID")
		# Apply controller configuration before creating the NodeSet. Otherwise,
		# NodeSet reconciliation can back off while slurmctld is restarting.
		helm upgrade "$chartName" "$chart" \
			--namespace slurm --create-namespace \
			--reuse-values \
			--wait \
			"${values_args[@]}" \
			--set nodesets.slurm-bridge.enabled=false
		helm upgrade "$chartName" "$chart" \
			--namespace slurm --create-namespace \
			--reuse-values \
			--wait \
			--set nodesets.slurm-bridge.enabled=true
		slurm::wait_hybrid_nodes_ready
		;;
	*)
		echo "[slurm] Unsupported slurm node mode: $OPT_SLURM_NODE_MODE" >&2
		exit 1
		;;
	esac
}

function slurm::wait_hybrid_nodes_ready() {
	local bridge_nodes
	local desired_nodes

	bridge_nodes="$(kubectl get nodes -l scheduler.slinky.slurm.net/slurm-bridge=worker \
		-o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' | sort)"
	desired_nodes="$(printf '%s\n' "$bridge_nodes" | sed '/^$/d' | wc -l | tr -d ' ')"
	if [ "$desired_nodes" -eq 0 ]; then
		echo "[slurm] No hybrid worker nodes found." >&2
		exit 1
	fi

	if ! kubectl wait nodeset/slurm-worker-slurm-bridge -n slurm \
		--for=jsonpath='{.status.readyReplicas}'="$desired_nodes" --timeout=150s; then
		# Slurm startup failures can leave NodeSet reconciliation in backoff.
		echo "[slurm] Hybrid workers are not ready; requesting NodeSet reconciliation and waiting another 150s..."
		kubectl annotate nodeset/slurm-worker-slurm-bridge -n slurm \
			"test.slinky.slurm.net/reconcile-at=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
			--overwrite
		kubectl wait nodeset/slurm-worker-slurm-bridge -n slurm \
			--for=jsonpath='{.status.readyReplicas}'="$desired_nodes" --timeout=150s
	fi
}

function slurm-bridge::secret() {
	kubectl apply -f "${SCRIPT_DIR}"/token.yaml
}

# Drivers may publish list attributes only when the API server accepts them.
function dra::list_type_attributes_enabled() {
	local metrics
	metrics="$(kubectl get --raw /metrics 2>/dev/null)" || return 1
	grep -q '^kubernetes_feature_enabled{name="DRAListTypeAttributes",[^}]*} 1$' <<<"$metrics"
}

# Applies a JSON patch unless the DaemonSet already has the named volume.
function dra::patch_daemonset_once() {
	local namespace="$1"
	local daemonset="$2"
	local volume="$3"
	local patch="$4"
	local volumes
	volumes="$(kubectl -n "$namespace" get daemonset "$daemonset" -o jsonpath='{.spec.template.spec.volumes[*].name}')"
	if [[ " $volumes " != *" $volume "* ]]; then
		kubectl -n "$namespace" patch daemonset "$daemonset" --type=json --patch-file="$patch"
	fi
}

function dra-example-driver::install() {
	local version="0.4.0"
	local chart="oci://registry.k8s.io/dra-example-driver/charts/dra-example-driver"
	local values="$SLURM_BRIDGE_TMP/dra-example-driver-values.yaml"

	cat <<EOF >"$values"
kubeletPlugin:
  numDevices: 4
  nodeSelector:
    scheduler.slinky.slurm.net/slurm-bridge: "worker"
  tolerations:
    - key: "slinky.slurm.net/managed-node"
      operator: "Equal"
      value: "slurm-bridge-scheduler"
      effect: "NoExecute"
EOF

	helm upgrade --install dra-example-driver "$chart" \
		--version "$version" \
		--namespace dra-example-driver \
		--create-namespace \
		--values "$values" \
		--wait --timeout=120s
}

function dra-driver-cpu::install() {
	local server_version
	server_version=$(kubectl version -o yaml | awk '$1 == "serverVersion:" {server=1} server && $1 == "gitVersion:" {print $2}')
	if [[ -z $server_version ]]; then
		echo "Could not determine the Kubernetes server version for CPU DRA." >&2
		return 1
	fi
	if ! tool::version_ge "${server_version#v}" "1.36.0"; then
		echo "Skipping CPU DRA: Kubernetes 1.36 or newer is required (server: $server_version)."
		return
	fi
	local config_dir="$SCRIPT_DIR/dra-driver-cpu"
	local source_dir image image_repository image_tag
	source_dir=$("$config_dir/build.sh" --prepare)
	if $OPT_EXISTING_CLUSTER; then
		if [[ -z ${DRA_CPU_IMAGE:-} ]]; then
			echo "Set DRA_CPU_IMAGE to an image built with hack/dra-driver-cpu/build.sh and made available to this cluster." >&2
			return 1
		fi
		image="$DRA_CPU_IMAGE"
	else
		"$config_dir/build.sh" --build
		image=$("$config_dir/build.sh" --image)
		local context cluster
		context=$(kubectl config current-context)
		cluster="${context#kind-}"
		if [[ $context == "$cluster" ]]; then
			echo "CPU driver image loading requires an explicitly selected Kind context." >&2
			return 1
		fi
		kind load docker-image --name "$cluster" "$image"
	fi
	if [[ $image == *@* || ${image##*/} != *:* ]]; then
		echo "DRA_CPU_IMAGE must use an explicit repository:tag for the pinned CPU chart." >&2
		return 1
	fi
	image_repository="${image%:*}"
	image_tag="${image##*:}"
	local values_args=(--values "$config_dir/values.yaml")
	# Hybrid slurmd registers the host CPU geometry, which must match DRA.
	if $MOCK_NVML && [[ $OPT_SLURM_NODE_MODE == "$SLURM_NODE_MODE_EXTERNAL" ]]; then
		kubectl apply -f "$config_dir/mock-numa-sysfs.yaml"
		values_args+=(--values "$config_dir/mock-numa-values.yaml")
	fi
	helm upgrade --install dra-driver-cpu "$source_dir/deployment/helm/dra-driver-cpu" \
		--namespace kube-system \
		"${values_args[@]}" \
		--set-string "image.repository=$image_repository" \
		--set-string "image.tag=$image_tag"
	kubectl -n kube-system rollout status daemonset/dracpu --timeout=300s
}

function dra-driver-google-tpu::install() {
	local config_dir="$SCRIPT_DIR/dra-driver-google-tpu"
	local source_dir image
	local values_args=(--values "$config_dir/values.yaml")
	source_dir=$("$config_dir/build.sh" --prepare)
	if $OPT_EXISTING_CLUSTER; then
		if [[ -z ${DRA_TPU_IMAGE:-} ]]; then
			echo "Set DRA_TPU_IMAGE to a tagged build of hack/dra-driver-google-tpu/build.sh available to this cluster." >&2
			return 1
		fi
		image="$DRA_TPU_IMAGE"
	else
		"$config_dir/build.sh" --build
		image=$("$config_dir/build.sh" --image)
		local context cluster
		context=$(kubectl config current-context)
		cluster="${context#kind-}"
		if [[ $context == "$cluster" ]]; then
			echo "TPU driver image loading requires an explicitly selected Kind context." >&2
			return 1
		fi
		kind load docker-image --name "$cluster" "$image"
		values_args+=(--values "$config_dir/kind-values.yaml")
	fi
	if [[ $image == *@* || ${image##*/} != *:* ]]; then
		echo "DRA_TPU_IMAGE must use an explicit repository:tag for the pinned TPU chart." >&2
		return 1
	fi
	helm upgrade --install dra-tpu "$source_dir/deployments/helm/dra-driver-google-tpu" \
		--namespace dra-driver-google-tpu --create-namespace \
		"${values_args[@]}" \
		--set-string "image.repository=${image%:*}" \
		--set-string "image.tag=${image##*:}" \
		--wait --timeout=300s
	kubectl apply -f "$SCRIPT_DIR/examples/dra/tpu/deviceclass-alias.yaml"
}

function dra-driver-nvidia-gpu::install() {
	local version="0.5.1"
	local chart="oci://registry.k8s.io/dra-driver-nvidia/charts/dra-driver-nvidia-gpu"
	local config_dir="$SCRIPT_DIR/dra-driver-nvidia-gpu"
	local values_args=(--values "$config_dir/values.yaml")

	if $MOCK_NVML; then
		values_args+=(--values "$config_dir/mock-values.yaml")
		nvml-mock::wait_imex
	fi
	if dra::list_type_attributes_enabled; then
		values_args+=(--set featureGates.DRAListTypeAttributes=true)
	fi

	helm upgrade --install dra-driver-nvidia-gpu "$chart" \
		--version "$version" \
		--namespace dra-driver-nvidia-gpu \
		--create-namespace \
		"${values_args[@]}" \
		--wait --timeout=180s
	if $MOCK_NVML; then
		dra::patch_daemonset_once dra-driver-nvidia-gpu dra-driver-nvidia-gpu-kubelet-plugin \
			nvml-mock-sysfs "$config_dir/mock-numa-patch.yaml"
		kubectl -n dra-driver-nvidia-gpu rollout status daemonset/dra-driver-nvidia-gpu-kubelet-plugin --timeout=180s
	fi
}

function nvml-mock::install() {
	local version="0.6.0"
	local chart="oci://ghcr.io/nvidia/k8s-test-infra/chart/nvml-mock"
	local config_dir="$SCRIPT_DIR/nvml-mock"

	helm upgrade --install nvml-mock "$chart" \
		--version "$version" \
		--namespace nvml-mock \
		--create-namespace \
		--values "$config_dir/values.yaml" \
		--wait --timeout=180s
	# nvml-mock leaves nvidia.com/ labels to NFD and GFD, which Kind does not run.
	kubectl label nodes -l scheduler.slinky.slurm.net/slurm-bridge=worker \
		nvidia.com/gpu.present=true --overwrite
}

# The compute-domain kubelet plugin looks for IMEX only when it starts.
function nvml-mock::wait_imex() {
	local staged="/var/lib/nvml-mock/driver/usr/bin/nvidia-imex.real"
	local deadline=$((SECONDS + 300))
	local pod
	local missing
	while :; do
		missing=""
		for pod in $(kubectl -n nvml-mock get pods -l app.kubernetes.io/name=nvml-mock -o name); do
			kubectl -n nvml-mock exec "$pod" -- test -f "$staged" 2>/dev/null || missing+=" $pod"
		done
		if [ -z "$missing" ]; then
			return 0
		fi
		if ((SECONDS >= deadline)); then
			echo "[nvml-mock] IMEX is not staged on:$missing" >&2
			return 1
		fi
		sleep 5
	done
}

function nvml-mock::uninstall() {
	if helm::find nvml-mock; then
		kubectl label nodes -l scheduler.slinky.slurm.net/slurm-bridge=worker \
			nvidia.com/gpu.present-
	fi
	helm uninstall nvml-mock \
		--namespace nvml-mock \
		--ignore-not-found \
		--wait --timeout=180s
}

function dra-driver-sriov::install() {
	local version="0.0.0-6c3982c"
	local chart="oci://ghcr.io/k8snetworkplumbingwg/dra-driver-sriov-chart"
	local config_dir="$SCRIPT_DIR/dra-driver-sriov"

	kubectl apply -f "$config_dir/network-attachment-definition-crd.yaml"
	kubectl wait --for=condition=Established \
		crd/network-attachment-definitions.k8s.cni.cncf.io --timeout=60s

	helm upgrade --install dra-driver-sriov "$chart" \
		--version "$version" \
		--namespace dra-driver-sriov \
		--create-namespace \
		--values "$config_dir/values.yaml" \
		--wait --timeout=120s

	# Existing clusters use their real host sysfs. The synthetic sysfs overlay is
	# only needed for the Kind fixture configured by kind::configure_sriov_devices.
	if $OPT_EXISTING_CLUSTER; then
		return
	fi

	# The pinned upstream chart does not expose arbitrary pod volumes or env.
	# Shadow only PCI and network discovery paths in the plugin so it sees the Kind
	# fixture while runtime hooks retain access to host DMI and other sysfs paths.
	local daemonset="dra-driver-sriov-dra-driver-sriov-chart-kubeletplugin"
	kubectl patch daemonset "$daemonset" \
		--namespace dra-driver-sriov \
		--type strategic \
		--patch-file "$config_dir/kind-fake-sys-patch.yaml"
	kubectl rollout status daemonset/"$daemonset" \
		--namespace dra-driver-sriov --timeout=120s
}

function dranet::install() {
	local version="v1.5.0"
	local chart="oci://registry.k8s.io/networking/charts/dranet"
	local config_dir="$SCRIPT_DIR/dranet"
	local feature_gates="PersistentResourceSliceAttributes=true"
	if dra::list_type_attributes_enabled; then
		feature_gates+=",DRAListTypeAttributes=true"
	fi

	helm upgrade --install dranet "$chart" \
		--version "$version" \
		--namespace kube-system \
		--values "$config_dir/values.yaml" \
		--set-literal "args.featureGates=$feature_gates"
	if $MOCK_NVML; then
		dra::patch_daemonset_once kube-system dranet mock-pci-devices "$config_dir/mock-numa-patch.yaml"
	fi
	kubectl -n kube-system rollout status daemonset/dranet --timeout=120s
}

function slurm-bridge::configure_e2e_device_profiles() {
	if ! helm::find slurm-bridge; then
		echo "[slurm-bridge] Slurm Bridge is not installed; skipping e2e device profile configuration."
		return 0
	fi

	local chart_args=("$ROOT_DIR/helm/slurm-bridge")
	if [ -n "$OPT_BRIDGE_VERSION" ]; then
		chart_args=("$BRIDGE_CHART" --version "$OPT_BRIDGE_VERSION")
	fi

	helm upgrade slurm-bridge "${chart_args[@]}" \
		--namespace slurm \
		--reuse-values \
		--values "$SCRIPT_DIR/e2e-device-profiles.yaml" \
		--wait \
		--timeout 120s
}

function main::help() {
	cat <<EOF
$(basename "$0") - Manage a kind cluster for a slurm-bridge slurm-bridge-demo

	usage: $(basename "$0") [--config=KIND_CONFIG_PATH] [--existing-cluster]
	        [--recreate|--delete]
	        [--core|--prereqs][--extras][--all] [--registry=REPO]
	        [--dra-example-driver] [--dra-driver-cpu] [--dra-driver-google-tpu]
	        [--dra-driver-sriov] [--dra-driver-nvidia-gpu] [--dranet] [--kuberay] [--kwok] [--metrics]
	        [--slurm-node-mode=MODE] [--bridge-version=VERSION]
	        [--slurm-operator-repo=URL] [--slurm-operator-ref=REF]
	        [--print-image] [-h|--help] [--debug] [KIND_CLUSTER_NAME]

KIND OPTIONS:
	--config=PATH       Use the specified kind config when creating.
	                    Can also be set with KIND_CONFIG.
	--print-image       Print the selected node image and exit without creating a cluster.
	                    KUBERNETES_VERSION selects v1.35, v1.36 or v1.37 (default).
	                    Set KIND_NODE_IMAGE to override the node image for all nodes.
	--existing-cluster  Use the current kubectl context instead of creating or switching to a kind cluster.
	--registry=REPO     Push locally built images to REPO with Skaffold before deploying.
	                    Can also be set with SKAFFOLD_DEFAULT_REPO.
	--recreate          Delete the Kind cluster and continue.
	--delete            Delete the Kind cluster and exit.

HELM OPTIONS:
	--all               Equivalent of: --core --extras
	--extras            Install all DRA driver fixtures and the KubeRay operator.
	--core              Install the slurm-bridge stack.
	--prereqs           Install slurm-bridge prerequisites only.
	--dra-driver-cpu    Install dra-driver-cpu on Kubernetes 1.36 or newer.
	--dra-driver-google-tpu Install Google TPU DRA with four fake v4 chips per Kind worker.
	                    With --existing-cluster, set DRA_TPU_IMAGE to the pinned build.
	--dra-example-driver Install DRA driver: dra-example-driver
	--dra-driver-nvidia-gpu Install DRA driver: dra-driver-nvidia-gpu
	                    Set MOCK_NVML=true to expose fake GPUs on Kind workers.
	                    It also mocks a two-NUMA-node GPU and DRANET topology, and
	                    the CPU topology for external Slurm nodes, and enables
	                    NVIDIA ComputeDomains on the mocked NVLink fabric.
	--dra-driver-sriov  Install SR-IOV DRA; Kind also gets synthetic VF/PTP fixtures.
	--dranet            Install DRA driver: DRANET
	--kuberay           Install KubeRay, enabling native PodGroups when available.
	                    Kubernetes 1.37 builds a pinned upstream operator image.
	                    With --existing-cluster, set KUBERAY_IMAGE to that build.
	--kwok              Install KWOK and its fast stage configuration.
	--metrics           Install metrics collection for Slurm Bridge.

SLURM OPTIONS:
	SLURM_VALUES        Optional Helm values file applied after the bridge defaults.
	--slurm-node-mode=MODE
	                    Configure Slurm nodes as external or hybrid. Default: $OPT_SLURM_NODE_MODE.
	--slurm-operator-repo=URL
	                    Clone slurm-operator from URL. Default: $OPT_SLURM_OPERATOR_REPO.
	                    Can also be set with SLURM_OPERATOR_REPO.
	--slurm-operator-ref=REF
	                    Clone slurm-operator from REF. Default: $OPT_SLURM_OPERATOR_REF.
	                    Can also be set with SLURM_OPERATOR_REF.
	--bridge-version=VERSION
	                    With --core, install the released slurm-bridge chart VERSION from
	                    $BRIDGE_CHART instead of building from source.
	                    Used as the baseline for upgrade tests.
	                    Can also be set with SLURM_BRIDGE_VERSION.

HELP OPTIONS:
	--debug             Show script debug information.
	-h, --help          Show this help message.

EOF
}

function main::validate_options() {
	if $OPT_EXISTING_CLUSTER && { $OPT_DELETE || $OPT_RECREATE; }; then
		echo "--existing-cluster cannot be used with --delete or --recreate." >&2
		exit 1
	fi
	if $OPT_CORE && $OPT_PREREQS; then
		echo "--core and --prereqs cannot be used together." >&2
		exit 1
	fi
}

function main() {
	if $OPT_DEBUG; then
		set -x
	fi
	main::validate_options
	if $OPT_PRINT_IMAGE; then
		kind::defaults
		printf '%s\n' "$KIND_NODE_IMAGE"
		return
	fi
	if ! $OPT_EXISTING_CLUSTER && ! $OPT_DELETE; then
		tool::require_version kind "$KIND_VERSION" "https://kind.sigs.k8s.io/" exact
		kind::defaults
	fi
	local cluster_name="${1:-"kind"}"
	if $OPT_DELETE || $OPT_RECREATE; then
		kind::delete "$cluster_name"
		$OPT_DELETE && return
	fi

	if $OPT_EXISTING_CLUSTER; then
		cluster::use_existing
	else
		kind::start "$cluster_name" "$OPT_CONFIG"
	fi

	make -C "$ROOT_DIR" values-dev || true

	if $OPT_KUBERAY; then
		kuberay::install
	fi
	if $OPT_KWOK; then
		kwok::install
	fi
	if $OPT_DRA_DRIVER_CPU; then
		dra-driver-cpu::install
	fi
	if $OPT_DRA_DRIVER_GOOGLE_TPU; then
		dra-driver-google-tpu::install
	fi
	if $OPT_DRA_EXAMPLE_DRIVER; then
		dra-example-driver::install
	fi
	if $OPT_DRA_DRIVER_NVIDIA_GPU; then
		if $MOCK_NVML; then
			nvml-mock::install
		else
			nvml-mock::uninstall
		fi
		dra-driver-nvidia-gpu::install
	fi
	if $OPT_DRA_DRIVER_SRIOV; then
		dra-driver-sriov::install
	fi
	if $OPT_DRANET; then
		dranet::install
	fi
	if $OPT_PREREQS; then
		slurm-bridge::prerequisites
	elif $OPT_CORE; then
		slurm-bridge::install
	fi
	if $OPT_DRA_EXAMPLE_DRIVER || $OPT_DRANET || $OPT_DRA_DRIVER_GOOGLE_TPU || { $OPT_DRA_DRIVER_NVIDIA_GPU && $MOCK_NVML; } || { $OPT_DRA_DRIVER_SRIOV && ! $OPT_EXISTING_CLUSTER; }; then
		slurm-bridge::configure_e2e_device_profiles
	fi
	if $OPT_DRA_DRIVER_SRIOV && ! $OPT_EXISTING_CLUSTER; then
		kubectl apply -f "$SCRIPT_DIR/examples/dra/sriov/setup.yaml"
	fi
	if $OPT_METRICS; then
		metrics::install
	fi
}

OPT_DEBUG=false
OPT_RECREATE=false
OPT_CONFIG="${KIND_CONFIG:-}"
OPT_PRINT_IMAGE=false
OPT_DELETE=false
OPT_EXISTING_CLUSTER=false
OPT_CORE=false
OPT_PREREQS=false
OPT_REGISTRY="${SKAFFOLD_DEFAULT_REPO:-}"
OPT_EXTRAS=false
OPT_KUBERAY=false
OPT_DRA_DRIVER_CPU=false
OPT_DRA_DRIVER_GOOGLE_TPU=false
OPT_DRA_DRIVER_SRIOV=false
OPT_DRA_EXAMPLE_DRIVER=false
OPT_DRA_DRIVER_NVIDIA_GPU=false
MOCK_NVML="${MOCK_NVML:-false}"
OPT_DRANET=false
OPT_KWOK=false
OPT_METRICS=false
OPT_SLURM_OPERATOR_REPO="${SLURM_OPERATOR_REPO:-https://github.com/SlinkyProject/slurm-operator.git}"
OPT_SLURM_OPERATOR_REF="${SLURM_OPERATOR_REF:-main}"
OPT_SLURM_NODE_MODE="$SLURM_NODE_MODE_EXTERNAL"
OPT_BRIDGE_VERSION="${SLURM_BRIDGE_VERSION:-}"

case "$MOCK_NVML" in
true | false) ;;
*)
	echo "MOCK_NVML must be either true or false" >&2
	exit 1
	;;
esac

SHORT="+h"
LONG="all,recreate,config:,print-image,delete,debug,existing-cluster,registry:,core,prereqs,extras,kuberay,dra-driver-cpu,dra-driver-google-tpu,dra-driver-sriov,dra-example-driver,dra-driver-nvidia-gpu,dranet,kwok,metrics,slurm-operator-repo:,slurm-operator-ref:,slurm-node-mode:,bridge-version:,help"
OPTS="$(getopt -a --options "$SHORT" --longoptions "$LONG" -- "$@")"
eval set -- "${OPTS}"
while :; do
	case "$1" in
	--debug)
		OPT_DEBUG=true
		shift
		;;
	--recreate)
		OPT_RECREATE=true
		shift
		;;
	--config)
		OPT_CONFIG="$2"
		shift 2
		;;
	--print-image)
		OPT_PRINT_IMAGE=true
		shift
		;;
	--delete)
		OPT_DELETE=true
		shift
		;;
	--existing-cluster)
		OPT_EXISTING_CLUSTER=true
		shift
		;;
	--registry)
		OPT_REGISTRY="$2"
		if [ -z "$OPT_REGISTRY" ]; then
			echo "--registry requires a non-empty REPO" >&2
			exit 1
		fi
		export SKAFFOLD_DEFAULT_REPO="$OPT_REGISTRY"
		shift 2
		;;
	--core)
		OPT_CORE=true
		shift
		;;
	--prereqs)
		OPT_PREREQS=true
		shift
		;;
	--slurm-node-mode)
		OPT_SLURM_NODE_MODE="$2"
		case "$OPT_SLURM_NODE_MODE" in
		"$SLURM_NODE_MODE_EXTERNAL" | "$SLURM_NODE_MODE_HYBRID") ;;
		*)
			echo "--slurm-node-mode must be one of: $SLURM_NODE_MODE_EXTERNAL, $SLURM_NODE_MODE_HYBRID" >&2
			exit 1
			;;
		esac
		shift 2
		;;
	--slurm-operator-repo)
		OPT_SLURM_OPERATOR_REPO="$2"
		if [ -z "$OPT_SLURM_OPERATOR_REPO" ]; then
			echo "--slurm-operator-repo requires a non-empty URL" >&2
			exit 1
		fi
		shift 2
		;;
	--slurm-operator-ref)
		OPT_SLURM_OPERATOR_REF="$2"
		if [ -z "$OPT_SLURM_OPERATOR_REF" ]; then
			echo "--slurm-operator-ref requires a non-empty REF" >&2
			exit 1
		fi
		shift 2
		;;
	--bridge-version)
		OPT_BRIDGE_VERSION="$2"
		if [ -z "$OPT_BRIDGE_VERSION" ]; then
			echo "--bridge-version requires a non-empty VERSION" >&2
			exit 1
		fi
		shift 2
		;;
	--extras)
		OPT_EXTRAS=true
		shift
		;;
	--kuberay)
		OPT_KUBERAY=true
		shift
		;;
	--dra-driver-cpu)
		OPT_DRA_DRIVER_CPU=true
		shift
		;;
	--dra-driver-google-tpu)
		OPT_DRA_DRIVER_GOOGLE_TPU=true
		shift
		;;
	--dra-driver-sriov)
		OPT_DRA_DRIVER_SRIOV=true
		shift
		;;
	--dra-example-driver)
		OPT_DRA_EXAMPLE_DRIVER=true
		shift
		;;
	--dra-driver-nvidia-gpu)
		OPT_DRA_DRIVER_NVIDIA_GPU=true
		shift
		;;
	--dranet)
		OPT_DRANET=true
		shift
		;;
	--kwok)
		OPT_KWOK=true
		shift
		;;
	--metrics)
		OPT_METRICS=true
		shift
		;;
	--all)
		OPT_CORE=true
		OPT_EXTRAS=true
		shift
		;;
	-h | --help)
		main::help
		shift
		exit 0
		;;
	--)
		shift
		break
		;;
	*)
		echo "Unknown option: $1" >&2
		exit 1
		;;
	esac
done

if $OPT_EXTRAS; then
	OPT_DRA_DRIVER_GOOGLE_TPU=true
	OPT_DRA_DRIVER_SRIOV=true
	OPT_KUBERAY=true
	OPT_DRA_DRIVER_CPU=true
	OPT_DRA_EXAMPLE_DRIVER=true
	OPT_DRA_DRIVER_NVIDIA_GPU=true
	OPT_DRANET=true
fi

main "$@"
