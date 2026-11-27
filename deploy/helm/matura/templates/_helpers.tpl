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

{{/* The realm people sign in to: the last part of the issuer's address, …/realms/<name>. */}}
{{- define "matura.realmName" -}}
{{- $issuer := include "matura.issuer" . | trimSuffix "/" -}}
{{- $name := regexFind "/realms/[^/]+$" $issuer | trimPrefix "/realms/" -}}
{{- if not (and $name (regexMatch "^[A-Za-z0-9._~-]+$" $name) (not (has $name (list "." "..")))) -}}
{{- fail (printf "keycloak.issuer must end in /realms/<name>, the name of letters, digits and . _ ~ -, got %q" $issuer) -}}
{{- end -}}
{{- $name -}}
{{- end }}

{{/*
The realm to import: the repository's, plus the social sign-in providers that have a client configured, without mail
settings when there is no mail server.
*/}}
{{- define "matura.realm" -}}
{{- $raw := .Files.Get "files/matura-realm.json" -}}
{{- /* the operator role, and the sign-in steps that require a second factor of its holders */ -}}
{{- $raw = replace "\"matura-operator\"" (quote .Values.maturad.operatorRole) $raw -}}
{{- $providers := list -}}
{{- range $provider := list "google" "github" -}}
{{- if (index $.Values.keycloak.socialProviders $provider).existingSecret -}}
{{- $env := printf "MATURA_%s_CLIENT" (upper $provider) -}}
{{- $providers = append $providers (dict "alias" $provider "providerId" $provider "enabled" true
      "trustEmail" (eq $provider "google")
      "firstBrokerLoginFlowAlias" "first broker login" "postBrokerLoginFlowAlias" "matura post broker login"
      "config" (dict "clientId" (printf "${%s_ID}" $env) "clientSecret" (printf "${%s_SECRET}" $env) "syncMode" "IMPORT")) -}}
{{- end -}}
{{- end -}}
{{- if or $providers (not .Values.smtp.addr) -}}
{{- $realm := mustFromJson $raw -}}
{{- if $providers -}}
{{- $_ := set $realm "identityProviders" $providers -}}
{{- end -}}
{{- if not .Values.smtp.addr -}}
{{- $_ := unset $realm "smtpServer" -}}
{{- end -}}
{{- toPrettyJson $realm -}}
{{- else -}}
{{- $raw -}}
{{- end -}}
{{- end }}

{{/* The Service of maturad's internal API (/internal/v1), which only Keycloak calls. */}}
{{- define "matura.internalService" -}}
{{- include "matura.fullname" . | trunc 54 | trimSuffix "-" }}-internal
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

{{/*
Fails unless the URL (list "setting" url) is https and its host is not this machine: what maturad requires of its
public URL and issuer outside development.
*/}}
{{- define "matura.requirePublicURL" -}}
{{- $name := index . 0 -}}
{{- $url := index . 1 -}}
{{- $u := urlParse $url -}}
{{- $host := regexReplaceAll ":[0-9]*$" (lower $u.host) "" | trimSuffix "." -}}
{{- if or (ne $u.scheme "https") (not $host)
      (regexMatch "^(localhost|.*[.]localhost|127([.][0-9]+){3}|0[.]0[.]0[.]0|\\[::1?\\]|\\[::ffff:127[.].*\\])$" $host) -}}
{{- fail (printf "%s must be an https URL that people can reach (not localhost or a loopback address) outside env=development, got %q" $name $url) -}}
{{- end -}}
{{- end }}

{{/* Spread a component's replicas over nodes (list root component). */}}
{{- define "matura.spread" -}}
- maxSkew: 1
  topologyKey: kubernetes.io/hostname
  whenUnsatisfiable: ScheduleAnyway
  labelSelector:
    matchLabels: {{- include "matura.selector" (dict "root" (index . 0) "component" (index . 1)) | nindent 6 }}
{{- end }}

{{/* A disruption budget that lets nodes drain one pod at a time, whatever the replica count (list root component). */}}
{{- define "matura.pdb" -}}
{{- $root := index . 0 -}}
{{- $component := index . 1 -}}
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: {{ include "matura.fullname" $root }}-{{ $component }}
  labels: {{- include "matura.labels" $root | nindent 4 }}
spec:
  maxUnavailable: 1
  selector:
    matchLabels: {{- include "matura.selector" (dict "root" $root "component" $component) | nindent 6 }}
{{- end }}
