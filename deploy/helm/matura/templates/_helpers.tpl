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

{{/* Spread a component's replicas over nodes and over zones (list root component). */}}
{{- define "matura.spread" -}}
{{- $root := index . 0 -}}
{{- $component := index . 1 -}}
{{- range $i, $key := list "kubernetes.io/hostname" "topology.kubernetes.io/zone" }}
{{- if $i }}{{ "\n" }}{{ end -}}
- maxSkew: 1
  topologyKey: {{ $key }}
  whenUnsatisfiable: ScheduleAnyway
  labelSelector:
    matchLabels: {{- include "matura.selector" (dict "root" $root "component" $component) | nindent 6 }}
{{- end }}
{{- end }}

{{/*
An image reference (list root repository tag). global.imageRegistry replaces the registry the repository names, or is
put before a repository that names none.
*/}}
{{- define "matura.image" -}}
{{- $root := index . 0 -}}
{{- $repository := index . 1 -}}
{{- $registry := (($root.Values.global).imageRegistry) | default "" | trimSuffix "/" -}}
{{- if $registry -}}
{{- $parts := splitList "/" $repository -}}
{{- $first := first $parts -}}
{{- if and (gt (len $parts) 1) (or (contains "." $first) (contains ":" $first) (eq $first "localhost")) -}}
{{- $repository = join "/" (rest $parts) -}}
{{- end -}}
{{- $repository = printf "%s/%s" $registry $repository -}}
{{- end -}}
{{- printf "%s:%s" $repository (toString (index . 2)) -}}
{{- end }}

{{/* What every pod of the chart takes: pull secrets and a priority class. */}}
{{- define "matura.podSettings" -}}
{{- with .Values.imagePullSecrets }}
imagePullSecrets: {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.priorityClassName }}
priorityClassName: {{ . | quote }}
{{- end }}
{{- end }}

{{/*
A pod's labels (list root component extraLabels): the selector's, which extra labels cannot replace, then the extra
ones.
*/}}
{{- define "matura.podLabels" -}}
{{- include "matura.selector" (dict "root" (index . 0) "component" (index . 1)) }}
{{- with omit (index . 2 | default dict) "app.kubernetes.io/name" "app.kubernetes.io/instance" "app.kubernetes.io/component" }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{/* The ServiceAccount maturad's pods run as; empty: the namespace's default one. */}}
{{- define "matura.serviceAccountName" -}}
{{- with .Values.serviceAccount -}}
{{- if .create -}}
{{- .name | default (include "matura.fullname" $) -}}
{{- else -}}
{{- .name -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/* The Service of maturad's metrics port, which is not on the public Service. */}}
{{- define "matura.metricsService" -}}
{{- include "matura.fullname" . | trunc 55 | trimSuffix "-" }}-metrics
{{- end }}

{{/*
The service account tokens maturad logs in to OpenBao or Vault with (a YAML list of path and audience): one for the
current key and one for each earlier key that uses Kubernetes auth.
*/}}
{{- define "matura.transitTokens" -}}
{{- $tokens := list -}}
{{- if eq .Values.keys.provider "transit" -}}
{{- with .Values.keys.transit.kubernetes -}}
{{- if .role -}}
{{- $tokens = append $tokens (dict "path" "token" "audience" (.audience | default "")) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $i, $old := .Values.keys.previous -}}
{{- if eq (toString $old.provider) "transit" -}}
{{- with ($old.transit).kubernetes -}}
{{- if .role -}}
{{- $tokens = append $tokens (dict "path" (printf "previous-%d" (add1 $i)) "audience" (.audience | default "")) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toYaml $tokens -}}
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
