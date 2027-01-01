package manifest

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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
	GroupMap           config.GroupMap
	SystemNamespace    *corev1.Namespace
	TenantNamespaces   []*corev1.Namespace
	NamespacePrefix    string
	SystemNSName       string
	TenantNSNames      []string
	PlatformNamespace  string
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
	PreviewID                 string
	Mode                      config.SliceMode
	RewriteStrategy           config.RewriteStrategy
	OutputDir                 string
	ManifestDir               string
	Target                    *config.TargetConfig
	Image                     string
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

	manifestRoot := strings.TrimSpace(opts.ManifestDir)
	if manifestRoot == "" {
		manifestRoot = opts.OutputDir
	}
	art, err := loadArtifacts(ctx, manifestRoot, opts.Target)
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

	gm := opts.Target.GroupMap(opts.PreviewID, mode)
	targetGroup := gm.TargetGroupFor(opts.Target.BaseGroup)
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
	if mode == config.ModeGroup && opts.RewriteStrategy == config.RewriteStrategyManifestOnly {
		rewriteLoadedArtifacts(art, gm)
	}
	hasConversion := false
	if mode == config.ModeGroup {
		for _, crd := range art.CRDs {
			if crd.Spec.Conversion != nil && crd.Spec.Conversion.Strategy == apiextensionsv1.WebhookConverter {
				hasConversion = true
				break
			}
			baseGrp := crd.Spec.Group
			if orig, ok := gm.BaseGroupFor(baseGrp); ok {
				baseGrp = orig
			}
			cfg, ok := opts.Target.FindCRDByGroupAndPlural(baseGrp, crd.Spec.Names.Plural)
			if !ok {
				cfg, ok = opts.Target.FindCRD(crd.Spec.Names.Plural)
			}
			if ok && cfg.Conversion && len(crd.Spec.Versions) > 1 {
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
			proxyGroup = gm.BaseGroupsCSV()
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
			baseGrp := crdCopy.Spec.Group
			if orig, ok := gm.BaseGroupFor(baseGrp); ok {
				baseGrp = orig
			}
			var crdCfg *config.CRDConfig
			if cfg, ok := opts.Target.FindCRDByGroupAndPlural(baseGrp, crdCopy.Spec.Names.Plural); ok {
				crdCfg = &cfg
			} else if cfg, ok := opts.Target.FindCRD(crdCopy.Spec.Names.Plural); ok {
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

	dep := normalizeOperatorDeployment(art.Deployment, DeploymentNormalizeOptions{
		Operator:        op,
		Namespace:       systemNSName,
		HandlerID:       opts.PreviewID,
		PreviewID:       opts.PreviewID,
		Mode:            string(mode),
		BaseGroup:       opts.Target.BaseGroup,
		TargetGroup:     targetGroup,
		GroupMap:        gm,
		ManagedPrefix:   prefix,
		ShardMode:       mode == config.ModeShard,
		NeedsWebhookTLS: needsWebhookTLS,
		Image:           opts.Image,
		ExtraLabels:     memberLabels,
		TLSCertPEM:      tlsCertPEM,
		CertIssuerAnno:  certIssuerAnno,
		Proxy:           proxyOpts,
	})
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
	sampleRoot := strings.TrimSpace(opts.ManifestDir)
	if sampleRoot == "" {
		sampleRoot = opts.OutputDir
	}
	if sampleRoot != "" {
		var err error
		samples, err = loadSamples(filepath.Join(sampleRoot, opts.Target.SamplesDir()), tenantNSNames[0])
		if err != nil {
			return nil, err
		}
		if mode == config.ModeGroup && opts.RewriteStrategy == config.RewriteStrategyManifestOnly {
			rewriteSampleCRs(samples, gm)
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
		GroupMap:           gm,
		SystemNamespace:    systemNS,
		TenantNamespaces:   tenantNSObjs,
		NamespacePrefix:    prefix,
		SystemNSName:       systemNSName,
		TenantNSNames:      tenantNSNames,
		PlatformNamespace:  platNS,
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

