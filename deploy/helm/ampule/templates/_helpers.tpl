{{- define "ampule.labels" -}}
app.kubernetes.io/part-of: ampule
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "ampule.nodeAuthSecretName" -}}
{{- default "ampule-node-auth" .Values.nodeApi.credentials.existingSecret -}}
{{- end }}

{{- define "ampule.operatorAuthSecretName" -}}
{{- default "ampule-operator-auth" .Values.operator.credentials.existingSecret -}}
{{- end }}
