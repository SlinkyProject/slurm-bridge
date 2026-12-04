#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (C) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
# Run against an explicitly prepared, dedicated benchmark cluster.
set -euo pipefail
cd "$(dirname "$0")/../.."
for input in CONTEXT CONFIG_DIR ARTIFACTS_ROOT SPEEDUP TIMEOUT KNAVIGATOR KNAVIGATOR_VERSION; do
	[[ -n ${!input:-} ]] || {
		echo "error: $input is required; use make benchmark" >&2
		exit 2
	}
done
command -v jq >/dev/null || {
	echo 'error: jq is required' >&2
	exit 2
}
run_id="${BENCHMARK_RUN_ID:-$(date -u +%Y%m%d-%H%M%S)-${RANDOM}}"
namespace="benchmark-${run_id}"
[[ $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ && ${#namespace} -le 63 ]] || {
	echo 'BENCHMARK_RUN_ID must form a valid Kubernetes namespace' >&2
	exit 2
}
artifacts="${ARTIFACTS_ROOT}/${run_id}"
mkdir -p "$ARTIFACTS_ROOT"
mkdir "$artifacts" # Refuse to overwrite a previous run.
template=podgroup.yaml.tmpl
[[ -f "$CONFIG_DIR/$template" ]] || template=composite.yaml.tmpl
for file in nodes.yaml "$template" kwok-stage.yaml; do
	cp "$CONFIG_DIR/$file" "$artifacts/$file"
done
cp "${WORKLOAD:-$CONFIG_DIR/workload.yaml}" "$artifacts/workload.yaml"
# RegisterObj submits each top-level document once per trace entry. Templates
# that delegate Job creation to a controller retain the one-Job-per-entry check.
jobs_per_submission=$(awk '/^kind:[[:space:]]*Job[[:space:]]*$/ {jobs++}
 END {print jobs ? jobs : 1}' "$artifacts/$template")
# Optional, so configuration bundles without DRA keep working.
if [[ -f "$CONFIG_DIR/deviceclasses.yaml" ]]; then
	cp "$CONFIG_DIR/deviceclasses.yaml" "$artifacts/deviceclasses.yaml"
fi
artifacts="$(cd "$artifacts" && pwd)"
exec > >(tee "$artifacts/benchmark.log") 2>&1
echo "Run $run_id on $CONTEXT; artifacts: $artifacts"

export BENCHMARK_NAMESPACE="$namespace"
# Native -var expansion inserts YAML, so quote the absolute template path.
BENCHMARK_TEMPLATE="$(jq -Rn --arg path "$artifacts/$template" '$path | tojson' -r)"
export BENCHMARK_TEMPLATE
locked=false
namespace_owned=false
knavigator_pid=""
slurm_log_pid=""
kube() { kubectl --context "$CONTEXT" --request-timeout=30s "$@"; }
slurm() { kube exec -n slurm slurm-controller-0 -c slurmctld -- "$@"; }
run_workflow() {
	local workflow="$1" entry
	shift
	local args=(-kubectx "$CONTEXT" -workflow "$workflow")
	jq -n --rawfile yaml "$workflow" '
  [$yaml | scan("\\$\\{([A-Za-z_][A-Za-z0-9_]*)") | .[0]] | unique |
  map(. as $name | select(env[$name] != null and env[$name] != "") |
   {key: $name, value: env[$name]}) | from_entries
 ' >"${workflow%.yaml}.vars.json"
	while IFS= read -r -d "" entry; do args+=(-var "$entry"); done < <(
		jq -j 'to_entries[] | .key + "=" + .value + "\u0000"' "${workflow%.yaml}.vars.json"
	)
	exec "$KNAVIGATOR" "${args[@]}" "$@"
}
allocation_timeouts() {
	awk '/Time limit exhausted for JobId=[0-9]/ {
		sub(/^.*Time limit exhausted for JobId=/, "")
		sub(/[^0-9].*$/, "")
		ids[$0] = 1
	} END {for (id in ids) count++; print count+0}' "$@"
}
report_progress() {
	kube get jobs -n "$namespace" -l app.kubernetes.io/managed-by=knavigator -o json >"$artifacts/jobs-live.json.tmp" || return
	mv "$artifacts/jobs-live.json.tmp" "$artifacts/jobs-live.json" || return
	kube get pods -n "$namespace" -l app.kubernetes.io/managed-by=knavigator -o json >"$artifacts/pods-live.json.tmp" || return
	mv "$artifacts/pods-live.json.tmp" "$artifacts/pods-live.json" || return
	jq -n --argjson elapsed "$((SECONDS - started))" --slurpfile jobs "$artifacts/jobs-live.json" \
		--slurpfile pods "$artifacts/pods-live.json" --slurpfile fleet "$artifacts/fleet.json" '
  def counts: {waiting: map(select(.state == "waiting")) | length,
   active: map(select(.state == "active")) | length, failed: map(select(.state == "failed")) | length,
   completed: map(select(.state == "completed")) | length};
  def gpus: [.[] | .spec.containers[].resources.requests |
   (.["nvidia.com/gpu"] // 0 | tonumber) + (.["deviceclass.resource.kubernetes.io/gpu.nvidia.com"] // 0 | tonumber)] | add // 0;
  # Indexed Jobs can retain multiple attempts for an index. Union observed placements
  # with completedIndexes, which also covers succeeded pods that have been removed.
  def placed($pods):
   if .spec.completionMode == "Indexed" then
    [((.status.completedIndexes // "") | split(",")[] | select(length > 0) |
      split("-") | map(tonumber) | range(.[0]; .[-1] + 1) | tostring),
     ($pods[].index // empty)] | unique | length
   else
    ($pods | map(select(.succeeded)) | length) as $succeeded |
    ($pods | length) - $succeeded + ([$succeeded, (.status.succeeded // 0)] | max)
   end;
  [$pods[0].items[] | select((.spec.nodeName // "") != "" and .status.phase != "Failed") |
   select(.metadata.deletionTimestamp == null or .status.phase == "Succeeded") |
   . as $pod | .metadata.ownerReferences[]? | select(.kind == "Job") |
   {job: .uid, index: $pod.metadata.annotations["batch.kubernetes.io/job-completion-index"],
    succeeded: ($pod.status.phase == "Succeeded")}] |
   group_by(.job) | map({key: .[0].job, value: .}) | from_entries as $bound |
  [$jobs[0].items[] | (.spec.completions // 1) as $size | {size: $size, state:
   (if any(.status.conditions[]?; (.type == "Failed" or .type == "FailureTarget") and .status == "True") then "failed"
    elif (.status.succeeded // 0) >= $size then "completed"
    elif placed($bound[.metadata.uid] // []) >= $size then "active" else "waiting" end)}] as $jobs |
  [$pods[0].items[] | select((.spec.nodeName // "") != "" and .status.phase != "Succeeded" and .status.phase != "Failed")] as $occupied |
  ([$fleet[0].items[].status.allocatable["nvidia.com/gpu"] | tonumber] | add) as $capacity |
  ($jobs | counts) + {elapsed_seconds: $elapsed, submitted: ($jobs | length),
   occupied_gpus: ($occupied | gpus), total_gpus: $capacity,
   gpu_occupancy_percent: (if $capacity > 0 then ($occupied | gpus) * 1000 / $capacity | round / 10 else 0 end),
   running_gpus: ([$occupied[] | select(.status.phase == "Running")] | gpus),
   busy_nodes: ([$occupied[].spec.nodeName] | unique | length), total_nodes: ($fleet[0].items | length),
   jobs_by_size: ($jobs | group_by(.size) | map({size: .[0].size} + counts))}
 ' >"$artifacts/progress.json.tmp" || return
	mv "$artifacts/progress.json.tmp" "$artifacts/progress.json" || return
	jq -r '"Benchmark progress: elapsed=\(.elapsed_seconds)s submitted=\(.submitted) waiting=\(.waiting) active=\(.active) completed=\(.completed) failed=\(.failed)",
  "  GPU occupancy: \(.occupied_gpus)/\(.total_gpus) (\(.gpu_occupancy_percent)%); running requests=\(.running_gpus); nodes busy=\(.busy_nodes)/\(.total_nodes)",
  (.jobs_by_size[] | "  \(.size)-pod jobs: waiting=\(.waiting) active=\(.active) completed=\(.completed) failed=\(.failed)")
 ' "$artifacts/progress.json" | tee -a "$artifacts/progress.log"
}
report_progress_best_effort() {
	local attempt
	for attempt in 1 2 3; do
		if report_progress; then
			return 0
		fi
		echo "warning: progress report failed (attempt $attempt/3)" >&2
		if ((attempt < 3)); then
			sleep 2
		fi
	done
	echo 'warning: skipping progress report after three failed attempts' >&2
	return 1
}
wait_idle() {
	local deadline=$((SECONDS + ${1:-1200}))
	while ((SECONDS < deadline)); do
		if slurm squeue --noheader --format=%i >"$artifacts/queue.txt" &&
			slurm scontrol show nodes --json=v0.0.44 >"$artifacts/slurm-nodes.json" &&
			[[ ! -s "$artifacts/queue.txt" ]] && jq -e --slurpfile fleet "$artifacts/fleet-names.json" '
			[.nodes[] | select((.state - ["DYNAMIC_NORM"] | sort) == ["EXTERNAL", "IDLE"])
			 | select((.active_features // []) | index("slurm_bridge_gres_compatible")) | .name] as $idle
			 | ($fleet[0] - $idle | length) == 0' "$artifacts/slurm-nodes.json" >/dev/null; then
			return 0
		fi
		sleep 5
	done
	echo 'Timed out waiting for an empty Slurm queue and compatible idle fleet nodes' >&2
	return 1
}
diagnostics() {
	kube get jobs -n "$namespace" -o json >"$artifacts/jobs-final.json" || true
	kube get pods -n "$namespace" -o json >"$artifacts/pods-final.json" || true
	kube get events -n "$namespace" -o json >"$artifacts/events-final.json" || true
	slurm scontrol show jobs --json=v0.0.44 >"$artifacts/slurm-jobs.json" || true
	kube get pods -n slurm -o json >"$artifacts/components-after.json" || true
	for component in scheduler controllers admission; do
		kube logs -n slurm "deployment/slurm-bridge-${component}" --all-containers --tail=1000 >"$artifacts/${component}.log" 2>&1 || true
	done
}
finish() {
	local status=$? timeouts=0
	trap - EXIT INT TERM
	[[ -z $knavigator_pid ]] || {
		kill "$knavigator_pid" 2>/dev/null || true
		wait "$knavigator_pid" 2>/dev/null || true
	}
	if $locked; then
		diagnostics
		if $namespace_owned; then
			kube delete namespace "$namespace" --ignore-not-found --wait=true --timeout="${BENCHMARK_NAMESPACE_CLEANUP_TIMEOUT_SECONDS:-300}s" || status=1
			wait_idle "${BENCHMARK_CLEANUP_TIMEOUT_SECONDS:-300}" || {
				status=1
				slurm scancel --partition=slurm-bridge --full || true
			}
		fi
		if [[ -n $slurm_log_pid ]]; then
			# An allocation can expire while namespace deletion or wait_idle is in progress.
			if ! kill -0 "$slurm_log_pid" 2>/dev/null; then
				echo 'FAIL: Slurm log stream ended before cleanup finished' >&2
				status=1
			fi
			kill "$slurm_log_pid" 2>/dev/null || true
			wait "$slurm_log_pid" 2>/dev/null || true
			kube logs -n slurm slurm-controller-0 -c logfile --since-time="$workload_start" >"$artifacts/slurm-controller-final.log" || status=1
			if timeouts=$(allocation_timeouts "$artifacts/slurm-controller.log" "$artifacts/slurm-controller-final.log"); then
				echo "Observed Slurm allocation timeouts: $timeouts"
				((timeouts == 0)) || status=1
			else
				echo 'FAIL: could not count Slurm allocation timeouts' >&2
				timeouts=null
				status=1
			fi
		fi
		kube delete namespace slurm-bridge-benchmark-lock --wait=false || status=1
	fi
	if [[ -f "$artifacts/results.json" ]]; then
		jq -r --argjson status "$status" --slurpfile fleet "$artifacts/fleet.json" '
			def decimal: . * 10 | round / 10;
			(.speedup // 1) as $speedup |
			"Benchmark result: \(if $status == 0 then "PASS" else "FAIL" end)",
			"Fleet: \($fleet[0].items | length) nodes / \(.gpu_capacity) GPU slots; speedup: \($speedup)x",
			"Jobs completed: \([.jobs_by_gang_size[].complete] | add)/\(.jobs)",
			"Pods: \(.pods); failed: \(.pods_failed); unscheduled: \(.pods_unscheduled)",
			"Workload duration: \(.makespan_sec / $speedup / 60 | decimal) min wall / \(.makespan_sec / 3600 | decimal) h simulated",
			"Simulated GPU utilization: \(.gpu_utilization * 100 | decimal)%",
			"Job wait (wall): mean \(.job_wait_sec.mean / $speedup | decimal)s; p95 \(.job_wait_sec.p95 / $speedup | decimal)s; max \(.job_wait_sec.max / $speedup | decimal)s"
		' "$artifacts/results.json" | tee "$artifacts/summary.txt" || status=1
	elif [[ -s "$artifacts/progress.json" ]]; then
		jq -r --argjson status "$status" '
			"Benchmark result: \(if $status == 0 then "PASS" else "FAIL" end)",
			"Latest workload snapshot: \(.elapsed_seconds)s; submitted: \(.submitted)",
			"Jobs: completed=\(.completed) failed=\(.failed) active=\(.active) waiting=\(.waiting)"
		' "$artifacts/progress.json" | tee "$artifacts/summary.txt" || status=1
	fi
	jq -n --argjson status "$status" --argjson timeouts "$timeouts" \
		'{exit_code: $status, passed: ($status == 0), observed_allocation_timeouts: $timeouts}' >"$artifacts/run-result.json"
	echo "Benchmark exit status: $status; artifacts: $artifacts"
	exit "$status"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

kube get deployment kwok-controller -n kube-system >/dev/null
kube get --raw /apis/scheduling.k8s.io/v1beta1 | jq -e '.resources[] | select(.name == "podgroups")' >/dev/null
if grep -Eq '^[[:space:]]*kind:[[:space:]]*CompositePodGroup([[:space:]]|$)' "$artifacts/$template"; then
	kube get --raw /apis/scheduling.k8s.io/v1alpha3 | jq -e '.resources[] | select(.name == "compositepodgroups")' >/dev/null
fi
# The shared virtual-nodes Helm release requires exclusive ownership of a
# dedicated benchmark cluster. A second invocation fails without deleting work.
kube create namespace slurm-bridge-benchmark-lock || {
	lock_run="$(kube get namespace slurm-bridge-benchmark-lock -o jsonpath='{.metadata.annotations.benchmark\.slinky\.slurm\.net/run}' || true)"
	echo "error: could not acquire benchmark lock on $CONTEXT (holding run: ${lock_run:-unknown})" >&2
	echo 'If that run is gone, delete namespace slurm-bridge-benchmark-lock in that context before retrying.' >&2
	exit 2
}
locked=true
kube annotate namespace slurm-bridge-benchmark-lock "benchmark.slinky.slurm.net/run=$run_id"
kube get nodes -l benchmark.slinky.slurm.net/fleet=true -o json | jq '[.items[].metadata.name] | sort' >"$artifacts/fleet-names.json"
wait_idle

# Replace the generic fast-completion stage with the workflow's timed stage.
kube delete stages.kwok.x-k8s.io pod-complete --ignore-not-found
kube apply -f "$artifacts/kwok-stage.yaml"
if [[ -f "$artifacts/deviceclasses.yaml" ]]; then
	kube apply -f "$artifacts/deviceclasses.yaml"
fi
jq -n --arg run "$run_id" --arg context "$CONTEXT" --arg speedup "$SPEEDUP" \
	--arg knavigator "$KNAVIGATOR_VERSION" --arg bridge "$(git rev-parse HEAD)" \
	'{run: $run, context: $context, speedup: $speedup, knavigator: $knavigator, bridge: $bridge}' >"$artifacts/run.json"

if [[ -z ${KNAVIGATOR_VIRTUAL_NODES_CHART:-} ]]; then
	module_dir="$(go mod download -json "github.com/NVIDIA/knavigator@${KNAVIGATOR_VERSION}" | jq -er .Dir)"
	export KNAVIGATOR_VIRTUAL_NODES_CHART="${module_dir}/charts/virtual-nodes"
fi
cp "$artifacts/fleet-names.json" "$artifacts/previous-fleet.json"
run_workflow "$artifacts/nodes.yaml" 2>&1 | tee "$artifacts/nodes.log"
kube get nodes -l benchmark.slinky.slurm.net/fleet=true -o json >"$artifacts/fleet.json"
jq '[.items[].metadata.name] | sort' "$artifacts/fleet.json" >"$artifacts/fleet-names.json"
# Remove only obsolete nodes owned by the previous benchmark fleet from Slurm.
jq -r --slurpfile current "$artifacts/fleet-names.json" '. - $current[0] | .[]' "$artifacts/previous-fleet.json" |
	while read -r node; do slurm scontrol delete "nodename=$node"; done
# The same idle check includes registration and GRES compatibility, not just names.
wait_idle

# Namespace ownership is established atomically; never delete an existing run.
kube create namespace "$namespace"
namespace_owned=true
started=$SECONDS
workload_start=$(date -u +%Y-%m-%dT%H:%M:%SZ)
kubectl --context "$CONTEXT" logs --follow -n slurm slurm-controller-0 -c logfile \
	--since-time="$workload_start" >"$artifacts/slurm-controller.log" &
slurm_log_pid=$!
run_workflow "$artifacts/workload.yaml" -speedup "$SPEEDUP" -results "$artifacts" -results.timeout "$TIMEOUT" > >(tee "$artifacts/knavigator.log") 2>&1 &
knavigator_pid=$!
next_report=$SECONDS
while kill -0 "$knavigator_pid" 2>/dev/null; do
	if ((SECONDS >= next_report)); then
		next_report=$((SECONDS + 60))
		if report_progress_best_effort && jq -e '.failed > 0' "$artifacts/progress.json" >/dev/null; then
			echo 'FAIL: benchmark workloads failed' >&2
			exit 1
		fi
	fi
	sleep 1
done
wait "$knavigator_pid"
knavigator_pid=""
report_progress_best_effort || true
jq -e '([.jobs_by_gang_size[].complete] | add) == .jobs' "$artifacts/results.json"
# Pod observations can finish before the Job controller records its outcome.
deadline=$((SECONDS + 60))
while true; do
	kube get jobs -n "$namespace" -l app.kubernetes.io/managed-by=knavigator -o json >"$artifacts/jobs-live.json.tmp"
	mv "$artifacts/jobs-live.json.tmp" "$artifacts/jobs-live.json"
	if jq -e 'any(.items[].status.conditions[]?; (.type == "Failed" or .type == "FailureTarget") and .status == "True")' "$artifacts/jobs-live.json" >/dev/null; then
		jq -r '.items[] | select(any(.status.conditions[]?; (.type == "Failed" or .type == "FailureTarget") and .status == "True")) | "FAIL: Job \(.metadata.name) failed"' "$artifacts/jobs-live.json" >&2
		exit 1
	fi
	if jq -e --argjson per_submission "$jobs_per_submission" --slurpfile results "$artifacts/results.json" '
  (.items | length) == ($results[0].jobs * $per_submission) and
  all(.items[]; any(.status.conditions[]?; .type == "Complete" and .status == "True"))
 ' "$artifacts/jobs-live.json" >/dev/null; then
		break
	fi
	if ((SECONDS >= deadline)); then
		echo 'FAIL: timed out waiting for successful Job conditions' >&2
		exit 1
	fi
	sleep 2
done
echo 'All benchmark workloads completed'
# EXIT captures diagnostics and verifies cleanup releases every Slurm allocation.
