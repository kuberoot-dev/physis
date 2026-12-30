{{- define "physis.selector" -}}
app.kubernetes.io/name: physis
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "physis.labels" -}}
{{ include "physis.selector" . }}
app.kubernetes.io/version: {{ .Chart.Version | replace "+" "_" | quote }}
app.kubernetes.io/part-of: physis
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- /* The API's name inside of the Cozystack cluster. */}}
{{- define "physis.service" -}}
{{ .Release.Name }}.{{ .Release.Namespace }}.svc
{{- end }}

{{- /* A kubeconfig. Takes server, ca, and either cert and key or token. */}}
{{- define "physis.kubeconfig" -}}
apiVersion: v1
kind: Config
clusters:
  - name: physis
    cluster:
      server: {{ .server }}
      certificate-authority-data: {{ .ca | b64enc }}
contexts:
  - name: physis
    context: {cluster: physis, user: {{ .user | quote }}, namespace: default}
current-context: physis
users:
  - name: {{ .user | quote }}
    user:
      {{- if .token }}
      token: {{ .token }}
      {{- else }}
      client-certificate-data: {{ .cert | b64enc }}
      client-key-data: {{ .key | b64enc }}
      {{- end }}
{{- end }}

{{- define "physis.restricted" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities: {drop: [ALL]}
{{- end }}
