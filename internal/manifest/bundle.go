package manifest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

// Bundle holds all Kubernetes objects synthesized by apislice for a single slice (or main).
type Bundle struct {
	PreviewID          string
	Mode               config.SliceMode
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
	Certificate        *unstructured.Unstructured
	ProxyTLSSecret     *corev1.Secret
	ProxyCAConfigMap   *corev1.ConfigMap
	CRDs               []*apiextensionsv1.CustomResourceDefinition
	ServiceAccount     *corev1.ServiceAccount
	ClusterRole        *rbacv1.ClusterRole
	ClusterRoleBinding *rbacv1.ClusterRoleBinding
	Deployment         *appsv1.Deployment
	Service            *corev1.Service
	NetworkPolicy      *networkingv1.NetworkPolicy
	ValidatingWebhook  *admissionregistrationv1.ValidatingWebhookConfiguration
	MutatingWebhook    *admissionregistrationv1.MutatingWebhookConfiguration
	Samples            []*unstructured.Unstructured
}

// BuildOptions configures BuildBundle.
type BuildOptions struct {
	PreviewID            string
	Mode                 config.SliceMode
	OutputDir            string
	Target               *config.TargetConfig
	Image                string
	TLS                       *certs.Bundle
	ProxyTLS                  *certs.Bundle
	CertIssuer                *config.CertIssuerRef
	CertTTL                   time.Duration
	TenantNamespaces          []string
	EnforcePSARestricted      bool
	NetworkPolicyEnabled      bool
	APIProxyEnabled           bool
	APIProxyImage             string
	APIProxyPort              int32
	APIProxyRewriteNamespaces bool
	PlatformNamespace         string
}

// OwnedResourcesFromBundle derives the canonical state.OwnedResources struct from an assembled Bundle.
func OwnedResourcesFromBundle(bundle *Bundle, op config.OperatorConfig, certIssuer *config.CertIssuerRef) state.OwnedResources {
	if bundle == nil {
		return state.OwnedResources{}
	}
	var crdNames []string
	for _, c := range bundle.CRDs {
		if c != nil {
			crdNames = append(crdNames, c.Name)
		}
	}
	owned := state.NewOwnedResourcesWithOperator(
		bundle.PreviewID,
		bundle.Mode,
		op,
		crdNames,
		bundle.ValidatingWebhook != nil,
		bundle.MutatingWebhook != nil,
		bundle.TenantNSNames,
	)
	if bundle.Service == nil {
		owned.Service = ""
	}
	if bundle.Secret == nil && bundle.Certificate == nil {
		owned.TLSSecret = ""
		owned.TLSCertificate = ""
	} else if certIssuer != nil {
		owned.TLSCertificate = owned.TLSSecret
	}
	if bundle.NetworkPolicy != nil {
		owned.NetworkPolicy = config.SystemNetworkPolicyName
	}
	if bundle.ProxyTLSSecret != nil {
		owned.ProxyTLSSecret = bundle.ProxyTLSSecret.Name
	}
	if bundle.ProxyCAConfigMap != nil {
		owned.ProxyCAConfigMap = bundle.ProxyCAConfigMap.Name
	}
	return owned
}

type loadedArtifacts struct {
	CRDs              []*apiextensionsv1.CustomResourceDefinition
	ClusterRole       *rbacv1.ClusterRole
	ServiceAccount    *corev1.ServiceAccount
	Deployment        *appsv1.Deployment
	Service           *corev1.Service
	ValidatingWebhook *admissionregistrationv1.ValidatingWebhookConfiguration
	MutatingWebhook   *admissionregistrationv1.MutatingWebhookConfiguration
}

// BuildBundle constructs a multi-tenant, ApplySet-labeled, VAP-fenced preview Bundle.
// In ModeGroup it isolates all CRDs under <previewID>.<baseGroup>.
// In ModeShard it omits shared CRDs and locks webhooks + samples with apislice.sh05.dev/preview-id.
func BuildBundle(opts BuildOptions) (*Bundle, error) {
	return BuildBundleContext(context.Background(), opts)
}

// BuildBundleContext constructs a preview Bundle using ctx for optional Kustomize rendering.
func BuildBundleContext(ctx context.Context, opts BuildOptions) (*Bundle, error) {
	if opts.Target == nil {
		return nil, fmt.Errorf("target config is required")
	}
	if err := config.ValidatePreviewID(opts.PreviewID); err != nil {
		return nil, err
	}
	if opts.CertIssuer != nil {
		if err := config.ValidateCertIssuerRef(opts.CertIssuer); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(opts.Image) == "" {
		return nil, fmt.Errorf("image is required")
	}

	art, err := loadArtifacts(ctx, opts.OutputDir, opts.Target)
	if err != nil {
		return nil, err
	}
	return assembleBundle(opts, art)
}

// BuildBundleFromManifestDocs constructs a preview Bundle from raw YAML manifest documents
// (used by the in-cluster PreviewSlice Operator so it never touches a source repo checkout).
func BuildBundleFromManifestDocs(opts BuildOptions, docs map[string][]byte) (*Bundle, error) {
	if opts.Target == nil {
		return nil, fmt.Errorf("target config is required")
	}
	if err := config.ValidatePreviewID(opts.PreviewID); err != nil {
		return nil, err
	}
	if opts.CertIssuer != nil {
		if err := config.ValidateCertIssuerRef(opts.CertIssuer); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(opts.Image) == "" {
		return nil, fmt.Errorf("image is required")
	}

	var combined bytes.Buffer
	keys := make([]string, 0, len(docs))
	for k := range docs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		data := bytes.TrimSpace(docs[k])
		if len(data) == 0 {
			continue
		}
		if combined.Len() > 0 {
			combined.WriteString("\n---\n")
		}
		combined.Write(data)
		combined.WriteByte('\n')
	}
	art, err := decodeArtifactsYAML(combined.Bytes(), "BundleConfigMap", true)
	if err != nil {
		return nil, err
	}
	return assembleBundle(opts, art)
}

func assembleBundle(opts BuildOptions, art *loadedArtifacts) (*Bundle, error) {
	mode := opts.Mode
	if mode == "" || mode == config.ModeAuto {
		mode = config.ModeGroup
	}
	if mode != config.ModeGroup && mode != config.ModeShard {
		return nil, fmt.Errorf("unsupported bundle mode %q", mode)
	}

	op := opts.Target.EffectiveOperator()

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
	if mode == config.ModeShard {
		targetGroup = opts.Target.BaseGroup
	}
	prefix := config.NamespacePrefix(opts.PreviewID)
	systemNSName := config.SystemNamespace(opts.PreviewID)
	recordName := config.PreviewRecordName(opts.PreviewID)
	platNS := config.ResolvePlatformNamespace(opts.PlatformNamespace)
	applySetID := applyset.ComputeID(recordName, platNS, "ConfigMap", "")
	memberLabels := applyset.MemberLabels(applySetID, opts.PreviewID)
	memberLabels[config.LabelShardMode] = string(mode)

	sysLabels := mergeMaps(op.ExtraNamespaceLabels, mergeMaps(memberLabels, map[string]string{
		config.LabelSliceRole: config.RoleSystem,
	}))
	if opts.EnforcePSARestricted {
		sysLabels = mergeMaps(sysLabels, psaRestrictedLabels())
	}
	systemNS := &corev1.Namespace{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{
			Name:   systemNSName,
			Labels: sysLabels,
		},
	}

	tenantNSObjs := make([]*corev1.Namespace, 0, len(tenantNSNames))
	for _, nsName := range tenantNSNames {
		tLabels := mergeMaps(op.ExtraNamespaceLabels, mergeMaps(memberLabels, map[string]string{
			config.LabelSliceRole: config.RoleTenant,
		}))
		if opts.EnforcePSARestricted {
			tLabels = mergeMaps(tLabels, psaRestrictedLabels())
		}
		tenantNSObjs = append(tenantNSObjs, &corev1.Namespace{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
			ObjectMeta: metav1.ObjectMeta{
				Name:   nsName,
				Labels: tLabels,
			},
		})
	}

	if mode == config.ModeGroup && len(art.CRDs) == 0 {
		return nil, fmt.Errorf("no CRDs loaded for group mode")
	}
	hasConversion := false
	if mode == config.ModeGroup {
		for _, crd := range art.CRDs {
			if crd.Spec.Conversion != nil && crd.Spec.Conversion.Strategy == apiextensionsv1.WebhookConverter {
				hasConversion = true
				break
			}
			if cfg, ok := opts.Target.FindCRD(crd.Spec.Names.Plural); ok && cfg.Conversion && len(crd.Spec.Versions) > 1 {
				hasConversion = true
				break
			}
		}
	}
	hasWebhooks := art.ValidatingWebhook != nil || art.MutatingWebhook != nil
	needsWebhookTLS := hasWebhooks || hasConversion

	certManagerMode := opts.CertIssuer != nil
	var (
		caBundle       []byte
		caInject       string
		tlsCertPEM     []byte
		certIssuerAnno string
		secret         *corev1.Secret
		certObj        *unstructured.Unstructured
	)
	if needsWebhookTLS {
		if certManagerMode {
			caInject = systemNSName + "/" + op.WebhookTLSSecretName
			certIssuerAnno = opts.CertIssuer.Normalized().String()
			certObj = buildCertManagerCertificate(systemNSName, op, opts.CertIssuer, opts.CertTTL, memberLabels)
		} else {
			if opts.TLS == nil || len(opts.TLS.CABundle) == 0 {
				return nil, fmt.Errorf("TLS bundle or CertIssuer is required when webhooks or conversion webhooks are present")
			}
			caBundle = opts.TLS.CABundle
			tlsCertPEM = opts.TLS.ServerCert
			secret = &corev1.Secret{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
				ObjectMeta: metav1.ObjectMeta{
					Name:      op.WebhookTLSSecretName,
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
		}
	}

	var (
		proxyTLSSecret   *corev1.Secret
		proxyCAConfigMap *corev1.ConfigMap
		proxyOpts        proxySidecarOpts
	)
	if opts.APIProxyEnabled && (mode == config.ModeShard || opts.APIProxyRewriteNamespaces) {
		if opts.ProxyTLS == nil || len(opts.ProxyTLS.CABundle) == 0 {
			return nil, fmt.Errorf("ProxyTLS bundle is required when apiProxy sidecar injection is enabled")
		}
		proxyPort := opts.APIProxyPort
		if proxyPort <= 0 {
			proxyPort = config.DefaultProxyPort
		}
		proxyImage := strings.TrimSpace(opts.APIProxyImage)
		if proxyImage == "" {
			proxyImage = config.DefaultProxyImage
		}
		proxyTLSSecret = &corev1.Secret{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      config.ProxyTLSSecretName,
				Namespace: systemNSName,
				Labels:    memberLabels,
			},
			Type: corev1.SecretTypeTLS,
			Data: map[string][]byte{
				"ca.crt":  opts.ProxyTLS.CABundle,
				"tls.crt": opts.ProxyTLS.ServerCert,
				"tls.key": opts.ProxyTLS.ServerKey,
			},
		}
		proxyCAConfigMap = &corev1.ConfigMap{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      config.ProxyCAConfigMapName,
				Namespace: systemNSName,
				Labels:    memberLabels,
			},
			Data: map[string]string{
				"ca.crt": string(opts.ProxyTLS.CABundle),
			},
		}
		proxyGroup := ""
		if mode == config.ModeShard {
			proxyGroup = opts.Target.BaseGroup
		}
		proxyOpts = proxySidecarOpts{
			Enabled:           true,
			Image:             proxyImage,
			Port:              proxyPort,
			HealthPort:        proxyPort + 1,
			Mode:              string(mode),
			Group:             proxyGroup,
			PreviewID:         opts.PreviewID,
			ManagedPrefix:     prefix,
			RewriteNamespaces: opts.APIProxyRewriteNamespaces,
			CertPEM:           opts.ProxyTLS.ServerCert,
		}
	}

	var crds []*apiextensionsv1.CustomResourceDefinition
	if mode == config.ModeGroup {
		for _, crd := range art.CRDs {
			crdCopy := crd.DeepCopy()
			crdCopy.Labels = mergeMaps(crdCopy.Labels, memberLabels)
			var crdCfg *config.CRDConfig
			if cfg, ok := opts.Target.FindCRD(crdCopy.Spec.Names.Plural); ok {
				crdCfg = &cfg
			}
			wireCRDConversion(crdCopy, crdCfg, systemNSName, op.WebhookServiceName, caBundle, caInject)
			crds = append(crds, crdCopy)
		}
	}

	sa := &corev1.ServiceAccount{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      op.ServiceAccountName,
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
		Rules: art.ClusterRole.Rules,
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

	dep := normalizeOperatorDeployment(
		art.Deployment,
		op,
		systemNSName,
		opts.PreviewID,
		opts.PreviewID,
		string(mode),
		opts.Target.BaseGroup,
		targetGroup,
		prefix,
		mode == config.ModeShard,
		needsWebhookTLS,
		opts.Image,
		memberLabels,
		tlsCertPEM,
		certIssuerAnno,
		proxyOpts,
	)
	var svc *corev1.Service
	if needsWebhookTLS {
		svc = buildWebhookService(op, systemNSName, opts.PreviewID, memberLabels)
	}
	var netpol *networkingv1.NetworkPolicy
	if opts.NetworkPolicyEnabled {
		netpol = buildSystemNetworkPolicy(op, systemNSName, opts.PreviewID, needsWebhookTLS, proxyOpts.HealthPort, memberLabels)
	}

	nsSelector := &metav1.LabelSelector{
		MatchLabels: map[string]string{
			config.LabelPreviewID: opts.PreviewID,
		},
	}
	var objSelector *metav1.LabelSelector
	if mode == config.ModeShard {
		objSelector = &metav1.LabelSelector{
			MatchLabels: map[string]string{
				config.LabelPreviewID: opts.PreviewID,
			},
		}
	}

	var vwc *admissionregistrationv1.ValidatingWebhookConfiguration
	if art.ValidatingWebhook != nil {
		vwc = hardenValidatingWebhook(
			art.ValidatingWebhook,
			config.PreviewWebhookConfigName(opts.PreviewID),
			systemNSName,
			op.WebhookServiceName,
			caBundle,
			caInject,
			memberLabels,
			nsSelector,
			objSelector,
		)
	}
	var mwc *admissionregistrationv1.MutatingWebhookConfiguration
	if art.MutatingWebhook != nil {
		mwc = hardenMutatingWebhook(
			art.MutatingWebhook,
			config.PreviewMutatingWebhookConfigName(opts.PreviewID),
			systemNSName,
			op.WebhookServiceName,
			caBundle,
			caInject,
			memberLabels,
			nsSelector,
			objSelector,
		)
	}

	var samples []*unstructured.Unstructured
	if opts.OutputDir != "" {
		var err error
		samples, err = loadSamples(filepath.Join(opts.OutputDir, opts.Target.SamplesDir()), tenantNSNames[0])
		if err != nil {
			return nil, err
		}
		if mode == config.ModeShard {
			for _, s := range samples {
				lbls := s.GetLabels()
				if lbls == nil {
					lbls = map[string]string{}
				}
				lbls[config.LabelPreviewID] = opts.PreviewID
				s.SetLabels(lbls)
			}
		}
	}

	return &Bundle{
		PreviewID:          opts.PreviewID,
		Mode:               mode,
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
		Certificate:        certObj,
		ProxyTLSSecret:     proxyTLSSecret,
		ProxyCAConfigMap:   proxyCAConfigMap,
		CRDs:               crds,
		ServiceAccount:     sa,
		ClusterRole:        clusterRole,
		ClusterRoleBinding: clusterRoleBinding,
		Deployment:         dep,
		Service:            svc,
		NetworkPolicy:      netpol,
		ValidatingWebhook:  vwc,
		MutatingWebhook:    mwc,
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
	for _, crd := range b.CRDs {
		refs = append(refs, applyset.MemberRef{
			Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition", Resource: "customresourcedefinitions", Name: crd.Name,
		})
	}
	if b.Secret != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "", Version: "v1", Kind: "Secret", Resource: "secrets", Namespace: b.Secret.Namespace, Name: b.Secret.Name,
		})
	}
	if b.Certificate != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "cert-manager.io", Version: "v1", Kind: "Certificate", Resource: "certificates", Namespace: b.Certificate.GetNamespace(), Name: b.Certificate.GetName(),
		})
	}
	if b.ProxyTLSSecret != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "", Version: "v1", Kind: "Secret", Resource: "secrets", Namespace: b.ProxyTLSSecret.Namespace, Name: b.ProxyTLSSecret.Name,
		})
	}
	if b.ProxyCAConfigMap != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "", Version: "v1", Kind: "ConfigMap", Resource: "configmaps", Namespace: b.ProxyCAConfigMap.Namespace, Name: b.ProxyCAConfigMap.Name,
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
	if b.NetworkPolicy != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "networking.k8s.io", Version: "v1", Kind: "NetworkPolicy", Resource: "networkpolicies", Namespace: b.NetworkPolicy.Namespace, Name: b.NetworkPolicy.Name,
		})
	}
	if b.ValidatingWebhook != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingWebhookConfiguration", Resource: "validatingwebhookconfigurations", Name: b.ValidatingWebhook.Name,
		})
	}
	if b.MutatingWebhook != nil {
		refs = append(refs, applyset.MemberRef{
			Group: "admissionregistration.k8s.io", Version: "v1", Kind: "MutatingWebhookConfiguration", Resource: "mutatingwebhookconfigurations", Name: b.MutatingWebhook.Name,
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
		if cfg, ok := target.FindCRD(crd.Spec.Names.Plural); ok && cfg.Conversion && len(crd.Spec.Versions) > 1 {
			hasConversion = true
			break
		}
	}
	needsWebhookTLS := art.ValidatingWebhook != nil || art.MutatingWebhook != nil || hasConversion

	crds := make([]*apiextensionsv1.CustomResourceDefinition, 0, len(art.CRDs))
	for _, crd := range art.CRDs {
		c := crd.DeepCopy()
		var crdCfg *config.CRDConfig
		if cfg, ok := target.FindCRD(c.Spec.Names.Plural); ok {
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
	dep := normalizeOperatorDeployment(art.Deployment, op, operatorNS, "main", "", "main", target.BaseGroup, target.BaseGroup, "", false, needsWebhookTLS, image, labels, serverCertBytes, "", proxySidecarOpts{})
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
	for i, crd := range b.CRDs {
		if err := add(fmt.Sprintf("10-crd-%02d-%s.yaml", i, crd.Spec.Names.Plural), crd); err != nil {
			return nil, err
		}
	}
	if b.Secret != nil {
		if err := add("20-secret-tls.yaml", b.Secret); err != nil {
			return nil, err
		}
	}
	if b.Certificate != nil {
		if err := add("20-certificate-tls.yaml", b.Certificate.Object); err != nil {
			return nil, err
		}
	}
	if b.ProxyTLSSecret != nil {
		if err := add("21-secret-apiproxy-tls.yaml", b.ProxyTLSSecret); err != nil {
			return nil, err
		}
	}
	if b.ProxyCAConfigMap != nil {
		if err := add("22-configmap-apiproxy-ca.yaml", b.ProxyCAConfigMap); err != nil {
			return nil, err
		}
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
	if b.NetworkPolicy != nil {
		if err := add("42-networkpolicy.yaml", b.NetworkPolicy); err != nil {
			return nil, err
		}
	}
	if b.ValidatingWebhook != nil {
		if err := add("50-validatingwebhook.yaml", b.ValidatingWebhook); err != nil {
			return nil, err
		}
	}
	if b.MutatingWebhook != nil {
		if err := add("51-mutatingwebhook.yaml", b.MutatingWebhook); err != nil {
			return nil, err
		}
	}
	for i, s := range b.Samples {
		if err := add(fmt.Sprintf("90-sample-%02d-%s.yaml", i, s.GetName()), s.Object); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func loadArtifacts(ctx context.Context, rootDir string, target *config.TargetConfig) (*loadedArtifacts, error) {
	if overlay := target.KustomizeOverlay(); overlay != "" {
		overlayDir := filepath.Join(rootDir, overlay)
		info, err := os.Stat(overlayDir)
		if err != nil {
			return nil, fmt.Errorf("configured kustomize overlay %q not accessible: %w", overlay, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("configured kustomize overlay %q is not a directory", overlay)
		}
		return loadArtifactsFromKustomize(ctx, overlayDir)
	}
	return loadArtifactsFromFiles(rootDir, target)
}

func loadArtifactsFromKustomize(ctx context.Context, overlayDir string) (*loadedArtifacts, error) {
	raw, err := BuildKustomize(ctx, overlayDir)
	if err != nil {
		return nil, err
	}
	return decodeArtifactsYAML(raw, overlayDir, false)
}

func decodeArtifactsYAML(raw []byte, source string, strictBundle bool) (*loadedArtifacts, error) {
	art := &loadedArtifacts{}
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for {
		var m map[string]any
		err := dec.Decode(&m)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decode manifests from %s: %w", source, err)
		}
		if len(m) == 0 {
			continue
		}
		docBytes, err := yaml.Marshal(m)
		if err != nil {
			return nil, err
		}
		u := &unstructured.Unstructured{Object: m}
		switch u.GetKind() {
		case "CustomResourceDefinition":
			var crd apiextensionsv1.CustomResourceDefinition
			if err := yaml.Unmarshal(docBytes, &crd); err != nil {
				return nil, fmt.Errorf("parse CRD from %s: %w", source, err)
			}
			crd.TypeMeta = metav1.TypeMeta{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition"}
			art.CRDs = append(art.CRDs, &crd)
		case "ClusterRole":
			var cr rbacv1.ClusterRole
			if err := yaml.Unmarshal(docBytes, &cr); err != nil {
				return nil, fmt.Errorf("parse ClusterRole from %s: %w", source, err)
			}
			if art.ClusterRole == nil {
				art.ClusterRole = &cr
			} else {
				art.ClusterRole.Rules = append(art.ClusterRole.Rules, cr.Rules...)
			}
		case "ServiceAccount":
			var sa corev1.ServiceAccount
			if err := yaml.Unmarshal(docBytes, &sa); err != nil {
				return nil, fmt.Errorf("parse ServiceAccount from %s: %w", source, err)
			}
			art.ServiceAccount = &sa
		case "Deployment":
			var dep appsv1.Deployment
			if err := yaml.Unmarshal(docBytes, &dep); err != nil {
				return nil, fmt.Errorf("parse Deployment from %s: %w", source, err)
			}
			art.Deployment = &dep
		case "Service":
			var svc corev1.Service
			if err := yaml.Unmarshal(docBytes, &svc); err != nil {
				return nil, fmt.Errorf("parse Service from %s: %w", source, err)
			}
			art.Service = &svc
		case "ValidatingWebhookConfiguration":
			var vwc admissionregistrationv1.ValidatingWebhookConfiguration
			if err := yaml.Unmarshal(docBytes, &vwc); err != nil {
				return nil, fmt.Errorf("parse ValidatingWebhookConfiguration from %s: %w", source, err)
			}
			if art.ValidatingWebhook == nil {
				art.ValidatingWebhook = &vwc
			} else {
				art.ValidatingWebhook.Webhooks = append(art.ValidatingWebhook.Webhooks, vwc.Webhooks...)
			}
		case "MutatingWebhookConfiguration":
			var mwc admissionregistrationv1.MutatingWebhookConfiguration
			if err := yaml.Unmarshal(docBytes, &mwc); err != nil {
				return nil, fmt.Errorf("parse MutatingWebhookConfiguration from %s: %w", source, err)
			}
			if art.MutatingWebhook == nil {
				art.MutatingWebhook = &mwc
			} else {
				art.MutatingWebhook.Webhooks = append(art.MutatingWebhook.Webhooks, mwc.Webhooks...)
			}
		default:
			if !strictBundle {
				switch u.GetKind() {
				case "Namespace", "ClusterRoleBinding", "Role", "RoleBinding", "ConfigMap", "ServiceMonitor", "PodDisruptionBudget", "NetworkPolicy", "Secret":
					continue
				}
			}
			return nil, fmt.Errorf("unsupported resource kind %q (%s) in %s", u.GetKind(), u.GetName(), source)
		}
	}
	sort.Slice(art.CRDs, func(i, j int) bool {
		return art.CRDs[i].Name < art.CRDs[j].Name
	})
	if art.ClusterRole == nil && !strings.HasSuffix(source, "manager.yaml") {
		return nil, fmt.Errorf("%s did not produce a ClusterRole", source)
	}
	return art, nil
}

func loadArtifactsFromFiles(rootDir string, target *config.TargetConfig) (*loadedArtifacts, error) {
	art := &loadedArtifacts{}
	crdDir := filepath.Join(rootDir, target.CRDBasesDir())
	entries, err := os.ReadDir(crdDir)
	if err != nil {
		return nil, fmt.Errorf("read CRD dir %s: %w", crdDir, err)
	}
	for _, e := range entries {
		if e.IsDir() || (!strings.HasSuffix(e.Name(), ".yaml") && !strings.HasSuffix(e.Name(), ".yml")) {
			continue
		}
		crd, err := loadCRD(filepath.Join(crdDir, e.Name()))
		if err != nil {
			return nil, err
		}
		art.CRDs = append(art.CRDs, crd)
	}
	sort.Slice(art.CRDs, func(i, j int) bool {
		return art.CRDs[i].Name < art.CRDs[j].Name
	})

	cr, err := loadClusterRole(filepath.Join(rootDir, target.RBACFile()))
	if err != nil {
		return nil, err
	}
	art.ClusterRole = cr

	whPath := filepath.Join(rootDir, target.WebhookFile())
	if raw, err := os.ReadFile(whPath); err == nil {
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
		for {
			var m map[string]any
			err := dec.Decode(&m)
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("parse webhook manifest %s: %w", whPath, err)
			}
			if len(m) == 0 {
				continue
			}
			docBytes, err := yaml.Marshal(m)
			if err != nil {
				return nil, err
			}
			u := &unstructured.Unstructured{Object: m}
			switch u.GetKind() {
			case "ValidatingWebhookConfiguration":
				var vwc admissionregistrationv1.ValidatingWebhookConfiguration
				if err := yaml.Unmarshal(docBytes, &vwc); err != nil {
					return nil, err
				}
				if art.ValidatingWebhook == nil {
					art.ValidatingWebhook = &vwc
				} else {
					art.ValidatingWebhook.Webhooks = append(art.ValidatingWebhook.Webhooks, vwc.Webhooks...)
				}
			case "MutatingWebhookConfiguration":
				var mwc admissionregistrationv1.MutatingWebhookConfiguration
				if err := yaml.Unmarshal(docBytes, &mwc); err != nil {
					return nil, err
				}
				if art.MutatingWebhook == nil {
					art.MutatingWebhook = &mwc
				} else {
					art.MutatingWebhook.Webhooks = append(art.MutatingWebhook.Webhooks, mwc.Webhooks...)
				}
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read webhook manifest %s: %w", whPath, err)
	}
	mgrPath := filepath.Join(rootDir, "config", "manager", "manager.yaml")
	if raw, err := os.ReadFile(mgrPath); err == nil {
		mgrArt, parseErr := decodeArtifactsYAML(raw, mgrPath, false)
		if parseErr != nil {
			return nil, parseErr
		}
		if art.Deployment == nil && mgrArt.Deployment != nil {
			art.Deployment = mgrArt.Deployment
		}
		if art.ServiceAccount == nil && mgrArt.ServiceAccount != nil {
			art.ServiceAccount = mgrArt.ServiceAccount
		}
		if art.Service == nil && mgrArt.Service != nil {
			art.Service = mgrArt.Service
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read manager manifest %s: %w", mgrPath, err)
	}
	return art, nil
}

func buildCertManagerCertificate(
	systemNS string,
	op config.OperatorConfig,
	issuer *config.CertIssuerRef,
	certTTL time.Duration,
	labels map[string]string,
) *unstructured.Unstructured {
	norm := issuer.Normalized()
	dur := certTTL
	if dur <= 0 {
		dur = 24 * time.Hour
	}
	renewBefore := dur / 3
	if renewBefore <= 0 || renewBefore >= dur {
		renewBefore = dur / 2
	}
	dnsNames := []any{
		fmt.Sprintf("%s.%s.svc", op.WebhookServiceName, systemNS),
		fmt.Sprintf("%s.%s.svc.cluster.local", op.WebhookServiceName, systemNS),
	}
	lbls := make(map[string]any, len(labels))
	for k, v := range labels {
		lbls[k] = v
	}
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "cert-manager.io/v1",
			"kind":       "Certificate",
			"metadata": map[string]any{
				"name":      op.WebhookTLSSecretName,
				"namespace": systemNS,
				"labels":    lbls,
			},
			"spec": map[string]any{
				"secretName":  op.WebhookTLSSecretName,
				"duration":    dur.String(),
				"renewBefore": renewBefore.String(),
				"dnsNames":    dnsNames,
				"issuerRef": map[string]any{
					"name":  norm.Name,
					"kind":  norm.Kind,
					"group": norm.Group,
				},
			},
		},
	}
}

func wireCRDConversion(crd *apiextensionsv1.CustomResourceDefinition, crdCfg *config.CRDConfig, systemNS, webhookServiceName string, caBundle []byte, caInjectAnnotation string) {
	shouldWire := (crd.Spec.Conversion != nil && crd.Spec.Conversion.Strategy == apiextensionsv1.WebhookConverter) ||
		(crdCfg != nil && crdCfg.Conversion && len(crd.Spec.Versions) > 1)
	if !shouldWire {
		return
	}
	path := "/convert"
	if crd.Spec.Conversion != nil &&
		crd.Spec.Conversion.Webhook != nil &&
		crd.Spec.Conversion.Webhook.ClientConfig != nil &&
		crd.Spec.Conversion.Webhook.ClientConfig.Service != nil &&
		crd.Spec.Conversion.Webhook.ClientConfig.Service.Path != nil &&
		strings.TrimSpace(*crd.Spec.Conversion.Webhook.ClientConfig.Service.Path) != "" {
		path = *crd.Spec.Conversion.Webhook.ClientConfig.Service.Path
	}
	var bundleBytes []byte
	if caInjectAnnotation != "" {
		crd.Annotations = mergeMaps(crd.Annotations, map[string]string{
			config.AnnotationCertManagerInjectCA: caInjectAnnotation,
		})
	} else {
		bundleBytes = append([]byte(nil), caBundle...)
	}
	port := int32(443)
	crd.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{
		Strategy: apiextensionsv1.WebhookConverter,
		Webhook: &apiextensionsv1.WebhookConversion{
			ConversionReviewVersions: []string{"v1"},
			ClientConfig: &apiextensionsv1.WebhookClientConfig{
				CABundle: bundleBytes,
				Service: &apiextensionsv1.ServiceReference{
					Namespace: systemNS,
					Name:      webhookServiceName,
					Path:      &path,
					Port:      &port,
				},
			},
		},
	}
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

func normalizeOperatorDeployment(
	base *appsv1.Deployment,
	op config.OperatorConfig,
	nsName, handlerID, previewID, modeStr, baseGroup, targetGroup, managedPrefix string,
	shardMode, needsWebhookTLS bool,
	image string,
	extraLabels map[string]string,
	tlsCertPEM []byte,
	certIssuerAnno string,
	proxyOpts proxySidecarOpts,
) *appsv1.Deployment {
	replicas := int32(1)
	runAsNonRoot := true
	podRunAsUser := int64(65532)
	allowPrivilegeEscalation := false
	readOnlyRootFS := true

	webhookPort := op.WebhookPort
	if webhookPort <= 0 {
		webhookPort = 9443
	}
	healthPort := op.HealthPort
	if healthPort <= 0 {
		healthPort = 8081
	}
	certDir := op.WebhookCertDir
	if strings.TrimSpace(certDir) == "" {
		certDir = "/tmp/k8s-webhook-server/serving-certs"
	}

	labels := mergeMaps(op.ExtraPodLabels, mergeMaps(extraLabels, map[string]string{
		"app.kubernetes.io/name":     op.DeploymentName,
		"app.kubernetes.io/instance": handlerID,
	}))
	selectorLabels := map[string]string{
		"app.kubernetes.io/name":     op.DeploymentName,
		"app.kubernetes.io/instance": handlerID,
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
	dep.Name = op.DeploymentName
	dep.Namespace = nsName
	dep.Labels = mergeMaps(dep.Labels, labels)
	dep.Spec.Replicas = &replicas
	dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: selectorLabels}
	dep.Spec.Template.Labels = mergeMaps(dep.Spec.Template.Labels, labels)
	if len(tlsCertPEM) > 0 {
		dep.Spec.Template.Annotations = mergeMaps(dep.Spec.Template.Annotations, map[string]string{
			"apislice.sh05.dev/tls-sha256": fmt.Sprintf("%x", sha256.Sum256(tlsCertPEM)),
		})
	} else if certIssuerAnno != "" {
		dep.Spec.Template.Annotations = mergeMaps(dep.Spec.Template.Annotations, map[string]string{
			"apislice.sh05.dev/cert-issuer": certIssuerAnno,
		})
	}
	dep.Spec.Template.Spec.ServiceAccountName = op.ServiceAccountName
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
	c.Image = image
	if c.ImagePullPolicy == "" {
		c.ImagePullPolicy = corev1.PullIfNotPresent
	}

	shardVal := "false"
	if shardMode {
		shardVal = "true"
	}

	// Inject standard APISLICE_* environment variables while preserving existing env vars.
	// APISLICE_BASE_GROUP is intentionally omitted so group-mode rendered manifests contain zero baseGroup strings.
	c.Env = upsertEnv(c.Env, "APISLICE_PREVIEW_ID", previewID)
	c.Env = upsertEnv(c.Env, "APISLICE_MODE", modeStr)
	c.Env = upsertEnv(c.Env, "APISLICE_MANAGED_NAMESPACE_PREFIX", managedPrefix)
	c.Env = upsertEnv(c.Env, "APISLICE_SYSTEM_NAMESPACE", nsName)
	c.Env = upsertEnv(c.Env, "APISLICE_TARGET_GROUP", targetGroup)

	// Expand and upsert opt-in operator.args only; never force proprietary CLI flags.
	replacer := strings.NewReplacer(
		"{{.HandlerID}}", handlerID,
		"{{.PreviewID}}", previewID,
		"{{.ShardMode}}", shardVal,
		"{{.ManagedNamespacePrefix}}", managedPrefix,
		"{{.SystemNamespace}}", nsName,
		"{{.WebhookCertDir}}", certDir,
		"{{.WebhookPort}}", fmt.Sprintf("%d", webhookPort),
		"{{.TargetGroup}}", targetGroup,
		"{{.BaseGroup}}", baseGroup,
	)
	args := append([]string(nil), c.Args...)
	for _, rawArg := range op.Args {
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
	if needsWebhookTLS {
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
	if needsWebhookTLS {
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
	if needsWebhookTLS {
		vols = append(vols, corev1.Volume{
			Name: "webhook-certs",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: op.WebhookTLSSecretName,
				},
			},
		})
	}
	dep.Spec.Template.Spec.Volumes = vols
	injectProxySidecar(dep, proxyOpts)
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

func buildSystemNetworkPolicy(op config.OperatorConfig, nsName, instance string, includeWebhook bool, proxyHealthPort int32, extraLabels map[string]string) *networkingv1.NetworkPolicy {
	tcp := corev1.ProtocolTCP
	udp := corev1.ProtocolUDP
	webhookPortNum := op.WebhookPort
	if webhookPortNum <= 0 {
		webhookPortNum = 9443
	}
	healthPortNum := op.HealthPort
	if healthPortNum <= 0 {
		healthPortNum = 8081
	}
	portWebhook := intstr.FromInt32(webhookPortNum)
	portHealth := intstr.FromInt32(healthPortNum)
	port53 := intstr.FromInt32(53)
	port443 := intstr.FromInt32(443)
	port6443 := intstr.FromInt32(6443)

	var ingressPorts []networkingv1.NetworkPolicyPort
	if includeWebhook {
		ingressPorts = append(ingressPorts, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &portWebhook})
	}
	ingressPorts = append(ingressPorts, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &portHealth})
	if proxyHealthPort > 0 {
		portProxyHealth := intstr.FromInt32(proxyHealthPort)
		ingressPorts = append(ingressPorts, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &portProxyHealth})
	}

	return &networkingv1.NetworkPolicy{
		TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      config.SystemNetworkPolicyName,
			Namespace: nsName,
			Labels:    mergeMaps(extraLabels, nil),
		},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{
					"app.kubernetes.io/name":     op.DeploymentName,
					"app.kubernetes.io/instance": instance,
				},
			},
			PolicyTypes: []networkingv1.PolicyType{
				networkingv1.PolicyTypeIngress,
				networkingv1.PolicyTypeEgress,
			},
			Ingress: []networkingv1.NetworkPolicyIngressRule{
				{
					Ports: ingressPorts,
				},
			},
			Egress: []networkingv1.NetworkPolicyEgressRule{
				{
					Ports: []networkingv1.NetworkPolicyPort{
						{Protocol: &udp, Port: &port53},
						{Protocol: &tcp, Port: &port53},
					},
				},
				{
					Ports: []networkingv1.NetworkPolicyPort{
						{Protocol: &tcp, Port: &port443},
						{Protocol: &tcp, Port: &port6443},
					},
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

func hardenValidatingWebhook(
	src *admissionregistrationv1.ValidatingWebhookConfiguration,
	name, svcNS, svcName string,
	caBundle []byte,
	caInjectAnnotation string,
	labels map[string]string,
	nsSelector, objSelector *metav1.LabelSelector,
) *admissionregistrationv1.ValidatingWebhookConfiguration {
	vwc := src.DeepCopy()
	vwc.TypeMeta = metav1.TypeMeta{APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingWebhookConfiguration"}
	vwc.Name = name
	vwc.Labels = mergeMaps(vwc.Labels, labels)
	var bundleBytes []byte
	if caInjectAnnotation != "" {
		vwc.Annotations = mergeMaps(vwc.Annotations, map[string]string{
			config.AnnotationCertManagerInjectCA: caInjectAnnotation,
		})
	} else {
		bundleBytes = append([]byte(nil), caBundle...)
	}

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
			CABundle: bundleBytes,
			Service: &admissionregistrationv1.ServiceReference{
				Namespace: svcNS,
				Name:      svcName,
				Path:      svcPath,
				Port:      &port,
			},
		}
		wh.NamespaceSelector = nsSelector.DeepCopy()
		if objSelector != nil {
			wh.ObjectSelector = objSelector.DeepCopy()
		} else {
			wh.ObjectSelector = nil
		}
		wh.FailurePolicy = &failPolicy
		wh.TimeoutSeconds = &timeout
		wh.SideEffects = &sideEffects
		wh.MatchPolicy = &matchPolicy
		wh.AdmissionReviewVersions = []string{"v1"}
	}
	return vwc
}

func hardenMutatingWebhook(
	src *admissionregistrationv1.MutatingWebhookConfiguration,
	name, svcNS, svcName string,
	caBundle []byte,
	caInjectAnnotation string,
	labels map[string]string,
	nsSelector, objSelector *metav1.LabelSelector,
) *admissionregistrationv1.MutatingWebhookConfiguration {
	mwc := src.DeepCopy()
	mwc.TypeMeta = metav1.TypeMeta{APIVersion: "admissionregistration.k8s.io/v1", Kind: "MutatingWebhookConfiguration"}
	mwc.Name = name
	mwc.Labels = mergeMaps(mwc.Labels, labels)
	var bundleBytes []byte
	if caInjectAnnotation != "" {
		mwc.Annotations = mergeMaps(mwc.Annotations, map[string]string{
			config.AnnotationCertManagerInjectCA: caInjectAnnotation,
		})
	} else {
		bundleBytes = append([]byte(nil), caBundle...)
	}

	failPolicy := admissionregistrationv1.Fail
	sideEffects := admissionregistrationv1.SideEffectClassNone
	matchPolicy := admissionregistrationv1.Exact
	timeout := int32(5)
	port := int32(443)

	for i := range mwc.Webhooks {
		wh := &mwc.Webhooks[i]
		var svcPath *string
		if wh.ClientConfig.Service != nil {
			svcPath = wh.ClientConfig.Service.Path
		}
		wh.ClientConfig = admissionregistrationv1.WebhookClientConfig{
			CABundle: bundleBytes,
			Service: &admissionregistrationv1.ServiceReference{
				Namespace: svcNS,
				Name:      svcName,
				Path:      svcPath,
				Port:      &port,
			},
		}
		wh.NamespaceSelector = nsSelector.DeepCopy()
		if objSelector != nil {
			wh.ObjectSelector = objSelector.DeepCopy()
		} else {
			wh.ObjectSelector = nil
		}
		wh.FailurePolicy = &failPolicy
		wh.TimeoutSeconds = &timeout
		wh.SideEffects = &sideEffects
		wh.MatchPolicy = &matchPolicy
		wh.AdmissionReviewVersions = []string{"v1"}
	}
	return mwc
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
