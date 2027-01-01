package manifest

import (
	"context"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
)

// Note: BuildMainBundle is an E2E/test-harness helper for standing up the baseline main operator.
// BuildMainBundle constructs the baseline multi-tenant main operator bundle
// (control plane in app-system, webhooks covering main tenants and excluding preview-id CRs).
func BuildMainBundle(sourceDir string, target *config.TargetConfig, image string, tls *certs.Bundle) (*Bundle, error) {
	const operatorNS = "app-system"
	labels := map[string]string{
		"app.kubernetes.io/name":    "app-operator",
		"app.kubernetes.io/part-of": "app-operator-main",
	}
	art, err := loadArtifacts(context.Background(), sourceDir, target)
	if err != nil {
		return nil, err
	}
	op := target.EffectiveOperator()
	var caBytes, serverCertBytes []byte
	if tls != nil {
		caBytes = tls.CABundle
		serverCertBytes = tls.ServerCert
	}
	hasConversion := false
	for _, crd := range art.CRDs {
		if crd.Spec.Conversion != nil && crd.Spec.Conversion.Strategy == apiextensionsv1.WebhookConverter {
			hasConversion = true
			break
		}
		cfg, ok := target.FindCRDByGroupAndPlural(crd.Spec.Group, crd.Spec.Names.Plural)
		if !ok {
			cfg, ok = target.FindCRD(crd.Spec.Names.Plural)
		}
		if ok && cfg.Conversion && len(crd.Spec.Versions) > 1 {
			hasConversion = true
			break
		}
	}
	needsWebhookTLS := art.ValidatingWebhook != nil || art.MutatingWebhook != nil || hasConversion

	crds := make([]*apiextensionsv1.CustomResourceDefinition, 0, len(art.CRDs))
	for _, crd := range art.CRDs {
		c := crd.DeepCopy()
		var crdCfg *config.CRDConfig
		if cfg, ok := target.FindCRDByGroupAndPlural(c.Spec.Group, c.Spec.Names.Plural); ok {
			crdCfg = &cfg
		} else if cfg, ok := target.FindCRD(c.Spec.Names.Plural); ok {
			crdCfg = &cfg
		}
		wireCRDConversion(c, crdCfg, operatorNS, op.WebhookServiceName, caBytes, "")
		crds = append(crds, c)
	}

	sa := &corev1.ServiceAccount{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
		ObjectMeta: metav1.ObjectMeta{Name: op.ServiceAccountName, Namespace: operatorNS, Labels: labels},
	}
	clusterRole := &rbacv1.ClusterRole{
		TypeMeta:   metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{Name: "app-operator-main-controller", Labels: labels},
		Rules:      art.ClusterRole.Rules,
	}
	clusterRoleBinding := &rbacv1.ClusterRoleBinding{
		TypeMeta:   metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding"},
		ObjectMeta: metav1.ObjectMeta{Name: "app-operator-main-controller", Labels: labels},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: clusterRole.Name},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: sa.Name, Namespace: operatorNS}},
	}
	var secret *corev1.Secret
	if needsWebhookTLS && tls != nil {
		secret = &corev1.Secret{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: op.WebhookTLSSecretName, Namespace: operatorNS, Labels: labels},
			Type:       corev1.SecretTypeTLS,
			Data: map[string][]byte{
				"ca.crt":  tls.CABundle,
				"tls.crt": tls.ServerCert,
				"tls.key": tls.ServerKey,
			},
		}
	}
	dep := normalizeOperatorDeployment(art.Deployment, DeploymentNormalizeOptions{
		Operator:        op,
		Namespace:       operatorNS,
		HandlerID:       "main",
		Mode:            "main",
		BaseGroup:       target.BaseGroup,
		TargetGroup:     target.BaseGroup,
		GroupMap:        target.GroupMap("main", config.ModeShard),
		NeedsWebhookTLS: needsWebhookTLS,
		Image:           image,
		ExtraLabels:     labels,
		TLSCertPEM:      serverCertBytes,
	})
	var svc *corev1.Service
	if needsWebhookTLS {
		svc = buildWebhookService(op, operatorNS, "main", labels)
	}

	nsSelector := &metav1.LabelSelector{
		MatchLabels: map[string]string{
			config.LabelMainTenant: "true",
		},
	}
	objSelector := &metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{
			{
				Key:      config.LabelPreviewID,
				Operator: metav1.LabelSelectorOpDoesNotExist,
			},
		},
	}

	var vwc *admissionregistrationv1.ValidatingWebhookConfiguration
	if art.ValidatingWebhook != nil {
		vwc = hardenValidatingWebhook(art.ValidatingWebhook, "app-operator-main-validating", operatorNS, op.WebhookServiceName, caBytes, "", labels, nsSelector, objSelector)
	}
	var mwc *admissionregistrationv1.MutatingWebhookConfiguration
	if art.MutatingWebhook != nil {
		mwc = hardenMutatingWebhook(art.MutatingWebhook, "app-operator-main-mutating", operatorNS, op.WebhookServiceName, caBytes, "", labels, nsSelector, objSelector)
	}

	return &Bundle{
		PreviewID:          "main",
		Mode:               config.ModeGroup,
		BaseGroup:          target.BaseGroup,
		TargetGroup:        target.BaseGroup,
		SystemNSName:       operatorNS,
		TenantNSNames:      append([]string(nil), config.DefaultTenantNamespaces...),
		Image:              image,
		Secret:             secret,
		CRDs:               crds,
		ServiceAccount:     sa,
		ClusterRole:        clusterRole,
		ClusterRoleBinding: clusterRoleBinding,
		Deployment:         dep,
		Service:            svc,
		ValidatingWebhook:  vwc,
		MutatingWebhook:    mwc,
	}, nil
}
