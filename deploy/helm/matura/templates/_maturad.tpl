{{- /*
What maturad's Deployment (maturad.yaml) and the restore Job (restore-job.yaml) have in common: the container's
environment and mounts, and the pod's volumes and placement. Indented for where both include them.
*/}}
{{- define "matura.maturadEnv" -}}
{{- $fullname := include "matura.fullname" . -}}
{{- $transitTokens := include "matura.transitTokens" . | fromYamlArray -}}
{{- $transitTokenDir := "/var/run/secrets/matura/transit" }}
          env:
            - { name: MATURA_ENV, value: {{ .Values.env | quote }} }
            - { name: MATURA_AUTH, value: {{ .Values.maturad.auth | quote }} }
            - { name: MATURA_ISSUER, value: {{ include "matura.issuer" . | quote }} }
            {{- if .Values.keycloak.enabled }}
            - { name: MATURA_JWKS_URL, value: "http://{{ $fullname }}-keycloak:6002/realms/{{ include "matura.realmName" . }}/protocol/openid-connect/certs" }
            {{- end }}
            {{- /* Keycloak's admin API, which the ingress does not publish: the bundled one inside the cluster, else
                   where keycloak.adminURL says, else (maturad's default) the issuer's address. The issuer stays public.
                   An address given in maturad.extraEnv replaces this one. */}}
            {{- $adminURL := .Values.keycloak.adminURL }}
            {{- if and (not $adminURL) .Values.keycloak.enabled }}
            {{- $adminURL = printf "http://%s-keycloak:6002" $fullname }}
            {{- end }}
            {{- range .Values.maturad.extraEnv }}
            {{- if eq .name "MATURA_KEYCLOAK_URL" }}{{- $adminURL = "" }}{{- end }}
            {{- end }}
            {{- with $adminURL }}
            - { name: MATURA_KEYCLOAK_URL, value: {{ . | quote }} }
            {{- end }}
            - { name: MATURA_AUDIENCE, value: {{ .Values.maturad.audience | quote }} }
            - { name: MATURA_OPERATOR_ROLE, value: {{ .Values.maturad.operatorRole | quote }} }
            - { name: MATURA_OPERATOR_SERVICE_ACCOUNTS, value: {{ ternary "on" "off" .Values.maturad.operatorServiceAccounts | quote }} }
            {{- with .Values.maturad.operatorSecondFactor }}
            - { name: MATURA_OPERATOR_SECOND_FACTOR, value: {{ . | quote }} }
            {{- end }}
            {{- with .Values.maturad.mcpClientHosts }}
            - { name: MATURA_MCP_CLIENT_HOSTS, value: {{ join "," . | quote }} }
            {{- end }}
            {{- with .Values.maturad.region }}
            - { name: MATURA_REGION, value: {{ . | quote }} }
            {{- end }}
            {{- with .Values.maturad.languages }}
            - { name: MATURA_LANGUAGES, value: {{ join "," . | quote }} }
            {{- end }}
            - { name: MATURA_SELF_SIGNUP, value: {{ ternary "on" "off" .Values.maturad.selfSignup | quote }} }
            - { name: MATURA_SIGNUP_MEMBERS_CREATE_TENANTS, value: {{ ternary "on" "off" .Values.maturad.signupMembersCreateTenants | quote }} }
            - { name: MATURA_EXTERNAL_PORTALS, value: {{ ternary "on" "off" .Values.maturad.externalPortals | quote }} }
            {{- if not .Values.assistant.enabled }}
            - { name: MATURA_ASSISTANT, value: "off" }
            {{- end }}
            {{- range $provider := list "google" "github" }}
            {{- with (index $.Values.keycloak.socialProviders $provider).existingSecret }}
            # social sign-in: maturad makes the provider in Keycloak (the Secret's keys: clientId, clientSecret)
            - name: MATURA_SOCIAL_{{ upper $provider }}_CLIENT_ID
              valueFrom: { secretKeyRef: { name: {{ . }}, key: clientId } }
            - name: MATURA_SOCIAL_{{ upper $provider }}_CLIENT_SECRET
              valueFrom: { secretKeyRef: { name: {{ . }}, key: clientSecret } }
            {{- end }}
            {{- end }}
            {{- if and .Values.keycloak.socialProviders.google.existingSecret .Values.keycloak.socialProviders.google.hostedDomain }}
            - { name: MATURA_SOCIAL_GOOGLE_HOSTED_DOMAIN, value: {{ .Values.keycloak.socialProviders.google.hostedDomain | quote }} }
            {{- end }}
            {{- with .Values.maturad.maxTokenLifetime }}
            - { name: MATURA_MAX_TOKEN_LIFETIME, value: {{ . | quote }} }
            {{- end }}
            - { name: MATURA_PORTAL_CLIENT_ID, value: {{ .Values.maturad.portalClientID | quote }} }
            - { name: MATURA_PUBLIC_URL, value: {{ .Values.publicURL | quote }} }
            - { name: MATURA_SHUTDOWN_DELAY, value: {{ .Values.maturad.shutdownDelay | quote }} }
            {{- with .Values.maturad.provisionerStatementTimeout }}
            - { name: MATURA_PROVISIONER_STATEMENT_TIMEOUT, value: {{ . | quote }} }
            {{- end }}
            {{- with .Values.maturad.isolationCheckEvery }}
            - { name: MATURA_ISOLATION_CHECK_EVERY, value: {{ . | quote }} }
            {{- end }}
            {{- with .Values.maturad.appReadyGrace }}
            - { name: MATURA_APP_READY_GRACE, value: {{ . | quote }} }
            {{- end }}
            {{- with .Values.maturad.dataCheckBudget }}
            - { name: MATURA_DATA_CHECK_BUDGET, value: {{ . | quote }} }
            {{- end }}
            {{- with .Values.maturad.isolationCheckBudget }}
            - { name: MATURA_ISOLATION_CHECK_BUDGET, value: {{ . | quote }} }
            {{- end }}
            {{- with .Values.trustedProxies }}
            - { name: MATURA_TRUSTED_PROXIES, value: {{ join "," . | quote }} }
            {{- end }}
            - { name: MATURA_RUNTIME_ROLE, value: {{ .Values.database.runtimeRole | quote }} }
            - { name: MATURA_EVENT_SOURCE, value: {{ .Values.maturad.eventSource | default (printf "matura://installation/%s" .Release.Name) | quote }} }
            - name: MATURA_DATABASE_URL
              valueFrom: { secretKeyRef: { name: {{ include "matura.dbSecret" . }}, key: url } }
            # the owner role's URL is the migration job's alone (templates/migrate.yaml)
            - name: MATURA_WORKER_DATABASE_URL    # unset: the background loops use MATURA_DATABASE_URL
              valueFrom: { secretKeyRef: { name: {{ include "matura.dbSecret" . }}, key: workerUrl, optional: true } }
            - name: MATURA_KEK
              valueFrom: { secretKeyRef: { name: {{ include "matura.secrets" . }}, key: kek, optional: {{ ne .Values.keys.provider "local" }} } }
            - { name: MATURA_KEK_PROVIDER, value: {{ .Values.keys.provider | quote }} }
            - { name: MATURA_TENANT_KEYS, value: {{ ternary "on" "off" .Values.keys.tenantKeys | quote }} }
            {{- with .Values.keys.byokProviders }}
            - { name: MATURA_BYOK_PROVIDERS, value: {{ join "," . | quote }} }
            {{- end }}
            {{- if eq .Values.keys.provider "transit" }}
            - { name: MATURA_TRANSIT_ADDR, value: {{ required "keys.transit.addr is required" .Values.keys.transit.addr | quote }} }
            - { name: MATURA_TRANSIT_MOUNT, value: {{ .Values.keys.transit.mount | quote }} }
            - { name: MATURA_TRANSIT_KEY, value: {{ .Values.keys.transit.key | quote }} }
            - { name: MATURA_TRANSIT_NAMESPACE, value: {{ .Values.keys.transit.namespace | quote }} }
            {{- $k8s := .Values.keys.transit.kubernetes | default dict }}
            {{- if $k8s.role }}
            {{- if .Values.keys.transit.tokenSecret }}
            {{- fail "keys.transit.kubernetes.role logs in for a token of its own: unset keys.transit.tokenSecret" }}
            {{- end }}
            - { name: MATURA_TRANSIT_K8S_ROLE, value: {{ $k8s.role | quote }} }
            - { name: MATURA_TRANSIT_K8S_MOUNT, value: {{ $k8s.mount | default "kubernetes" | quote }} }
            - { name: MATURA_TRANSIT_K8S_TOKEN_FILE, value: "{{ $transitTokenDir }}/token" }
            {{- else }}
            - name: MATURA_TRANSIT_TOKEN
              valueFrom: { secretKeyRef: { name: {{ required "keys.transit.tokenSecret (or keys.transit.kubernetes.role) is required" .Values.keys.transit.tokenSecret }}, key: token } }
            {{- end }}
            {{- else if eq .Values.keys.provider "awskms" }}
            - { name: MATURA_AWS_KMS_KEY_ID, value: {{ required "keys.aws.keyId is required" .Values.keys.aws.keyId | quote }} }
            - { name: MATURA_AWS_REGION, value: {{ required "keys.aws.region is required" .Values.keys.aws.region | quote }} }
            {{- else if eq .Values.keys.provider "gcpkms" }}
            - { name: MATURA_GCP_KMS_KEY, value: {{ required "keys.gcp.key is required" .Values.keys.gcp.key | quote }} }
            {{- else if eq .Values.keys.provider "azurekv" }}
            - { name: MATURA_AZURE_KEY_URL, value: {{ required "keys.azure.keyUrl is required" .Values.keys.azure.keyUrl | quote }} }
            {{- end }}
            {{- range $i, $old := .Values.keys.previous }}
            {{- /* earlier key-service keys, which only open what they sealed (technical specification §9.1) */}}
            {{- $at := printf "keys.previous[%d]" $i }}
            {{- $n := printf "MATURA_KEK_PREVIOUS_%d_" (add1 $i) }}
            - { name: {{ $n }}PROVIDER, value: {{ required (printf "%s.provider is required" $at) $old.provider | quote }} }
            {{- if eq $old.provider "transit" }}
            {{- $t := required (printf "%s.transit is required" $at) $old.transit }}
            - { name: {{ $n }}TRANSIT_ADDR, value: {{ required (printf "%s.transit.addr is required" $at) $t.addr | quote }} }
            - { name: {{ $n }}TRANSIT_MOUNT, value: {{ $t.mount | default "transit" | quote }} }
            - { name: {{ $n }}TRANSIT_KEY, value: {{ $t.key | default "matura" | quote }} }
            - { name: {{ $n }}TRANSIT_NAMESPACE, value: {{ $t.namespace | default "" | quote }} }
            {{- $k := $t.kubernetes | default dict }}
            {{- if $k.role }}
            {{- if $t.tokenSecret }}
            {{- fail (printf "%s.transit.kubernetes.role logs in for a token of its own: unset %s.transit.tokenSecret" $at $at) }}
            {{- end }}
            - { name: {{ $n }}TRANSIT_K8S_ROLE, value: {{ $k.role | quote }} }
            - { name: {{ $n }}TRANSIT_K8S_MOUNT, value: {{ $k.mount | default "kubernetes" | quote }} }
            - { name: {{ $n }}TRANSIT_K8S_TOKEN_FILE, value: "{{ $transitTokenDir }}/previous-{{ add1 $i }}" }
            {{- else }}
            - name: {{ $n }}TRANSIT_TOKEN
              valueFrom: { secretKeyRef: { name: {{ required (printf "%s.transit.tokenSecret (or %s.transit.kubernetes.role) is required" $at $at) $t.tokenSecret }}, key: token } }
            {{- end }}
            {{- else if eq $old.provider "awskms" }}
            {{- $a := required (printf "%s.aws is required" $at) $old.aws }}
            - { name: {{ $n }}AWS_KMS_KEY_ID, value: {{ required (printf "%s.aws.keyId is required" $at) $a.keyId | quote }} }
            - { name: {{ $n }}AWS_REGION, value: {{ required (printf "%s.aws.region is required" $at) $a.region | quote }} }
            {{- else if eq $old.provider "gcpkms" }}
            {{- $g := required (printf "%s.gcp is required" $at) $old.gcp }}
            - { name: {{ $n }}GCP_KMS_KEY, value: {{ required (printf "%s.gcp.key is required" $at) $g.key | quote }} }
            {{- else if eq $old.provider "azurekv" }}
            {{- $z := required (printf "%s.azure is required" $at) $old.azure }}
            - { name: {{ $n }}AZURE_KEY_URL, value: {{ required (printf "%s.azure.keyUrl is required" $at) $z.keyUrl | quote }} }
            {{- else }}
            {{- fail (printf "%s.provider must be transit, awskms, gcpkms or azurekv (earlier local keys: MATURA_KEK_PREVIOUS in maturad.extraEnv)" $at) }}
            {{- end }}
            {{- end }}
            - name: MATURA_INTERNAL_TOKEN
              valueFrom: { secretKeyRef: { name: {{ include "matura.secrets" . }}, key: internalToken } }
            - name: MATURA_INTERNAL_TOKEN_PREVIOUS    # set only while the token is being changed
              valueFrom: { secretKeyRef: { name: {{ include "matura.secrets" . }}, key: internalTokenPrevious, optional: true } }
            # /internal/v1 on a port the public Service and the ingress do not reach
            - { name: MATURA_INTERNAL_ADDR, value: ":6007" }
            {{- if .Values.internalAPI.onPublicPort }}
            - { name: MATURA_INTERNAL_ON_PUBLIC, value: "on" }
            {{- end }}
            - name: MATURA_KEYCLOAK_CLIENT_SECRET
              valueFrom: { secretKeyRef: { name: {{ include "matura.secrets" . }}, key: keycloakClientSecret, optional: {{ not .Values.keycloak.enabled }} } }
            {{- with .Values.smtp }}
            {{- if .addr }}
            - { name: MATURA_SMTP_ADDR, value: {{ .maturadAddr | default .addr | quote }} }
            - { name: MATURA_SMTP_FROM, value: {{ .from | quote }} }
            {{- /* smtp.maturadAddr beside "tls" is the server's STARTTLS address, as before maturad spoke TLS from the
                   first byte. A setting given in maturad.extraEnv replaces this one. */}}
            {{- $smtpSecurity := .security | default "starttls" }}
            {{- if and (eq $smtpSecurity "tls") .maturadAddr }}
            {{- $smtpSecurity = "starttls" }}
            {{- end }}
            {{- range $.Values.maturad.extraEnv }}
            {{- if eq .name "MATURA_SMTP_SECURITY" }}{{- $smtpSecurity = "" }}{{- end }}
            {{- end }}
            {{- with $smtpSecurity }}
            - { name: MATURA_SMTP_SECURITY, value: {{ . | quote }} }
            {{- end }}
            {{- if .existingSecret }}
            - name: MATURA_SMTP_USER
              valueFrom: { secretKeyRef: { name: {{ .existingSecret }}, key: user } }
            - name: MATURA_SMTP_PASSWORD
              valueFrom: { secretKeyRef: { name: {{ .existingSecret }}, key: password } }
            {{- end }}
            {{- end }}
            {{- end }}
            {{- if or .Values.openfga.enabled .Values.openfga.url }}
            - { name: MATURA_OPENFGA_URL, value: {{ .Values.openfga.url | default (printf "http://%s-openfga:6004" $fullname) | quote }} }
            - { name: MATURA_OPENFGA_STORE, value: {{ .Values.openfga.storeName | quote }} }
            {{- if .Values.openfga.presharedKeySecret }}
            - name: MATURA_OPENFGA_TOKEN
              valueFrom: { secretKeyRef: { name: {{ .Values.openfga.presharedKeySecret }}, key: key } }
            {{- end }}
            {{- end }}
            {{- if .Values.trustedCA.existingSecret }}
            # read besides the image's own bundle of public authorities
            - { name: SSL_CERT_DIR, value: /etc/matura/ca }
            {{- end }}
            {{- with .Values.maturad.extraEnv }}
            {{- toYaml . | nindent 12 }}
            {{- end }}
          {{- if or .Values.trustedCA.existingSecret $transitTokens }}
          volumeMounts:
            {{- if .Values.trustedCA.existingSecret }}
            - { name: trusted-ca, mountPath: /etc/matura/ca, readOnly: true }
            {{- end }}
            {{- if $transitTokens }}
            - { name: transit-token, mountPath: {{ $transitTokenDir }}, readOnly: true }
            {{- end }}
          {{- end }}
{{- end }}

{{- define "matura.maturadPod" -}}
{{- $transitTokens := include "matura.transitTokens" . | fromYamlArray }}
      {{- if or .Values.trustedCA.existingSecret $transitTokens }}
      volumes:
        {{- with .Values.trustedCA.existingSecret }}
        - name: trusted-ca
          secret: { secretName: {{ . | quote }} }
        {{- end }}
        {{- with $transitTokens }}
        # a short-lived service account token the kubelet renews; maturad reads it again at every log in
        - name: transit-token
          projected:
            sources:
              {{- range . }}
              - serviceAccountToken:
                  path: {{ .path }}
                  expirationSeconds: 3600
                  {{- with .audience }}
                  audience: {{ . | quote }}
                  {{- end }}
              {{- end }}
        {{- end }}
      {{- end }}
      {{- with .Values.nodeSelector }}
      nodeSelector: {{- toYaml . | nindent 8 }}
      {{- end }}
      {{- with .Values.tolerations }}
      tolerations: {{- toYaml . | nindent 8 }}
      {{- end }}
      {{- with .Values.affinity }}
      affinity: {{- toYaml . | nindent 8 }}
      {{- end }}
{{- end }}
