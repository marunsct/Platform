{{- define "matura.fullname" -}}
{{- if contains .Chart.Name .Release.Name }}{{ .Release.Name | trunc 63 | trimSuffix "-" }}{{ else }}{{ printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" }}{{ end }}
{{- end }}

{{- define "matura.labels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end }}

{{- define "matura.selector" -}}
app.kubernetes.io/name: {{ .root.Chart.Name }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{- define "matura.issuer" -}}
{{- .Values.keycloak.issuer | default (printf "%s/realms/matura" (trimSuffix "/" .Values.keycloak.hostname)) }}
{{- end }}

{{- define "matura.dbSecret" -}}
{{- .Values.database.existingSecret | default (printf "%s-db" (include "matura.fullname" .)) }}
{{- end }}

{{- define "matura.secrets" -}}
{{- .Values.secrets.existingSecret | default (printf "%s-secrets" (include "matura.fullname" .)) }}
{{- end }}

{{/*
The control plane's secrets as the pods will see them (YAML), for the Secret the chart makes and for the pods'
checksum. Nothing is generated: a value comes from the chart's values, else from the Secret the release already has
(so an upgrade without the value keeps it). With existingSecret it is that Secret's data, when the cluster is readable.
*/}}
{{- define "matura.secretData" -}}
{{- $data := dict -}}
{{- if .Values.secrets.existingSecret -}}
{{- $data = (lookup "v1" "Secret" .Release.Namespace .Values.secrets.existingSecret).data | default dict -}}
{{- else -}}
{{- $old := (lookup "v1" "Secret" .Release.Namespace (include "matura.secrets" .)).data | default dict -}}
{{- range $key := list "kek" "internalToken" "keycloakClientSecret" -}}
{{- $_ := set $data $key (get $.Values.secrets $key | default (get $old $key | default "" | b64dec)) -}}
{{- end -}}
{{- end -}}
{{- toYaml $data -}}
{{- end }}
