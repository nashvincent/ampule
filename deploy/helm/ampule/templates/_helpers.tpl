{{- define "ampule.labels" -}}
app.kubernetes.io/part-of: ampule
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}
