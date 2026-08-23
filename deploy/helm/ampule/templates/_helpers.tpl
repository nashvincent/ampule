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

{{- define "ampule.isAWS" -}}
{{- eq .Values.deploymentMode "aws" -}}
{{- end }}

{{- define "ampule.sessionApiImage" -}}
{{- if eq .Values.deploymentMode "aws" -}}
{{- $digest := required "sessionApi.digest is required in deploymentMode=aws" .Values.sessionApi.digest -}}
{{- printf "%s@%s" .Values.sessionApi.repository $digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.sessionApi.repository .Values.image.tag -}}
{{- end -}}
{{- end }}

{{- define "ampule.operatorImage" -}}
{{- if eq .Values.deploymentMode "aws" -}}
{{- $digest := required "operator.digest is required in deploymentMode=aws" .Values.operator.digest -}}
{{- printf "%s@%s" .Values.operator.repository $digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.operator.repository .Values.image.tag -}}
{{- end -}}
{{- end }}

{{- define "ampule.databaseSecretName" -}}
{{- if eq .Values.deploymentMode "aws" -}}
{{- required "externalDatabase.existingSecret is required in deploymentMode=aws" .Values.externalDatabase.existingSecret -}}
{{- else -}}
ampule-postgres
{{- end -}}
{{- end }}

{{- define "ampule.databaseSecretKey" -}}
{{- if eq .Values.deploymentMode "aws" -}}
{{- required "externalDatabase.key is required in deploymentMode=aws" .Values.externalDatabase.key -}}
{{- else -}}
database-url
{{- end -}}
{{- end }}

{{- define "ampule.modelRoutesConfigMapName" -}}
{{- default "ampule-model-routes" .Values.modelRoutes.existingConfigMap -}}
{{- end }}
