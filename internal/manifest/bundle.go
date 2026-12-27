package manifest

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
)

// Bundle holds all Kubernetes objects synthesized by apislice for a single slice (or main).
type Bundle struct {
	PreviewID          string
	ApplySetID         string
	BaseGroup          string
	TargetGroup        string
	SystemNamespace    *corev1.Namespace
	TenantNamespaces   []*corev1.Namespace
	NamespacePrefix    string
	SystemNSName       string
	TenantNSNames      []string
	Image              string
	Secret             *corev1.Secret
	CRD                *apiextensionsv1.CustomResourceDefinition
	ServiceAccount     *corev1.ServiceAccount
	ClusterRole        *rbacv1.ClusterRole
	ClusterRoleBinding *rbacv1.ClusterRoleBinding
	Deployment         *appsv1.Deployment
	Service            *corev1.Service
	ValidatingWebhook  *admissionregistrationv1.ValidatingWebhookConfiguration
	Samples            []*unstructured.Unstructured
}

// BuildOptions configures BuildBundle.
type BuildOptions struct {
	PreviewID        string
	OutputDir        string
	Target           *config.TargetConfig
	Image            string
	TLS              *certs.Bundle
	TenantNamespaces []string
}

// BuildBundle constructs a multi-tenant, ApplySet-labeled, VAP-fenced preview Bundle.
func BuildBundle(opts BuildOptions) (*Bundle, error) {
	if opts.Target == nil {
		return nil, fmt.Errorf("target config is required")
	}
	if err := config.ValidatePreviewID(opts.PreviewID); err != nil {
		return nil, err
	}
	if opts.TLS == nil || len(opts.TLS.CABundle) == 0 {
		return nil, fmt.Errorf("TLS bundle is required")
	}
	if strings.TrimSpace(opts.Image) == "" {
		return nil, fmt.Errorf("image is required")
	}

	logicalTenants := opts.TenantNamespaces
	if len(logicalTenants) == 0 {
		logicalTenants = config.DefaultTenantNamespaces
	}
	seen := map[string]bool{}
	var tenantNSNames []string
	for _, t := range logicalTenants {
		t = strings.TrimSpace(t)
		if err := config.ValidateTenantName(t); err != nil {
			return nil, err
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		tenantNSNames = append(tenantNSNames, config.TenantNamespace(opts.PreviewID, t))
	}
	sort.Strings(tenantNSNames)

	targetGroup := config.TargetGroup(opts.PreviewID, opts.Target.BaseGroup)
	prefix := config.NamespacePrefix(opts.PreviewID)
	systemNSName := config.SystemNamespace(opts.PreviewID)
	recordName := config.PreviewRecordName(opts.PreviewID)
	applySetID := applyset.ComputeID(recordName, config.PlatformNamespace, "ConfigMap", "")
	memberLabels := applyset.MemberLabels(applySetID, opts.PreviewID)

	systemNS := &corev1.Namespace{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{
			Name: systemNSName,
			Labels: mergeMaps(memberLabels, map[string]string{
				config.LabelSliceRole:         config.RoleSystem,
				config.LabelWorkloadNamespace: "true",
			}),
		},
	}

	tenantNSObjs := make([]*corev1.Namespace, 0, len(tenantNSNames))
	for _, nsName := range tenantNSNames {
		tenantNSObjs = append(tenantNSObjs, &corev1.Namespace{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
			ObjectMeta: metav1.ObjectMeta{
				Name: nsName,
				Labels: mergeMaps(memberLabels, map[string]string{
					config.LabelSliceRole:         config.RoleTenant,
					config.LabelWorkloadNamespace: "true",
				}),
			},
		})
	}

	crd, err := loadCRD(filepath.Join(opts.OutputDir, "config", "crd", "bases", config.PreviewCRDFilename(targetGroup, opts.Target.Plural)))
	if err != nil {
		return nil, err
	}
	crd.Labels = mergeMaps(crd.Labels, memberLabels)

	rawRole, err := loadClusterRole(filepath.Join(opts.OutputDir, "config", "rbac", "role.yaml"))
	if err != nil {
		return nil, err
	}

	sa := &corev1.ServiceAccount{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.OperatorServiceAccountName,
			Namespace: systemNSName,
			Labels:    memberLabels,
		},
	}

	crName := config.PreviewClusterRoleName(opts.PreviewID)
	clusterRole := &rbacv1.ClusterRole{
		TypeMeta: metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{
			Name:   crName,
			Labels: memberLabels,
		},
		Rules: rawRole.Rules,
	}
	clusterRoleBinding := &rbacv1.ClusterRoleBinding{
		TypeMeta: metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding"},
		ObjectMeta: metav1.ObjectMeta{
			Name:   crName,
			Labels: memberLabels,
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "ClusterRole",
			Name:     crName,
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      "ServiceAccount",
				Name:      sa.Name,
				Namespace: systemNSName,
			},
		},
	}

	secret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.WebhookTLSSecretName,
			Namespace: systemNSName,
			Labels:    memberLabels,
		},
		Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{
			"ca.crt":  opts.TLS.CABundle,
			"tls.crt": opts.TLS.ServerCert,
			"tls.key": opts.TLS.ServerKey,
		},
	}

	dep := buildOperatorDeployment(systemNSName, opts.PreviewID, opts.PreviewID, prefix, opts.Image, memberLabels, opts.TLS.ServerCert)
	svc := buildWebhookService(systemNSName, opts.PreviewID, memberLabels)

	vwc, err := loadAndHardenWebhook(
		filepath.Join(opts.OutputDir, "config", "webhook", "manifests.yaml"),
		config.PreviewWebhookConfigName(opts.PreviewID),
		systemNSName,
		opts.TLS.CABundle,
		memberLabels,
		map[string]string{
			config.LabelPreviewID: opts.PreviewID,
		},
	)
	if err != nil {
		return nil, err
	}

	samples, err := loadSamples(filepath.Join(opts.OutputDir, "config", "samples"), tenantNSNames[0])
	if err != nil {
		return nil, err
	}

	return &Bundle{
		PreviewID:          opts.PreviewID,
		ApplySetID:         applySetID,
		BaseGroup:          opts.Target.BaseGroup,
		TargetGroup:        targetGroup,
		SystemNamespace:    systemNS,
		TenantNamespaces:   tenantNSObjs,
		NamespacePrefix:    prefix,
		SystemNSName:       systemNSName,
		TenantNSNames:      tenantNSNames,
		Image:              opts.Image,
		Secret:             secret,
		CRD:                crd,
		ServiceAccount:     sa,
		ClusterRole:        clusterRole,
		ClusterRoleBinding: clusterRoleBinding,
		Deployment:         dep,
		Service:            svc,
		ValidatingWebhook:  vwc,
		Samples:            samples,
	}, nil
}

// MemberRefs returns every Kubernetes resource managed by this slice's KEP-3659 ApplySet.
func (b *Bundle) MemberRefs() []applyset.MemberRef {
	var refs []applyset.MemberRef
	if b.SystemNamespace != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: b.SystemNamespace.Name,
		})
	}
	for _, ns := range b.TenantNamespaces {
		refs = append(refs, applyset.MemberRef{
			Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: ns.Name,
		})
	}
	if b.CRD != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition", Resource: "customresourcedefinitions", Name: b.CRD.Name,
		})
	}
	if b.Secret != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "", Version: "v1", Kind: "Secret", Resource: "secrets", Namespace: b.Secret.Namespace, Name: b.Secret.Name,
		})
	}
	if b.ServiceAccount != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "", Version: "v1", Kind: "ServiceAccount", Resource: "serviceaccounts", Namespace: b.ServiceAccount.Namespace, Name: b.ServiceAccount.Name,
		})
	}
	if b.ClusterRole != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole", Resource: "clusterroles", Name: b.ClusterRole.Name,
		})
	}
	if b.ClusterRoleBinding != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding", Resource: "clusterrolebindings", Name: b.ClusterRoleBinding.Name,
		})
	}
	if b.Deployment != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: b.Deployment.Namespace, Name: b.Deployment.Name,
		})
	}
	if b.Service != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "", Version: "v1", Kind: "Service", Resource: "services", Namespace: b.Service.Namespace, Name: b.Service.Name,
		})
	}
	if b.ValidatingWebhook != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingWebhookConfiguration", Resource: "validatingwebhookconfigurations", Name: b.ValidatingWebhook.Name,
		})
	}
	return refs
}

// AllNamespaces returns every slice-managed namespace (system + tenants).
func (b *Bundle) AllNamespaces() []string {
	out := make([]string, 0, 1+len(b.TenantNSNames))
	if b.SystemNSName != "" {
		out = append(out, b.SystemNSName)
	}
	out = append(out, b.TenantNSNames...)
	sort.Strings(out)
	return out
}

// BuildMainBundle constructs the baseline multi-tenant main operator bundle
// (control plane in app-system, webhooks covering namespaces labeled apislice.sh05.dev/main-tenant=true).
func BuildMainBundle(sourceDir string, target *config.TargetConfig, image string, tls *certs.Bundle) (*Bundle, error) {
	const operatorNS = "app-system"
	labels := map[string]string{
		"app.kubernetes.io/name":    "app-operator",
		"app.kubernetes.io/part-of": "app-operator-main",
	}
	crd, err := loadCRD(filepath.Join(sourceDir, "config", "crd", "bases", config.PreviewCRDFilename(target.BaseGroup, target.Plural)))
	if err != nil {
		return nil, err
	}
	rawRole, err := loadClusterRole(filepath.Join(sourceDir, "config", "rbac", "role.yaml"))
	if err != nil {
		return nil, err
	}

	sa := &corev1.ServiceAccount{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
		ObjectMeta: metav1.ObjectMeta{Name: config.OperatorServiceAccountName, Namespace: operatorNS, Labels: labels},
	}
	clusterRole := &rbacv1.ClusterRole{
		TypeMeta:   metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{Name: "app-operator-main-controller", Labels: labels},
		Rules:      rawRole.Rules,
	}
	clusterRoleBinding := &rbacv1.ClusterRoleBinding{
		TypeMeta:   metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding"},
		ObjectMeta: metav1.ObjectMeta{Name: "app-operator-main-controller", Labels: labels},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: clusterRole.Name},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: sa.Name, Namespace: operatorNS}},
	}
	secret := &corev1.Secret{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{Name: config.WebhookTLSSecretName, Namespace: operatorNS, Labels: labels},
		Type:       corev1.SecretTypeTLS,
		Data: map[string][]byte{
			"ca.crt":  tls.CABundle,
			"tls.crt": tls.ServerCert,
			"tls.key": tls.ServerKey,
		},
	}
	dep := buildOperatorDeployment(operatorNS, "main", "", "", image, labels, tls.ServerCert)
	svc := buildWebhookService(operatorNS, "main", labels)
	vwc, err := loadAndHardenWebhook(
		filepath.Join(sourceDir, "config", "webhook", "manifests.yaml"),
		"app-operator-main-validating",
		operatorNS,
		tls.CABundle,
		labels,
		map[string]string{
			config.LabelMainTenant: "true",
		},
	)
	if err != nil {
		return nil, err
	}

	return &Bundle{
		PreviewID:          "main",
		BaseGroup:          target.BaseGroup,
		TargetGroup:        target.BaseGroup,
		SystemNSName:       operatorNS,
		TenantNSNames:      append([]string(nil), config.DefaultTenantNamespaces...),
		Image:              image,
		Secret:             secret,
		CRD:                crd,
		ServiceAccount:     sa,
		ClusterRole:        clusterRole,
		ClusterRoleBinding: clusterRoleBinding,
		Deployment:         dep,
		Service:            svc,
		ValidatingWebhook:  vwc,
	}, nil
}

// RenderYAMLFiles marshals every object in the bundle to deterministic YAML documents keyed by filename.
func (b *Bundle) RenderYAMLFiles() (map[string][]byte, error) {
	files := map[string][]byte{}
	add := func(name string, obj any) error {
		if obj == nil {
			return nil
		}
		data, err := yaml.Marshal(obj)
		if err != nil {
			return fmt.Errorf("marshal %s: %w", name, err)
		}
		files[name] = data
		return nil
	}
	if b.SystemNamespace != nil {
		if err := add("00-namespace-system.yaml", b.SystemNamespace); err != nil {
			return nil, err
		}
	}
	for i, ns := range b.TenantNamespaces {
		if err := add(fmt.Sprintf("01-namespace-tenant-%02d-%s.yaml", i, ns.Name), ns); err != nil {
			return nil, err
		}
	}
	if err := add("10-crd.yaml", b.CRD); err != nil {
		return nil, err
	}
	if err := add("20-secret-tls.yaml", b.Secret); err != nil {
		return nil, err
	}
	if err := add("30-serviceaccount.yaml", b.ServiceAccount); err != nil {
		return nil, err
	}
	if err := add("31-clusterrole.yaml", b.ClusterRole); err != nil {
		return nil, err
	}
	if err := add("32-clusterrolebinding.yaml", b.ClusterRoleBinding); err != nil {
		return nil, err
	}
	if err := add("40-deployment.yaml", b.Deployment); err != nil {
		return nil, err
	}
	if err := add("41-service.yaml", b.Service); err != nil {
		return nil, err
	}
	if err := add("50-validatingwebhook.yaml", b.ValidatingWebhook); err != nil {
		return nil, err
	}
	for i, s := range b.Samples {
		if err := add(fmt.Sprintf("90-sample-%02d-%s.yaml", i, s.GetName()), s.Object); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func buildOperatorDeployment(nsName, handlerID, previewID, managedPrefix, image string, extraLabels map[string]string, tlsCertPEM []byte) *appsv1.Deployment {
	replicas := int32(1)
	runAsNonRoot := true
	runAsUser := int64(65532)
	allowPrivilegeEscalation := false
	readOnlyRootFS := true

	labels := mergeMaps(extraLabels, map[string]string{
		"app.kubernetes.io/name":        config.OperatorDeploymentName,
		"app.kubernetes.io/instance":    handlerID,
		"staging.example.io/managed-by": config.LabelManagedByValue,
	})
	selectorLabels := map[string]string{
		"app.kubernetes.io/name":     config.OperatorDeploymentName,
		"app.kubernetes.io/instance": handlerID,
	}

	args := []string{
		"--handler-id=" + handlerID,
		"--preview-id=" + previewID,
		"--managed-namespace-prefix=" + managedPrefix,
		"--metrics-bind-address=0",
		"--health-probe-bind-address=:8081",
		"--webhook-cert-dir=/tmp/k8s-webhook-server/serving-certs",
		"--webhook-port=9443",
	}

	return &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.OperatorDeploymentName,
			Namespace: nsName,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: selectorLabels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels,
					Annotations: map[string]string{
						"apislice.sh05.dev/tls-sha256": fmt.Sprintf("%x", sha256.Sum256(tlsCertPEM)),
					},
				},
				Spec: corev1.PodSpec{
					ServiceAccountName: config.OperatorServiceAccountName,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &runAsNonRoot,
						RunAsUser:    &runAsUser,
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					Containers: []corev1.Container{
						{
							Name:            "manager",
							Image:           image,
							ImagePullPolicy: corev1.PullIfNotPresent,
							Args:            args,
							Ports: []corev1.ContainerPort{
								{Name: "webhook", ContainerPort: 9443, Protocol: corev1.ProtocolTCP},
								{Name: "health", ContainerPort: 8081, Protocol: corev1.ProtocolTCP},
							},
							SecurityContext: &corev1.SecurityContext{
								RunAsNonRoot:             &runAsNonRoot,
								RunAsUser:                &runAsUser,
								AllowPrivilegeEscalation: &allowPrivilegeEscalation,
								ReadOnlyRootFilesystem:   &readOnlyRootFS,
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "webhook-certs",
									MountPath: "/tmp/k8s-webhook-server/serving-certs",
									ReadOnly:  true,
								},
							},
							LivenessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{
									HTTPGet: &corev1.HTTPGetAction{
										Path: "/healthz",
										Port: intstr.FromInt32(8081),
									},
								},
								InitialDelaySeconds: 5,
								PeriodSeconds:       10,
							},
							ReadinessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{
									HTTPGet: &corev1.HTTPGetAction{
										Path: "/readyz",
										Port: intstr.FromInt32(8081),
									},
								},
								InitialDelaySeconds: 2,
								PeriodSeconds:       3,
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "webhook-certs",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName: config.WebhookTLSSecretName,
								},
							},
						},
					},
				},
			},
		},
	}
}

func buildWebhookService(nsName, instance string, extraLabels map[string]string) *corev1.Service {
	return &corev1.Service{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.WebhookServiceName,
			Namespace: nsName,
			Labels:    extraLabels,
		},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{
				"app.kubernetes.io/name":     config.OperatorDeploymentName,
				"app.kubernetes.io/instance": instance,
			},
			Ports: []corev1.ServicePort{
				{
					Name:       "webhook",
					Port:       443,
					TargetPort: intstr.FromInt32(9443),
					Protocol:   corev1.ProtocolTCP,
				},
			},
		},
	}
}

func loadCRD(path string) (*apiextensionsv1.CustomResourceDefinition, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read CRD %s: %w", path, err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(data, &crd); err != nil {
		return nil, fmt.Errorf("parse CRD %s: %w", path, err)
	}
	crd.TypeMeta = metav1.TypeMeta{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition"}
	return &crd, nil
}

func loadClusterRole(path string) (*rbacv1.ClusterRole, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read RBAC %s: %w", path, err)
	}
	var cr rbacv1.ClusterRole
	if err := yaml.Unmarshal(data, &cr); err != nil {
		return nil, fmt.Errorf("parse RBAC %s: %w", path, err)
	}
	return &cr, nil
}

func loadAndHardenWebhook(path, name, svcNS string, caBundle []byte, labels, nsSelector map[string]string) (*admissionregistrationv1.ValidatingWebhookConfiguration, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read webhook manifest %s: %w", path, err)
	}
	var vwc admissionregistrationv1.ValidatingWebhookConfiguration
	if err := yaml.Unmarshal(data, &vwc); err != nil {
		return nil, fmt.Errorf("parse webhook manifest %s: %w", path, err)
	}
	vwc.TypeMeta = metav1.TypeMeta{APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingWebhookConfiguration"}
	vwc.Name = name
	vwc.Labels = mergeMaps(vwc.Labels, labels)

	failPolicy := admissionregistrationv1.Fail
	sideEffects := admissionregistrationv1.SideEffectClassNone
	matchPolicy := admissionregistrationv1.Exact
	timeout := int32(5)
	port := int32(443)

	for i := range vwc.Webhooks {
		wh := &vwc.Webhooks[i]
		var svcPath *string
		if wh.ClientConfig.Service != nil {
			svcPath = wh.ClientConfig.Service.Path
		}
		wh.ClientConfig = admissionregistrationv1.WebhookClientConfig{
			CABundle: caBundle,
			Service: &admissionregistrationv1.ServiceReference{
				Namespace: svcNS,
				Name:      config.WebhookServiceName,
				Path:      svcPath,
				Port:      &port,
			},
		}
		wh.NamespaceSelector = &metav1.LabelSelector{
			MatchLabels: nsSelector,
		}
		wh.FailurePolicy = &failPolicy
		wh.TimeoutSeconds = &timeout
		wh.SideEffects = &sideEffects
		wh.MatchPolicy = &matchPolicy
		wh.AdmissionReviewVersions = []string{"v1"}
	}
	return &vwc, nil
}

func loadSamples(sampleDir, namespace string) ([]*unstructured.Unstructured, error) {
	entries, err := os.ReadDir(sampleDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && (strings.HasSuffix(e.Name(), ".yaml") || strings.HasSuffix(e.Name(), ".yml")) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	var samples []*unstructured.Unstructured
	for _, n := range names {
		data, err := os.ReadFile(filepath.Join(sampleDir, n))
		if err != nil {
			return nil, err
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
		for {
			var m map[string]any
			err := dec.Decode(&m)
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("parse sample %s: %w", n, err)
			}
			if len(m) == 0 {
				continue
			}
			u := &unstructured.Unstructured{Object: m}
			u.SetNamespace(namespace)
			samples = append(samples, u)
		}
	}
	return samples, nil
}

func mergeMaps(a, b map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
