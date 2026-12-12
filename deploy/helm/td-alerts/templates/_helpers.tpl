{{- define "td-alerts.fullname" -}}
{{- default .Release.Name .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "td-alerts.labels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "td-alerts.selectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: engine
{{- end -}}

{{- define "td-alerts.stubSelectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: stub
{{- end -}}

{{- define "td-alerts.edgeSelectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: edge
{{- end -}}

{{/* The Secret with TWELVEDATA_API_KEY: the dummy one with the stub, else the user's existing one. */}}
{{- define "td-alerts.keySecret" -}}
{{- if .Values.stub.enabled -}}
{{ include "td-alerts.fullname" . }}-stub-key
{{- else -}}
{{ required "twelvedata.existingSecret is required (a Secret with the key TWELVEDATA_API_KEY) unless stub.enabled" .Values.twelvedata.existingSecret }}
{{- end -}}
{{- end -}}

{{- define "td-alerts.securityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
runAsNonRoot: true
capabilities:
  drop: [ALL]
{{- end -}}

{{/*
The labels the NetworkPolicy selects. The engine pod carries them; scripts/k8s-netcheck.sh starts its
probe pod with them (and without the Service's component label), so the probe gets the same policy
without becoming a Service endpoint.
*/}}
{{- define "td-alerts.policySelectorLabels" -}}
app.kubernetes.io/instance: {{ .Release.Name }}
td-alerts/netpol: engine
{{- end -}}

{{/* The replica count; above 1 it fails without the Postgres store (SQLite is one process). */}}
{{- define "td-alerts.replicas" -}}
{{- if and (gt (int .Values.replicaCount) 1) (not .Values.database.existingSecret) -}}
{{- fail "replicaCount above 1 needs database.existingSecret (Postgres); SQLite is one process" -}}
{{- end -}}
{{- int .Values.replicaCount -}}
{{- end -}}
