package manifest

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/sh05/kube-apislice/internal/config"
)

// DeploymentNormalizeOptions configures normalizeOperatorDeployment.
type DeploymentNormalizeOptions struct {
	Operator        config.OperatorConfig
	Namespace       string
	HandlerID       string
	PreviewID       string
	Mode            string
	BaseGroup       string
	TargetGroup     string
	GroupMap        config.GroupMap
	ManagedPrefix   string
	ShardMode       bool
	NeedsWebhookTLS bool
	Image           string
	ExtraLabels     map[string]string
	TLSCertPEM      []byte
	CertIssuerAnno  string
	Proxy           proxySidecarOpts
}

type proxySidecarOpts struct {
	Enabled           bool
	Image             string
	Port              int32
	HealthPort        int32
	Mode              string
	Group             string
	PreviewID         string
	ManagedPrefix     string
	RewriteNamespaces bool
	CertPEM           []byte
}

func injectProxySidecar(dep *appsv1.Deployment, proxy proxySidecarOpts) {
	if dep == nil || len(dep.Spec.Template.Spec.Containers) == 0 {
		return
	}
	const (
		volProxyTLS    = "apislice-proxy-tls"
		volUpstreamSA  = "apislice-proxy-upstream-sa"
		volClientSA    = "apislice-proxy-client-sa"
		saMountPath    = "/var/run/secrets/kubernetes.io/serviceaccount"
		proxyTLSMount  = "/etc/apislice/proxy-tls"
	)

	// Strip prior proxy resources across all containers so repeated normalization and disable toggles stay idempotent.
	var keptInits []corev1.Container
	for _, ic := range dep.Spec.Template.Spec.InitContainers {
		if ic.Name == config.ProxySidecarName {
			continue
		}
		keptInits = append(keptInits, ic)
	}
	dep.Spec.Template.Spec.InitContainers = keptInits

	var keptVols []corev1.Volume
	for _, v := range dep.Spec.Template.Spec.Volumes {
		if v.Name == volProxyTLS || v.Name == volUpstreamSA || v.Name == volClientSA {
			continue
		}
		keptVols = append(keptVols, v)
	}
	dep.Spec.Template.Spec.Volumes = keptVols

	for i := range dep.Spec.Template.Spec.Containers {
		c := &dep.Spec.Template.Spec.Containers[i]
		var keptMounts []corev1.VolumeMount
		for _, m := range c.VolumeMounts {
			if m.Name == volProxyTLS || m.Name == volUpstreamSA || m.Name == volClientSA {
				continue
			}
			keptMounts = append(keptMounts, m)
		}
		c.VolumeMounts = keptMounts

		var keptEnv []corev1.EnvVar
		for _, e := range c.Env {
			if e.Name == "KUBERNETES_SERVICE_HOST" || e.Name == "KUBERNETES_SERVICE_PORT" {
				continue
			}
			keptEnv = append(keptEnv, e)
		}
		c.Env = keptEnv
	}

	if !proxy.Enabled {
		if dep.Spec.Template.Spec.AutomountServiceAccountToken != nil && !*dep.Spec.Template.Spec.AutomountServiceAccountToken {
			dep.Spec.Template.Spec.AutomountServiceAccountToken = nil
		}
		if dep.Spec.Template.Annotations != nil {
			delete(dep.Spec.Template.Annotations, "apislice.sh05.dev/proxy-tls-sha256")
		}
		return
	}

	port := proxy.Port
	if port <= 0 {
		port = config.DefaultProxyPort
	}
	healthPort := proxy.HealthPort
	if healthPort <= 0 {
		healthPort = port + 1
	}
	img := strings.TrimSpace(proxy.Image)
	if img == "" {
		img = config.DefaultProxyImage
	}

	falseVal := false
	trueVal := true
	runAsUser := int64(65532)
	alwaysPolicy := corev1.ContainerRestartPolicyAlways
	expSeconds := int64(3600)

	dep.Spec.Template.Spec.AutomountServiceAccountToken = &falseVal
	if len(proxy.CertPEM) > 0 {
		dep.Spec.Template.Annotations = mergeMaps(dep.Spec.Template.Annotations, map[string]string{
			"apislice.sh05.dev/proxy-tls-sha256": fmt.Sprintf("%x", sha256.Sum256(proxy.CertPEM)),
		})
	}

	for i := range dep.Spec.Template.Spec.Containers {
		c := &dep.Spec.Template.Spec.Containers[i]
		c.Env = upsertEnv(c.Env, "KUBERNETES_SERVICE_HOST", "127.0.0.1")
		c.Env = upsertEnv(c.Env, "KUBERNETES_SERVICE_PORT", fmt.Sprintf("%d", port))
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
			Name:      volClientSA,
			MountPath: saMountPath,
			ReadOnly:  true,
		})
	}

	args := []string{
		"apiproxy",
		"--mode=" + proxy.Mode,
		fmt.Sprintf("--listen=127.0.0.1:%d", port),
		fmt.Sprintf("--health-addr=:%d", healthPort),
		"--tls-cert=" + proxyTLSMount + "/tls.crt",
		"--tls-key=" + proxyTLSMount + "/tls.key",
	}
	// Never pass --group in group mode so rendered manifests retain zero baseGroup strings.
	if (proxy.Mode == "shard" || proxy.Mode == "main") && proxy.Group != "" {
		args = append(args, "--group="+proxy.Group)
	}
	if proxy.PreviewID != "" {
		args = append(args, "--preview-id="+proxy.PreviewID)
	}
	if proxy.ManagedPrefix != "" {
		args = append(args, "--managed-namespace-prefix="+proxy.ManagedPrefix)
	}
	if proxy.RewriteNamespaces {
		args = append(args, "--rewrite-namespaces=true")
	}

	sidecar := corev1.Container{
		Name:            config.ProxySidecarName,
		Image:           img,
		ImagePullPolicy: corev1.PullIfNotPresent,
		RestartPolicy:   &alwaysPolicy,
		Args:            args,
		Ports: []corev1.ContainerPort{
			{
				Name:          "proxy-health",
				ContainerPort: healthPort,
				Protocol:      corev1.ProtocolTCP,
			},
		},
		SecurityContext: &corev1.SecurityContext{
			RunAsNonRoot:             &trueVal,
			RunAsUser:                &runAsUser,
			AllowPrivilegeEscalation: &falseVal,
			ReadOnlyRootFilesystem:   &trueVal,
			SeccompProfile: &corev1.SeccompProfile{
				Type: corev1.SeccompProfileTypeRuntimeDefault,
			},
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
			},
		},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("10m"),
				corev1.ResourceMemory: resource.MustParse("24Mi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("100m"),
				corev1.ResourceMemory: resource.MustParse("64Mi"),
			},
		},
		StartupProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: "/healthz",
					Port: intstr.FromInt32(healthPort),
				},
			},
			PeriodSeconds:    1,
			FailureThreshold: 30,
		},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: "/healthz",
					Port: intstr.FromInt32(healthPort),
				},
			},
			PeriodSeconds: 3,
		},
		VolumeMounts: []corev1.VolumeMount{
			{
				Name:      volUpstreamSA,
				MountPath: saMountPath,
				ReadOnly:  true,
			},
			{
				Name:      volProxyTLS,
				MountPath: proxyTLSMount,
				ReadOnly:  true,
			},
		},
	}

	dep.Spec.Template.Spec.InitContainers = append([]corev1.Container{sidecar}, dep.Spec.Template.Spec.InitContainers...)
	dep.Spec.Template.Spec.Volumes = append(dep.Spec.Template.Spec.Volumes,
		corev1.Volume{
			Name: volProxyTLS,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: config.ProxyTLSSecretName,
				},
			},
		},
		corev1.Volume{
			Name: volUpstreamSA,
			VolumeSource: corev1.VolumeSource{
				Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{
						{
							ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
								Path:              "token",
								ExpirationSeconds: &expSeconds,
							},
						},
						{
							ConfigMap: &corev1.ConfigMapProjection{
								LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"},
								Items:                []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}},
							},
						},
						{
							DownwardAPI: &corev1.DownwardAPIProjection{
								Items: []corev1.DownwardAPIVolumeFile{
									{
										Path:     "namespace",
										FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"},
									},
								},
							},
						},
					},
				},
			},
		},
		corev1.Volume{
			Name: volClientSA,
			VolumeSource: corev1.VolumeSource{
				Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{
						{
							ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
								Path:              "token",
								ExpirationSeconds: &expSeconds,
							},
						},
						{
							ConfigMap: &corev1.ConfigMapProjection{
								LocalObjectReference: corev1.LocalObjectReference{Name: config.ProxyCAConfigMapName},
								Items:                []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}},
							},
						},
						{
							DownwardAPI: &corev1.DownwardAPIProjection{
								Items: []corev1.DownwardAPIVolumeFile{
									{
										Path:     "namespace",
										FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"},
									},
								},
							},
						},
					},
				},
			},
		},
	)
}


func normalizeOperatorDeployment(base *appsv1.Deployment, opts DeploymentNormalizeOptions) *appsv1.Deployment {
	replicas := int32(1)
	runAsNonRoot := true
	podRunAsUser := int64(65532)
	allowPrivilegeEscalation := false
	readOnlyRootFS := true

	webhookPort := opts.Operator.WebhookPort
	if webhookPort <= 0 {
		webhookPort = 9443
	}
	healthPort := opts.Operator.HealthPort
	if healthPort <= 0 {
		healthPort = 8081
	}
	certDir := opts.Operator.WebhookCertDir
	if strings.TrimSpace(certDir) == "" {
		certDir = "/tmp/k8s-webhook-server/serving-certs"
	}

	labels := mergeMaps(opts.Operator.ExtraPodLabels, mergeMaps(opts.ExtraLabels, map[string]string{
		"app.kubernetes.io/name":     opts.Operator.DeploymentName,
		"app.kubernetes.io/instance": opts.HandlerID,
	}))
	selectorLabels := map[string]string{
		"app.kubernetes.io/name":     opts.Operator.DeploymentName,
		"app.kubernetes.io/instance": opts.HandlerID,
	}

	var dep *appsv1.Deployment
	if base != nil {
		dep = base.DeepCopy()
	} else {
		dep = &appsv1.Deployment{}
	}
	if dep.Spec.Template.Spec.SecurityContext != nil &&
		dep.Spec.Template.Spec.SecurityContext.RunAsUser != nil &&
		*dep.Spec.Template.Spec.SecurityContext.RunAsUser > 0 {
		podRunAsUser = *dep.Spec.Template.Spec.SecurityContext.RunAsUser
	}

	dep.TypeMeta = metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}
	dep.Name = opts.Operator.DeploymentName
	dep.Namespace = opts.Namespace
	dep.Labels = mergeMaps(dep.Labels, labels)
	dep.Spec.Replicas = &replicas
	dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: selectorLabels}
	dep.Spec.Template.Labels = mergeMaps(dep.Spec.Template.Labels, labels)
	if len(opts.TLSCertPEM) > 0 {
		dep.Spec.Template.Annotations = mergeMaps(dep.Spec.Template.Annotations, map[string]string{
			"apislice.sh05.dev/tls-sha256": fmt.Sprintf("%x", sha256.Sum256(opts.TLSCertPEM)),
		})
	} else if opts.CertIssuerAnno != "" {
		dep.Spec.Template.Annotations = mergeMaps(dep.Spec.Template.Annotations, map[string]string{
			"apislice.sh05.dev/cert-issuer": opts.CertIssuerAnno,
		})
	}
	dep.Spec.Template.Spec.ServiceAccountName = opts.Operator.ServiceAccountName
	dep.Spec.Template.Spec.SecurityContext = &corev1.PodSecurityContext{
		RunAsNonRoot: &runAsNonRoot,
		RunAsUser:    &podRunAsUser,
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}

	var c corev1.Container
	if len(dep.Spec.Template.Spec.Containers) > 0 {
		selectedIdx := 0
		for i, cand := range dep.Spec.Template.Spec.Containers {
			if cand.Name == "manager" {
				selectedIdx = i
				break
			}
		}
		c = dep.Spec.Template.Spec.Containers[selectedIdx]
	}
	c.Name = "manager"
	c.Image = opts.Image
	if c.ImagePullPolicy == "" {
		c.ImagePullPolicy = corev1.PullIfNotPresent
	}

	shardVal := "false"
	if opts.ShardMode {
		shardVal = "true"
	}

	// Inject standard APISLICE_* environment variables while preserving existing env vars.
	// APISLICE_BASE_GROUP and base=target maps are intentionally omitted so group-mode rendered
	// manifests contain zero bare baseGroup strings (passing ResidualAudit).
	c.Env = upsertEnv(c.Env, "APISLICE_PREVIEW_ID", opts.PreviewID)
	c.Env = upsertEnv(c.Env, "APISLICE_MODE", opts.Mode)
	c.Env = upsertEnv(c.Env, "APISLICE_MANAGED_NAMESPACE_PREFIX", opts.ManagedPrefix)
	c.Env = upsertEnv(c.Env, "APISLICE_SYSTEM_NAMESPACE", opts.Namespace)
	c.Env = upsertEnv(c.Env, "APISLICE_TARGET_GROUP", opts.TargetGroup)
	if opts.GroupMap.Len() > 0 {
		c.Env = upsertEnv(c.Env, "APISLICE_TARGET_GROUPS", opts.GroupMap.TargetGroupsCSV())
	}

	// Expand and upsert opt-in operator.args only; never force proprietary CLI flags.
	replacer := strings.NewReplacer(
		"{{.HandlerID}}", opts.HandlerID,
		"{{.PreviewID}}", opts.PreviewID,
		"{{.ShardMode}}", shardVal,
		"{{.ManagedNamespacePrefix}}", opts.ManagedPrefix,
		"{{.SystemNamespace}}", opts.Namespace,
		"{{.WebhookCertDir}}", certDir,
		"{{.WebhookPort}}", fmt.Sprintf("%d", webhookPort),
		"{{.TargetGroup}}", opts.TargetGroup,
		"{{.TargetGroups}}", opts.GroupMap.TargetGroupsCSV(),
		"{{.GroupMap}}", opts.GroupMap.MapString(),
		"{{.BaseGroup}}", opts.BaseGroup,
	)
	args := append([]string(nil), c.Args...)
	for _, rawArg := range opts.Operator.Args {
		expanded := replacer.Replace(rawArg)
		if strings.HasPrefix(expanded, "--") {
			if eq := strings.IndexByte(expanded, '='); eq > 2 {
				args = upsertArg(args, expanded[:eq], expanded[eq+1:])
				continue
			}
		}
		if !slices.Contains(args, expanded) {
			args = append(args, expanded)
		}
	}
	c.Args = args

	ports := append([]corev1.ContainerPort(nil), c.Ports...)
	if opts.NeedsWebhookTLS {
		ports = upsertContainerPort(ports, "webhook", webhookPort)
	}
	hasHealthPort := false
	for _, p := range ports {
		if p.ContainerPort == healthPort {
			hasHealthPort = true
			break
		}
	}
	if !hasHealthPort {
		ports = append(ports, corev1.ContainerPort{Name: "health", ContainerPort: healthPort, Protocol: corev1.ProtocolTCP})
	}
	c.Ports = ports

	containerRunAsUser := podRunAsUser
	if c.SecurityContext != nil && c.SecurityContext.RunAsUser != nil && *c.SecurityContext.RunAsUser > 0 {
		containerRunAsUser = *c.SecurityContext.RunAsUser
	}
	c.SecurityContext = &corev1.SecurityContext{
		RunAsNonRoot:             &runAsNonRoot,
		RunAsUser:                &containerRunAsUser,
		AllowPrivilegeEscalation: &allowPrivilegeEscalation,
		ReadOnlyRootFilesystem:   &readOnlyRootFS,
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
	}

	var mounts []corev1.VolumeMount
	for _, m := range c.VolumeMounts {
		if m.Name == "webhook-certs" {
			continue
		}
		mounts = append(mounts, m)
	}
	if opts.NeedsWebhookTLS {
		mounts = append(mounts, corev1.VolumeMount{
			Name:      "webhook-certs",
			MountPath: certDir,
			ReadOnly:  true,
		})
	}
	c.VolumeMounts = mounts

	if c.LivenessProbe == nil {
		c.LivenessProbe = &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: "/healthz",
					Port: intstr.FromInt32(healthPort),
				},
			},
			InitialDelaySeconds: 5,
			PeriodSeconds:       10,
		}
	}
	if c.ReadinessProbe == nil {
		c.ReadinessProbe = &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: "/readyz",
					Port: intstr.FromInt32(healthPort),
				},
			},
			InitialDelaySeconds: 2,
			PeriodSeconds:       3,
		}
	}
	dep.Spec.Template.Spec.Containers = []corev1.Container{c}

	var vols []corev1.Volume
	for _, v := range dep.Spec.Template.Spec.Volumes {
		if v.Name == "webhook-certs" {
			continue
		}
		vols = append(vols, v)
	}
	if opts.NeedsWebhookTLS {
		vols = append(vols, corev1.Volume{
			Name: "webhook-certs",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: opts.Operator.WebhookTLSSecretName,
				},
			},
		})
	}
	dep.Spec.Template.Spec.Volumes = vols
	injectProxySidecar(dep, opts.Proxy)
	return dep
}

func upsertEnv(envs []corev1.EnvVar, name, value string) []corev1.EnvVar {
	for i, e := range envs {
		if e.Name == name {
			envs[i].Value = value
			envs[i].ValueFrom = nil
			return envs
		}
	}
	return append(envs, corev1.EnvVar{Name: name, Value: value})
}

func upsertContainerPort(ports []corev1.ContainerPort, name string, port int32) []corev1.ContainerPort {
	for i, p := range ports {
		if p.Name == name || p.ContainerPort == port {
			ports[i].Name = name
			ports[i].ContainerPort = port
			ports[i].Protocol = corev1.ProtocolTCP
			return ports
		}
	}
	return append(ports, corev1.ContainerPort{Name: name, ContainerPort: port, Protocol: corev1.ProtocolTCP})
}

func upsertArg(args []string, key, value string) []string {
	prefix := key + "="
	for i, a := range args {
		if strings.HasPrefix(a, prefix) {
			args[i] = prefix + value
			return args
		}
	}
	return append(args, prefix+value)
}

func buildWebhookService(op config.OperatorConfig, nsName, instance string, extraLabels map[string]string) *corev1.Service {
	webhookPort := op.WebhookPort
	if webhookPort <= 0 {
		webhookPort = 9443
	}
	return &corev1.Service{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      op.WebhookServiceName,
			Namespace: nsName,
			Labels:    extraLabels,
		},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{
				"app.kubernetes.io/name":     op.DeploymentName,
				"app.kubernetes.io/instance": instance,
			},
			Ports: []corev1.ServicePort{
				{
					Name:       "webhook",
					Port:       443,
					TargetPort: intstr.FromInt32(webhookPort),
					Protocol:   corev1.ProtocolTCP,
				},
			},
		},
	}
}

func psaRestrictedLabels() map[string]string {
	return map[string]string{
		config.LabelPSAEnforce:        "restricted",
		config.LabelPSAEnforceVersion: "latest",
		config.LabelPSAWarn:           "restricted",
		config.LabelPSAAudit:          "restricted",
	}
}

