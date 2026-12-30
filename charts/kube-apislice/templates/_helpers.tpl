{{- define "kube-apislice.namespace" -}}
{{- .Values.namespace | default .Release.Namespace -}}
{{- end -}}

{{- define "kube-apislice.labels" -}}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: kube-apislice
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
apislice.sh05.dev/managed-by: apislice
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | quote }}
{{- end -}}

{{- define "kube-apislice.operatorImage" -}}
{{- $tag := .Values.operator.image.tag | default (printf "v%s" .Chart.AppVersion) -}}
{{- printf "%s:%s" .Values.operator.image.repository $tag -}}
{{- end -}}

{{- define "kube-apislice.cliImage" -}}
{{- $tag := .Values.gcCronJob.image.tag | default (printf "v%s" .Chart.AppVersion) -}}
{{- printf "%s:%s" .Values.gcCronJob.image.repository $tag -}}
{{- end -}}

{{- define "kube-apislice.proxyImage" -}}
{{- .Values.operator.proxyImage | default (include "kube-apislice.cliImage" .) -}}
{{- end -}}
