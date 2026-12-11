{{- /*
SPDX-FileCopyrightText: Copyright (C) SchedMD LLC.
SPDX-License-Identifier: Apache-2.0
*/}}

{{/*
Scheduler name
*/}}
{{- define "slurm-bridge.scheduler.name" -}}
{{ .Values.schedulerConfig.schedulerName | default "slurm-bridge-scheduler" }}
{{- end }}

{{/*
Scheduler name for cluster-scoped objects, which two releases of the chart
would otherwise collide on. Deliberately independent of the scheduler name
above, which names a scheduler rather than a release.
*/}}
{{- define "slurm-bridge.scheduler.fullname" -}}
{{ printf "%s-scheduler" (include "slurm-bridge.fullname" .) }}
{{- end }}

{{/*
Scheduler Labels
*/}}
{{- define "slurm-bridge.scheduler.labels" -}}
{{ include "slurm-bridge.labels" . }}
{{ include "slurm-bridge.scheduler.selectorLabels" . }}
app.kubernetes.io/component: scheduler
{{- end }}

{{/*
Scheduler selector labels
*/}}
{{- define "slurm-bridge.scheduler.selectorLabels" -}}
app.kubernetes.io/name: {{ include "slurm-bridge.scheduler.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Determine scheduler image repository
*/}}
{{- define "slurm-bridge.scheduler.image.repository" -}}
{{ .Values.scheduler.image.repository | default "ghcr.io/slinkyproject/slurm-bridge" }}
{{- end }}

{{/*
Define scheduler image tag
*/}}
{{- define "slurm-bridge.scheduler.image.tag" -}}
{{ .Values.scheduler.image.tag | default .Chart.Version }}
{{- end }}

{{/*
Determine scheduler image reference (repo:tag)
*/}}
{{- define "slurm-bridge.scheduler.imageRef" -}}
{{ printf "%s:%s" (include "slurm-bridge.scheduler.image.repository" .) (include "slurm-bridge.scheduler.image.tag" .) | quote }}
{{- end }}

{{/* Prefer the same complete API pair as the scheduler's workload client. */}}
{{- define "slurm-bridge.workload.apiVersion" -}}
{{- range $version := list "scheduling.k8s.io/v1beta1" "scheduling.k8s.io/v1alpha2" -}}
  {{- $workload := $.Capabilities.APIVersions.Has (printf "%s/Workload" $version) -}}
  {{- $podGroup := $.Capabilities.APIVersions.Has (printf "%s/PodGroup" $version) -}}
  {{- if and $workload $podGroup -}}
    {{- $version -}}
    {{- break -}}
  {{- else if or $workload $podGroup -}}
    {{- /* The runtime client rejects an incomplete preferred version. */ -}}
    {{- break -}}
  {{- end -}}
{{- end -}}
{{- end -}}

{{/* Resolve chart-only "auto" values before passing booleans to the binaries. */}}
{{- define "slurm-bridge.workload.gates" -}}
{{- $gates := .Values.scheduler.featureGates | default dict -}}
{{- range $name := list "GenericWorkload" "CompositePodGroup" "TopologyAwareWorkloadScheduling" -}}
  {{- if hasKey $gates $name -}}
    {{- $value := index $gates $name -}}
    {{- if not (or (kindIs "bool" $value) (and (kindIs "string" $value) (eq $value "auto"))) -}}
      {{- fail (printf "scheduler.featureGates.%s must be auto, true, or false" $name) -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- $native := ne (include "slurm-bridge.workload.apiVersion" .) "" -}}
{{- if kindIs "bool" $gates.GenericWorkload -}}
  {{- $native = $gates.GenericWorkload -}}
{{- end -}}
{{- $native = and $native (semverCompare ">=1.36-0" .Capabilities.KubeVersion.Version) -}}
{{- $resolved := dict "GenericWorkload" $native -}}
{{- $supportsHierarchy := semverCompare ">=1.37-0" .Capabilities.KubeVersion.Version -}}
{{- if and $supportsHierarchy (not $native) (not (kindIs "bool" $gates.GenericWorkload)) (kindIs "bool" $gates.CompositePodGroup) $gates.CompositePodGroup -}}
  {{- fail "CompositePodGroup=true requires native Workload and PodGroup APIs. Set GenericWorkload=true to require them when rendering offline." -}}
{{- end -}}
{{- if and $native $supportsHierarchy -}}
  {{- $composite := .Capabilities.APIVersions.Has "scheduling.k8s.io/v1alpha3/CompositePodGroup" -}}
  {{- if kindIs "bool" $gates.CompositePodGroup -}}
    {{- $composite = $gates.CompositePodGroup -}}
  {{- end -}}
  {{- $topology := $composite -}}
  {{- if kindIs "bool" $gates.TopologyAwareWorkloadScheduling -}}
    {{- $topology = $gates.TopologyAwareWorkloadScheduling -}}
  {{- end -}}
  {{- if and $composite (not $topology) (kindIs "bool" $gates.CompositePodGroup) -}}
    {{- fail "scheduler.featureGates.CompositePodGroup=true requires TopologyAwareWorkloadScheduling=true or auto" -}}
  {{- end -}}
  {{- $_ := set $resolved "CompositePodGroup" (and $composite $topology) -}}
  {{- $_ := set $resolved "TopologyAwareWorkloadScheduling" $topology -}}
{{- end -}}
{{- toYaml $resolved -}}
{{- end -}}

{{/* The scheduler accepts only boolean feature gates. */}}
{{- define "slurm-bridge.scheduler.featureGates" -}}
{{- $gates := omit (.Values.scheduler.featureGates | default dict) "GenericWorkload" "CompositePodGroup" "TopologyAwareWorkloadScheduling" -}}
{{- $gates = merge $gates (include "slurm-bridge.workload.gates" . | fromYaml) -}}
{{- $args := list -}}
{{- range $name, $value := $gates -}}
  {{- $args = append $args (printf "%s=%t" $name $value) -}}
{{- end -}}
{{- join "," $args -}}
{{- end }}
