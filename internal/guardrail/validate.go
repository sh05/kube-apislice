package guardrail

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/manifest"
)

var alwaysForbiddenRBACGroups = map[string]bool{
	"admissionregistration.k8s.io": true,
	"rbac.authorization.k8s.io":    true,
	"certificates.k8s.io":          true,
	"apiregistration.k8s.io":       true,
	"authentication.k8s.io":        true,
	"authorization.k8s.io":         true,
	"flowcontrol.apiserver.k8s.io": true,
	"*":                            true,
}

var readOnlyEligibleRBACGroups = map[string]bool{
	"apiextensions.k8s.io": true,
	"storage.k8s.io":       true,
	"scheduling.k8s.io":    true,
	"node.k8s.io":          true,
}

type rbacAccess int

const (
	accessNone rbacAccess = iota
	accessReadOnly
	accessReadWrite
)

func isAlwaysForbiddenResource(apiGroup, resource string) bool {
	r := strings.ToLower(strings.TrimSpace(resource))
	if r == "*" || strings.Contains(r, "*") || r == "secrets" || strings.HasPrefix(r, "secrets/") {
		return true
	}
	for _, suffix := range []string{"/token", "/exec", "/attach", "/portforward", "/proxy", "/finalize"} {
		if strings.HasSuffix(r, suffix) {
			return true
		}
	}
	if apiGroup == "" {
		switch r {
		case "serviceaccounts", "nodes/status":
			return true
		}
	}
	return false
}

func isReadOnlyEligibleCoreResource(apiGroup, resource string) bool {
	if apiGroup != "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(resource)) {
	case "nodes", "persistentvolumes":
		return true
	default:
		return false
	}
}

func isReadOnlyVerbs(verbs []string) bool {
	if len(verbs) == 0 {
		return false
	}
	for _, v := range verbs {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "get", "list", "watch":
		default:
			return false
		}
	}
	return true
}

// ValidationError collects all guardrail violations found in an apislice bundle.
type ValidationError struct {
	Violations []string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("apislice bundle failed %d guardrail check(s):\n- %s",
		len(e.Violations), strings.Join(e.Violations, "\n- "))
}

// ExpectedCRD describes one expected (baseGroup, targetGroup, plural) CRD mapping.
type ExpectedCRD struct {
	BaseGroup   string
	TargetGroup string
	Plural      string
}

// ExpectedCRDsFromTarget builds ExpectedCRD entries from target and gm.
func ExpectedCRDsFromTarget(target *config.TargetConfig, gm config.GroupMap) []ExpectedCRD {
	if target == nil {
		return nil
	}
	out := make([]ExpectedCRD, 0, len(target.CRDs))
	for _, c := range target.CRDs {
		bg := c.EffectiveGroup(target.BaseGroup)
		out = append(out, ExpectedCRD{
			BaseGroup:   bg,
			TargetGroup: gm.TargetGroupFor(bg),
			Plural:      c.Plural,
		})
	}
	return out
}

// ValidateOptions specifies expected invariants for ValidateBundle.
type ValidateOptions struct {
	BaseGroup             string
	TargetGroup           string
	GroupMap              config.GroupMap
	PreviewID             string
	Plurals               []string
	ExpectedCRDs          []ExpectedCRD
	Mode                  config.SliceMode
	ServiceAccountName    string
	DeploymentName        string
	WebhookServiceName    string
	WebhookTLSSecretName  string
	CertManagerEnabled    bool
	EnforcePSARestricted  bool
	NetworkPolicyEnabled  bool
	APIProxyEnabled       bool
	ExtraAllowedResources []config.AllowedResourceRule
}

func effectiveGroupMap(opts ValidateOptions, mode config.SliceMode) config.GroupMap {
	if opts.GroupMap.Len() > 0 {
		return opts.GroupMap
	}
	tg := opts.TargetGroup
	if mode == config.ModeShard {
		tg = opts.BaseGroup
	}
	return config.NewGroupMapFromPairs([]config.GroupPair{{BaseGroup: opts.BaseGroup, TargetGroup: tg}})
}

func effectiveExpectedCRDs(opts ValidateOptions, mode config.SliceMode, gm config.GroupMap) []ExpectedCRD {
	if len(opts.ExpectedCRDs) > 0 {
		return opts.ExpectedCRDs
	}
	tg := gm.TargetGroupFor(opts.BaseGroup)
	if mode == config.ModeShard {
		tg = opts.BaseGroup
	}
	out := make([]ExpectedCRD, 0, len(opts.Plurals))
	for _, p := range opts.Plurals {
		out = append(out, ExpectedCRD{
			BaseGroup:   opts.BaseGroup,
			TargetGroup: tg,
			Plural:      p,
		})
	}
	return out
}

// ValidateBundle enforces platform-managed cluster-scoped guardrails for multi-tenant apislice bundles:
// - System and tenant namespace naming + ApplySet ownership labels
// - Group mode: CRD group isolation, conversion webhook confinement, baseGroup forbidden in RBAC/webhooks
// - Shard mode: zero CRDs owned, targetGroup == baseGroup, strict objectSelector + namespaceSelector isolation
// - ClusterRole strict allowlist (forbids CRD/webhook/RBAC/secrets/wildcards)
// - ServiceAccount, Service, and Deployment Pod Security restricted hardening
func ValidateBundle(bundle *manifest.Bundle, opts ValidateOptions) error {
	var violations []string
	add := func(format string, args ...any) {
		violations = append(violations, fmt.Sprintf(format, args...))
	}

	if bundle == nil {
		return &ValidationError{Violations: []string{"bundle is nil"}}
	}
	mode := opts.Mode
	if mode == "" || mode == config.ModeAuto {
		mode = bundle.Mode
	}
	if mode == "" || mode == config.ModeAuto {
		mode = config.ModeGroup
	}
	if mode != config.ModeGroup && mode != config.ModeShard {
		add("unsupported mode %q", mode)
	}

	if mode == config.ModeGroup {
		if bundle.TargetGroup == opts.BaseGroup || bundle.TargetGroup != opts.TargetGroup {
			add("bundle target group %q must equal %q and never %q", bundle.TargetGroup, opts.TargetGroup, opts.BaseGroup)
		}
	} else {
		if bundle.TargetGroup != opts.BaseGroup || opts.TargetGroup != opts.BaseGroup {
			add("shard mode bundle target group %q must equal base group %q", bundle.TargetGroup, opts.BaseGroup)
		}
	}

	if bundle.ApplySetID == "" {
		add("bundle ApplySetID must not be empty")
	}

	systemNS := config.SystemNamespace(opts.PreviewID)
	prefix := config.NamespacePrefix(opts.PreviewID)
	opSA := opts.ServiceAccountName
	if opSA == "" {
		opSA = config.OperatorServiceAccountName
	}
	opDep := opts.DeploymentName
	if opDep == "" {
		opDep = config.OperatorDeploymentName
	}
	webhookSvc := opts.WebhookServiceName
	if webhookSvc == "" {
		webhookSvc = config.WebhookServiceName
	}
	tlsSecretName := opts.WebhookTLSSecretName
	if tlsSecretName == "" {
		tlsSecretName = config.WebhookTLSSecretName
	}

	gm := effectiveGroupMap(opts, mode)
	expectedCRDs := effectiveExpectedCRDs(opts, mode, gm)

	validateNamespaces(bundle, opts.PreviewID, systemNS, prefix, opts.EnforcePSARestricted, add)
	validateTLS(bundle, opts, systemNS, webhookSvc, tlsSecretName, add)
	validateCRDs(bundle.CRDs, opts, gm, expectedCRDs, mode, systemNS, webhookSvc, tlsSecretName, add)
	validateRBAC(bundle.ClusterRole, bundle.ClusterRoleBinding, opts, gm, expectedCRDs, mode, systemNS, add)
	validateWorkloadResources(bundle, opts, gm, systemNS, opSA, opDep, webhookSvc, tlsSecretName, add)
	if bundle.ValidatingWebhook != nil {
		validateValidatingWebhook(bundle.ValidatingWebhook, opts, gm, mode, systemNS, webhookSvc, tlsSecretName, add)
	}
	if bundle.MutatingWebhook != nil {
		validateMutatingWebhook(bundle.MutatingWebhook, opts, gm, mode, systemNS, webhookSvc, tlsSecretName, add)
	}

	if len(violations) > 0 {
		return &ValidationError{Violations: violations}
	}
	return nil
}

func bundleNeedsWebhookTLS(bundle *manifest.Bundle) bool {
	if bundle == nil {
		return false
	}
	if bundle.ValidatingWebhook != nil || bundle.MutatingWebhook != nil {
		return true
	}
	for _, crd := range bundle.CRDs {
		if crd != nil && crd.Spec.Conversion != nil && crd.Spec.Conversion.Strategy == apiextensionsv1.WebhookConverter {
			return true
		}
	}
	return false
}

func validateWorkloadResources(
	bundle *manifest.Bundle,
	opts ValidateOptions,
	gm config.GroupMap,
	systemNS, opSA, opDep, webhookSvc, tlsSecretName string,
	add func(string, ...any),
) {
	if bundle.ServiceAccount == nil {
		add("ServiceAccount is missing")
	} else {
		sa := bundle.ServiceAccount
		if sa.Namespace != systemNS {
			add("ServiceAccount/%s namespace %q must equal %q", sa.Name, sa.Namespace, systemNS)
		}
		if sa.Name != opSA {
			add("ServiceAccount name %q must equal %q", sa.Name, opSA)
		}
		if sa.Labels[config.LabelPreviewID] != opts.PreviewID {
			add("ServiceAccount/%s missing label %s=%q", sa.Name, config.LabelPreviewID, opts.PreviewID)
		}
		if sa.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
			add("ServiceAccount/%s missing label %s=%q", sa.Name, applyset.LabelPartOf, bundle.ApplySetID)
		}
	}

	if bundle.Service == nil {
		if bundleNeedsWebhookTLS(bundle) {
			add("Service is missing")
		}
	} else {
		svc := bundle.Service
		if svc.Namespace != systemNS {
			add("Service/%s namespace %q must equal %q", svc.Name, svc.Namespace, systemNS)
		}
		if svc.Name != webhookSvc {
			add("Service name %q must equal %q", svc.Name, webhookSvc)
		}
		if svc.Labels[config.LabelPreviewID] != opts.PreviewID {
			add("Service/%s missing label %s=%q", svc.Name, config.LabelPreviewID, opts.PreviewID)
		}
		if svc.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
			add("Service/%s missing label %s=%q", svc.Name, applyset.LabelPartOf, bundle.ApplySetID)
		}
	}

	if bundle.Deployment == nil {
		add("Deployment is missing")
		return
	}
	dep := bundle.Deployment
	owner := "Deployment/" + dep.Name
	if dep.Namespace != systemNS {
		add("%s namespace %q must equal %q", owner, dep.Namespace, systemNS)
	}
	if dep.Name != opDep {
		add("Deployment name %q must equal %q", dep.Name, opDep)
	}
	if dep.Labels[config.LabelPreviewID] != opts.PreviewID {
		add("%s missing label %s=%q", owner, config.LabelPreviewID, opts.PreviewID)
	}
	if dep.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
		add("%s missing label %s=%q", owner, applyset.LabelPartOf, bundle.ApplySetID)
	}

	podSpec := dep.Spec.Template.Spec
	if podSpec.ServiceAccountName != opSA {
		add("%s pod spec serviceAccountName %q must equal %q", owner, podSpec.ServiceAccountName, opSA)
	}
	if podSpec.HostNetwork {
		add("%s pod spec hostNetwork is forbidden", owner)
	}
	if podSpec.HostPID {
		add("%s pod spec hostPID is forbidden", owner)
	}
	if podSpec.HostIPC {
		add("%s pod spec hostIPC is forbidden", owner)
	}
	if podSpec.ShareProcessNamespace != nil && *podSpec.ShareProcessNamespace {
		add("%s pod spec shareProcessNamespace is forbidden", owner)
	}
	if strings.TrimSpace(podSpec.NodeName) != "" {
		add("%s pod spec nodeName %q is forbidden", owner, podSpec.NodeName)
	}
	if strings.TrimSpace(podSpec.PriorityClassName) != "" {
		add("%s pod spec priorityClassName %q is forbidden", owner, podSpec.PriorityClassName)
	}
	if opts.APIProxyEnabled {
		if bundle.ProxyTLSSecret == nil {
			add("ProxyTLSSecret is missing when APIProxyEnabled is true")
		} else {
			ps := bundle.ProxyTLSSecret
			if ps.Namespace != systemNS {
				add("ProxyTLSSecret/%s namespace %q must equal %q", ps.Name, ps.Namespace, systemNS)
			}
			if ps.Name != config.ProxyTLSSecretName {
				add("ProxyTLSSecret name %q must equal %q", ps.Name, config.ProxyTLSSecretName)
			}
			if ps.Labels[config.LabelPreviewID] != opts.PreviewID {
				add("ProxyTLSSecret/%s missing label %s=%q", ps.Name, config.LabelPreviewID, opts.PreviewID)
			}
			if ps.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
				add("ProxyTLSSecret/%s missing label %s=%q", ps.Name, applyset.LabelPartOf, bundle.ApplySetID)
			}
			if len(ps.Data["tls.crt"]) == 0 || len(ps.Data["tls.key"]) == 0 {
				add("ProxyTLSSecret/%s must contain non-empty tls.crt and tls.key", ps.Name)
			}
		}
		if bundle.ProxyCAConfigMap == nil {
			add("ProxyCAConfigMap is missing when APIProxyEnabled is true")
		} else {
			pc := bundle.ProxyCAConfigMap
			if pc.Namespace != systemNS {
				add("ProxyCAConfigMap/%s namespace %q must equal %q", pc.Name, pc.Namespace, systemNS)
			}
			if pc.Name != config.ProxyCAConfigMapName {
				add("ProxyCAConfigMap name %q must equal %q", pc.Name, config.ProxyCAConfigMapName)
			}
			if pc.Labels[config.LabelPreviewID] != opts.PreviewID {
				add("ProxyCAConfigMap/%s missing label %s=%q", pc.Name, config.LabelPreviewID, opts.PreviewID)
			}
			if pc.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
				add("ProxyCAConfigMap/%s missing label %s=%q", pc.Name, applyset.LabelPartOf, bundle.ApplySetID)
			}
			if !hasValidPEMCert(pc.Data["ca.crt"]) {
				add("ProxyCAConfigMap/%s data[ca.crt] must contain a valid PEM certificate", pc.Name)
			}
		}
		if podSpec.AutomountServiceAccountToken == nil || *podSpec.AutomountServiceAccountToken {
			add("%s pod spec automountServiceAccountToken must be false when APIProxyEnabled is true", owner)
		}
		var proxyListenPort string
		if len(podSpec.InitContainers) != 1 {
			add("%s pod spec must define exactly 1 native sidecar initContainer (%s) when APIProxyEnabled is true (got %d)", owner, config.ProxySidecarName, len(podSpec.InitContainers))
		} else {
			ic := podSpec.InitContainers[0]
			if ic.Name != config.ProxySidecarName {
				add("%s initContainers[0] name %q must equal %q", owner, ic.Name, config.ProxySidecarName)
			}
			if ic.RestartPolicy == nil || *ic.RestartPolicy != corev1.ContainerRestartPolicyAlways {
				add("%s initContainer %q must set restartPolicy=Always", owner, ic.Name)
			}
			if len(ic.Command) > 0 {
				add("%s initContainer %q command override is forbidden (got %v)", owner, ic.Name, ic.Command)
			}
			if len(ic.Args) == 0 || ic.Args[0] != "apiproxy" {
				add("%s initContainer %q args[0] must be \"apiproxy\" (got %v)", owner, ic.Name, ic.Args)
			} else {
				proxyListenPort = validateProxySidecarArgs(owner+" initContainer "+ic.Name, ic.Args, opts, gm, bundle.Mode, add)
			}
			validateContainerSecurityContext(owner+" initContainer", ic, add)
			validateContainerHardening(owner+" initContainer", ic, add)
		}
		if len(podSpec.Containers) == 1 && proxyListenPort != "" {
			gotHost, hasHost := envValue(podSpec.Containers[0].Env, "KUBERNETES_SERVICE_HOST")
			gotPort, hasPort := envValue(podSpec.Containers[0].Env, "KUBERNETES_SERVICE_PORT")
			if !hasHost || gotHost != "127.0.0.1" {
				add("%s container %q env KUBERNETES_SERVICE_HOST must equal \"127.0.0.1\" when APIProxyEnabled is true (got %q)", owner, podSpec.Containers[0].Name, gotHost)
			}
			if !hasPort || gotPort != proxyListenPort {
				add("%s container %q env KUBERNETES_SERVICE_PORT must equal %q when APIProxyEnabled is true (got %q)", owner, podSpec.Containers[0].Name, proxyListenPort, gotPort)
			}
		}
	} else {
		if bundle.ProxyTLSSecret != nil {
			add("unexpected ProxyTLSSecret when APIProxyEnabled is false")
		}
		if bundle.ProxyCAConfigMap != nil {
			add("unexpected ProxyCAConfigMap when APIProxyEnabled is false")
		}
		if len(podSpec.InitContainers) > 0 {
			add("%s pod spec initContainers are forbidden (found %d)", owner, len(podSpec.InitContainers))
		}
	}
	if len(podSpec.EphemeralContainers) > 0 {
		add("%s pod spec ephemeralContainers are forbidden (found %d)", owner, len(podSpec.EphemeralContainers))
	}
	if podSpec.SecurityContext == nil {
		add("%s pod spec securityContext is required", owner)
	} else {
		if podSpec.SecurityContext.RunAsNonRoot == nil || !*podSpec.SecurityContext.RunAsNonRoot {
			add("%s pod spec securityContext.runAsNonRoot must be true", owner)
		}
		if podSpec.SecurityContext.SeccompProfile == nil || podSpec.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
			add("%s pod spec securityContext.seccompProfile.type must be RuntimeDefault", owner)
		}
	}

	if len(podSpec.Containers) != 1 {
		add("%s pod spec must define exactly 1 container (got %d)", owner, len(podSpec.Containers))
	} else {
		validateContainerSecurityContext(owner+" container", podSpec.Containers[0], add)
		validateContainerHardening(owner+" container", podSpec.Containers[0], add)
	}

	for i, v := range podSpec.Volumes {
		switch {
		case v.HostPath != nil:
			add("%s volumes[%d] (%s): hostPath is forbidden", owner, i, v.Name)
		case v.Secret != nil:
			if v.Secret.SecretName != tlsSecretName &&
				(!opts.APIProxyEnabled || v.Secret.SecretName != config.ProxyTLSSecretName) {
				add("%s volumes[%d] (%s): secret volume %q is forbidden (only %q is allowed)", owner, i, v.Name, v.Secret.SecretName, tlsSecretName)
			}
		case v.ConfigMap != nil, v.EmptyDir != nil, v.DownwardAPI != nil:
			// Allowed volume sources.
		case v.Projected != nil:
			for j, src := range v.Projected.Sources {
				if src.Secret != nil {
					add("%s volumes[%d].sources[%d] (%s): secret projection in projected volume is forbidden", owner, i, j, v.Name)
				}
			}
		default:
			add("%s volumes[%d] (%s): unsupported volume source (only Secret, ConfigMap, EmptyDir, DownwardAPI, and Projected are allowed)", owner, i, v.Name)
		}
	}

	if opts.NetworkPolicyEnabled && bundle.NetworkPolicy == nil {
		add("NetworkPolicy is missing")
	} else if bundle.NetworkPolicy != nil {
		np := bundle.NetworkPolicy
		if np.Namespace != systemNS {
			add("NetworkPolicy/%s namespace %q must equal %q", np.Name, np.Namespace, systemNS)
		}
		if np.Name != config.SystemNetworkPolicyName {
			add("NetworkPolicy name %q must equal %q", np.Name, config.SystemNetworkPolicyName)
		}
		if np.Labels[config.LabelPreviewID] != opts.PreviewID {
			add("NetworkPolicy/%s missing label %s=%q", np.Name, config.LabelPreviewID, opts.PreviewID)
		}
		if np.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
			add("NetworkPolicy/%s missing label %s=%q", np.Name, applyset.LabelPartOf, bundle.ApplySetID)
		}
		if np.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"] != opDep {
			add("NetworkPolicy/%s spec.podSelector.matchLabels[app.kubernetes.io/name] %q must equal %q", np.Name, np.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"], opDep)
		}
		if !slices.Contains(np.Spec.PolicyTypes, networkingv1.PolicyTypeIngress) || !slices.Contains(np.Spec.PolicyTypes, networkingv1.PolicyTypeEgress) {
			add("NetworkPolicy/%s spec.policyTypes must include both Ingress and Egress (got %v)", np.Name, np.Spec.PolicyTypes)
		}
	}
}

func validateContainerSecurityContext(ownerPrefix string, c corev1.Container, add func(string, ...any)) {
	if c.SecurityContext == nil {
		add("%s %q securityContext is required", ownerPrefix, c.Name)
		return
	}
	sc := c.SecurityContext
	if sc.Privileged != nil && *sc.Privileged {
		add("%s %q privileged=true is forbidden", ownerPrefix, c.Name)
	}
	if sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot {
		add("%s %q securityContext.runAsNonRoot must be true", ownerPrefix, c.Name)
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		add("%s %q securityContext.allowPrivilegeEscalation must be false", ownerPrefix, c.Name)
	}
	if sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem {
		add("%s %q securityContext.readOnlyRootFilesystem must be true", ownerPrefix, c.Name)
	}
	if sc.Capabilities == nil || !slices.Contains(sc.Capabilities.Drop, corev1.Capability("ALL")) {
		add("%s %q securityContext.capabilities.drop must contain \"ALL\"", ownerPrefix, c.Name)
	}
	if sc.Capabilities != nil && len(sc.Capabilities.Add) > 0 {
		add("%s %q securityContext.capabilities.add is forbidden (got %v)", ownerPrefix, c.Name, sc.Capabilities.Add)
	}
}

func validateContainerHardening(ownerPrefix string, c corev1.Container, add func(string, ...any)) {
	for i, ef := range c.EnvFrom {
		if ef.SecretRef != nil {
			add("%s %q envFrom[%d].secretRef (%s) is forbidden", ownerPrefix, c.Name, i, ef.SecretRef.Name)
		}
	}
	for i, env := range c.Env {
		if env.ValueFrom != nil && env.ValueFrom.SecretKeyRef != nil {
			add("%s %q env[%d] (%s) valueFrom.secretKeyRef (%s) is forbidden", ownerPrefix, c.Name, i, env.Name, env.ValueFrom.SecretKeyRef.Name)
		}
	}
	for i, p := range c.Ports {
		if p.HostPort != 0 {
			add("%s %q ports[%d] hostPort=%d is forbidden", ownerPrefix, c.Name, i, p.HostPort)
		}
	}
}

func envValue(envs []corev1.EnvVar, name string) (string, bool) {
	for _, e := range envs {
		if e.Name == name {
			return e.Value, e.ValueFrom == nil
		}
	}
	return "", false
}

func hasValidPEMCert(raw string) bool {
	rest := []byte(strings.TrimSpace(raw))
	for len(rest) > 0 {
		block, next := pem.Decode(rest)
		if block == nil {
			return false
		}
		rest = next
		if block.Type == "CERTIFICATE" {
			if _, err := x509.ParseCertificate(block.Bytes); err == nil {
				return true
			}
		}
	}
	return false
}

func validateProxySidecarArgs(owner string, args []string, opts ValidateOptions, gm config.GroupMap, bundleMode config.SliceMode, add func(string, ...any)) string {
	effectiveMode := opts.Mode
	if effectiveMode == "" || effectiveMode == config.ModeAuto {
		effectiveMode = bundleMode
	}
	if effectiveMode == "" || effectiveMode == config.ModeAuto {
		effectiveMode = config.ModeGroup
	}
	var listenAddr, gotMode, gotPreviewID, gotGroup string
	for i := 1; i < len(args); i++ {
		a := args[i]
		parseFlag := func(flag string) (string, bool) {
			if strings.HasPrefix(a, flag+"=") {
				return strings.TrimPrefix(a, flag+"="), true
			}
			if a == flag && i+1 < len(args) {
				i++
				return args[i], true
			}
			return "", false
		}
		if v, ok := parseFlag("--listen"); ok {
			listenAddr = v
		} else if v, ok := parseFlag("--mode"); ok {
			gotMode = v
		} else if v, ok := parseFlag("--preview-id"); ok {
			gotPreviewID = v
		} else if v, ok := parseFlag("--group"); ok {
			gotGroup = v
		}
	}
	var listenPort string
	host, portStr, splitErr := net.SplitHostPort(listenAddr)
	if splitErr != nil || host != "127.0.0.1" {
		add("%s --listen must bind strictly to 127.0.0.1:<port> (got %q)", owner, listenAddr)
	} else if port, err := strconv.Atoi(portStr); err != nil || port < 1024 || port > 65534 {
		add("%s --listen port must be within 1024..65534 (got %q)", owner, portStr)
	} else {
		listenPort = portStr
	}
	if gotMode != string(effectiveMode) {
		add("%s --mode must equal %q (got %q)", owner, effectiveMode, gotMode)
	}
	if effectiveMode == config.ModeShard {
		if gotPreviewID != opts.PreviewID {
			add("%s --preview-id must equal %q in shard mode (got %q)", owner, opts.PreviewID, gotPreviewID)
		}
		wantGroups := gm.BaseGroupsCSV()
		if gotGroup != wantGroups {
			add("%s --group must equal %q in shard mode (got %q)", owner, wantGroups, gotGroup)
		}
	}
	return listenPort
}

func validateTLS(bundle *manifest.Bundle, opts ValidateOptions, systemNS, webhookSvc, tlsSecretName string, add func(string, ...any)) {
	needsTLS := bundleNeedsWebhookTLS(bundle)
	if !opts.CertManagerEnabled {
		if bundle.Certificate != nil {
			add("unexpected cert-manager Certificate when cert-manager mode is disabled")
		}
		return
	}
	if bundle.Secret != nil {
		add("cert-manager mode must not include static TLS Secret")
	}
	if bundle.Certificate == nil {
		if needsTLS {
			add("cert-manager Certificate is missing")
		}
		return
	}
	cert := bundle.Certificate
	if cert.GetAPIVersion() != "cert-manager.io/v1" || cert.GetKind() != "Certificate" {
		add("Certificate must be cert-manager.io/v1 Certificate (got %s %s)", cert.GetAPIVersion(), cert.GetKind())
	}
	if cert.GetNamespace() != systemNS {
		add("Certificate namespace %q must equal %q", cert.GetNamespace(), systemNS)
	}
	if cert.GetName() != tlsSecretName {
		add("Certificate name %q must equal %q", cert.GetName(), tlsSecretName)
	}
	labels := cert.GetLabels()
	if labels[config.LabelPreviewID] != opts.PreviewID {
		add("Certificate/%s missing label %s=%q", cert.GetName(), config.LabelPreviewID, opts.PreviewID)
	}
	if labels[applyset.LabelPartOf] != bundle.ApplySetID {
		add("Certificate/%s missing label %s=%q", cert.GetName(), applyset.LabelPartOf, bundle.ApplySetID)
	}
	secretName, _, _ := unstructured.NestedString(cert.Object, "spec", "secretName")
	if secretName != tlsSecretName {
		add("Certificate/%s spec.secretName %q must equal %q", cert.GetName(), secretName, tlsSecretName)
	}
	wantDNS := []string{
		fmt.Sprintf("%s.%s.svc", webhookSvc, systemNS),
		fmt.Sprintf("%s.%s.svc.cluster.local", webhookSvc, systemNS),
	}
	gotDNS, found, err := unstructured.NestedStringSlice(cert.Object, "spec", "dnsNames")
	if err != nil || !found || len(gotDNS) != len(wantDNS) || gotDNS[0] != wantDNS[0] || gotDNS[1] != wantDNS[1] {
		add("Certificate/%s spec.dnsNames must strictly equal %v (got %v)", cert.GetName(), wantDNS, gotDNS)
	}
	issuerName, _, _ := unstructured.NestedString(cert.Object, "spec", "issuerRef", "name")
	issuerKind, _, _ := unstructured.NestedString(cert.Object, "spec", "issuerRef", "kind")
	if strings.TrimSpace(issuerName) == "" {
		add("Certificate/%s spec.issuerRef.name must not be empty", cert.GetName())
	}
	if issuerKind != "ClusterIssuer" {
		add("Certificate/%s spec.issuerRef.kind %q must be ClusterIssuer", cert.GetName(), issuerKind)
	}
}

func validateNamespaces(bundle *manifest.Bundle, previewID, systemNS, prefix string, enforcePSA bool, add func(string, ...any)) {
	if bundle.SystemNamespace == nil {
		add("SystemNamespace is missing")
	} else {
		if bundle.SystemNamespace.Name != systemNS {
			add("SystemNamespace name %q must equal %q", bundle.SystemNamespace.Name, systemNS)
		}
		if bundle.SystemNamespace.Labels[config.LabelPreviewID] != previewID {
			add("SystemNamespace/%s missing label %s=%q", bundle.SystemNamespace.Name, config.LabelPreviewID, previewID)
		}
		if bundle.SystemNamespace.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
			add("SystemNamespace/%s missing label %s=%q", bundle.SystemNamespace.Name, applyset.LabelPartOf, bundle.ApplySetID)
		}
		if enforcePSA && bundle.SystemNamespace.Labels[config.LabelPSAEnforce] != "restricted" {
			add("SystemNamespace/%s missing label %s=restricted", bundle.SystemNamespace.Name, config.LabelPSAEnforce)
		}
	}
	if len(bundle.TenantNamespaces) == 0 {
		add("at least one TenantNamespace is required")
	}
	for _, ns := range bundle.TenantNamespaces {
		if !strings.HasPrefix(ns.Name, prefix) {
			add("TenantNamespace/%s must start with prefix %q", ns.Name, prefix)
		}
		if ns.Name == systemNS {
			add("TenantNamespace/%s must not collide with system namespace %q", ns.Name, systemNS)
		}
		if ns.Labels[config.LabelPreviewID] != previewID {
			add("TenantNamespace/%s missing label %s=%q", ns.Name, config.LabelPreviewID, previewID)
		}
		if ns.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
			add("TenantNamespace/%s missing label %s=%q", ns.Name, applyset.LabelPartOf, bundle.ApplySetID)
		}
		if enforcePSA && ns.Labels[config.LabelPSAEnforce] != "restricted" {
			add("TenantNamespace/%s missing label %s=restricted", ns.Name, config.LabelPSAEnforce)
		}
	}
}

func validateCRDs(crds []*apiextensionsv1.CustomResourceDefinition, opts ValidateOptions, gm config.GroupMap, expectedCRDs []ExpectedCRD, mode config.SliceMode, systemNS, webhookSvc, tlsSecretName string, add func(string, ...any)) {
	if mode == config.ModeShard {
		if len(crds) > 0 {
			add("shard mode bundle must not include CRDs (found %d)", len(crds))
		}
		return
	}
	if len(crds) == 0 {
		add("CRD is missing")
		return
	}
	allowedGroupPlurals := map[string]bool{}
	for _, e := range expectedCRDs {
		allowedGroupPlurals[e.TargetGroup+"/"+e.Plural] = true
	}
	for _, crd := range crds {
		if crd == nil {
			add("CRD entry is nil")
			continue
		}
		if gm.HasBaseGroup(crd.Spec.Group) {
			add("CRD/%s spec.group must not be base group %q", crd.Name, crd.Spec.Group)
		}
		if !gm.HasTargetGroup(crd.Spec.Group) {
			add("CRD/%s spec.group %q must be one of %v", crd.Name, crd.Spec.Group, gm.TargetGroups())
		}
		plural := crd.Spec.Names.Plural
		if len(allowedGroupPlurals) > 0 && !allowedGroupPlurals[crd.Spec.Group+"/"+plural] {
			add("CRD/%s plural %q in group %q is not declared in target config", crd.Name, plural, crd.Spec.Group)
		}
		expectedName := config.PreviewCRDName(plural, crd.Spec.Group)
		if crd.Name != expectedName {
			add("CRD metadata.name %q must equal %q", crd.Name, expectedName)
		}
		storageCount := 0
		for _, v := range crd.Spec.Versions {
			if v.Storage {
				storageCount++
			}
		}
		if len(crd.Spec.Versions) > 0 && storageCount != 1 {
			add("CRD/%s must have exactly 1 storage version, got %d", crd.Name, storageCount)
		}
		validateCRDConversion(crd, opts, systemNS, webhookSvc, tlsSecretName, add)
	}
}

func validateCRDConversion(crd *apiextensionsv1.CustomResourceDefinition, opts ValidateOptions, systemNS, webhookSvc, tlsSecretName string, add func(string, ...any)) {
	if crd.Spec.Conversion == nil || crd.Spec.Conversion.Strategy != apiextensionsv1.WebhookConverter {
		return
	}
	wh := crd.Spec.Conversion.Webhook
	if wh == nil || wh.ClientConfig == nil {
		add("CRD/%s conversion webhook clientConfig must not be nil", crd.Name)
		return
	}
	if !slices.Contains(wh.ConversionReviewVersions, "v1") {
		add("CRD/%s conversion webhook conversionReviewVersions must contain \"v1\"", crd.Name)
	}
	if wh.ClientConfig.URL != nil && *wh.ClientConfig.URL != "" {
		add("CRD/%s conversion webhook external URL is forbidden (must use in-cluster Service in %q)", crd.Name, systemNS)
	}
	if wh.ClientConfig.Service == nil {
		add("CRD/%s conversion webhook must reference an in-cluster Service in namespace %q", crd.Name, systemNS)
	} else {
		svc := wh.ClientConfig.Service
		if svc.Namespace != systemNS {
			add("CRD/%s conversion webhook namespace %q must equal system namespace %q", crd.Name, svc.Namespace, systemNS)
		}
		if svc.Name != webhookSvc {
			add("CRD/%s conversion webhook service name %q must equal %q", crd.Name, svc.Name, webhookSvc)
		}
		if svc.Path == nil || !strings.HasPrefix(*svc.Path, "/") {
			add("CRD/%s conversion webhook service path must start with \"/\"", crd.Name)
		}
	}
	if opts.CertManagerEnabled {
		wantInject := systemNS + "/" + tlsSecretName
		if got := crd.Annotations[config.AnnotationCertManagerInjectCA]; got != wantInject {
			add("CRD/%s conversion webhook annotation %s=%q must equal %q", crd.Name, config.AnnotationCertManagerInjectCA, got, wantInject)
		}
	} else if len(wh.ClientConfig.CABundle) == 0 {
		add("CRD/%s conversion webhook clientConfig.caBundle must not be empty", crd.Name)
	}
}

func validateRBAC(
	cr *rbacv1.ClusterRole,
	crb *rbacv1.ClusterRoleBinding,
	opts ValidateOptions,
	gm config.GroupMap,
	expectedCRDs []ExpectedCRD,
	mode config.SliceMode,
	systemNS string,
	add func(string, ...any),
) {
	allowedResources := map[string]map[string]rbacAccess{
		"": {
			"namespaces":     accessReadWrite,
			"services":       accessReadWrite,
			"configmaps":     accessReadWrite,
			"resourcequotas": accessReadWrite,
			"events":         accessReadWrite,
		},
		"apps": {
			"deployments": accessReadWrite,
		},
		"coordination.k8s.io": {
			"leases": accessReadWrite,
		},
	}
	for _, e := range expectedCRDs {
		g := e.TargetGroup
		if mode == config.ModeShard {
			g = e.BaseGroup
		}
		if allowedResources[g] == nil {
			allowedResources[g] = map[string]rbacAccess{}
		}
		allowedResources[g][e.Plural] = accessReadWrite
		allowedResources[g][e.Plural+"/status"] = accessReadWrite
		allowedResources[g][e.Plural+"/finalizers"] = accessReadWrite
	}
	// Ensure every target group (or base group in shard mode) exists in the map even when expectedCRDs is empty.
	if mode == config.ModeShard {
		for _, bg := range gm.BaseGroups() {
			if allowedResources[bg] == nil {
				allowedResources[bg] = map[string]rbacAccess{}
			}
		}
	} else {
		for _, tg := range gm.TargetGroups() {
			if allowedResources[tg] == nil {
				allowedResources[tg] = map[string]rbacAccess{}
			}
		}
	}
	// Merge declared extra allowed resources while refusing always-forbidden groups/resources/wildcards.
	// Read-only-eligible cluster groups/resources are unlocked strictly for read-only (get/list/watch) grants.
	for _, extra := range opts.ExtraAllowedResources {
		if alwaysForbiddenRBACGroups[extra.APIGroup] || (mode == config.ModeGroup && gm.HasBaseGroup(extra.APIGroup)) {
			continue
		}
		if readOnlyEligibleRBACGroups[extra.APIGroup] && !extra.ReadOnly {
			continue
		}
		if allowedResources[extra.APIGroup] == nil {
			allowedResources[extra.APIGroup] = map[string]rbacAccess{}
		}
		for _, r := range extra.Resources {
			if isAlwaysForbiddenResource(extra.APIGroup, r) {
				continue
			}
			if isReadOnlyEligibleCoreResource(extra.APIGroup, r) && !extra.ReadOnly {
				continue
			}
			level := accessReadWrite
			if extra.ReadOnly || readOnlyEligibleRBACGroups[extra.APIGroup] || isReadOnlyEligibleCoreResource(extra.APIGroup, r) {
				level = accessReadOnly
			}
			if level > allowedResources[extra.APIGroup][r] {
				allowedResources[extra.APIGroup][r] = level
			}
		}
	}

	opSA := opts.ServiceAccountName
	if opSA == "" {
		opSA = config.OperatorServiceAccountName
	}
	expectedCRName := config.PreviewClusterRoleName(opts.PreviewID)

	if cr == nil {
		add("ClusterRole is missing")
	} else {
		if cr.Name != expectedCRName {
			add("ClusterRole name %q must equal %q", cr.Name, expectedCRName)
		}
		owner := "ClusterRole/" + cr.Name
		for i, rule := range cr.Rules {
			if len(rule.APIGroups) == 0 {
				add("%s rules[%d]: apiGroups must not be empty", owner, i)
			}
			for _, g := range rule.APIGroups {
				if alwaysForbiddenRBACGroups[g] {
					add("%s rules[%d]: forbidden apiGroup %q", owner, i, g)
					continue
				}
				if mode == config.ModeGroup && gm.HasBaseGroup(g) {
					add("%s rules[%d]: must not grant access to base apiGroup %q", owner, i, g)
					continue
				}
				allowedRes, ok := allowedResources[g]
				if !ok {
					if readOnlyEligibleRBACGroups[g] {
						add("%s rules[%d]: forbidden apiGroup %q (only allowed via explicit readOnly extraAllowedResources)", owner, i, g)
					} else {
						add("%s rules[%d]: apiGroup %q is not in preview allowlist", owner, i, g)
					}
					continue
				}
				for _, res := range rule.Resources {
					if res == "*" {
						add("%s rules[%d]: wildcard resource \"*\" is forbidden", owner, i)
					} else if isAlwaysForbiddenResource(g, res) {
						add("%s rules[%d]: resource %q in apiGroup %q is forbidden", owner, i, res, g)
					} else {
						access := allowedRes[res]
						if access == accessNone {
							if isReadOnlyEligibleCoreResource(g, res) {
								add("%s rules[%d]: resource %q in apiGroup %q is forbidden (only allowed via explicit readOnly extraAllowedResources)", owner, i, res, g)
							} else {
								add("%s rules[%d]: resource %q in apiGroup %q is not in preview allowlist", owner, i, res, g)
							}
						} else if access == accessReadOnly && !isReadOnlyVerbs(rule.Verbs) {
							add("%s rules[%d]: resource %q in apiGroup %q is restricted to read-only verbs (get, list, watch), got %v", owner, i, res, g, rule.Verbs)
						}
					}
				}
			}
			for _, verb := range rule.Verbs {
				if verb == "*" {
					add("%s rules[%d]: wildcard verb \"*\" is forbidden", owner, i)
				}
			}
		}
	}

	if crb == nil {
		add("ClusterRoleBinding is missing")
	} else {
		owner := "ClusterRoleBinding/" + crb.Name
		if crb.Name != expectedCRName {
			add("ClusterRoleBinding name %q must equal %q", crb.Name, expectedCRName)
		}
		if crb.RoleRef.APIGroup != "rbac.authorization.k8s.io" || crb.RoleRef.Kind != "ClusterRole" || crb.RoleRef.Name != expectedCRName {
			add("%s roleRef must bind rbac.authorization.k8s.io ClusterRole/%s (got %s %s/%s)", owner, expectedCRName, crb.RoleRef.APIGroup, crb.RoleRef.Kind, crb.RoleRef.Name)
		}
		if len(crb.Subjects) == 0 {
			add("%s: must bind at least one ServiceAccount subject in %q", owner, systemNS)
		}
		for i, s := range crb.Subjects {
			if s.Kind != "ServiceAccount" || s.Namespace != systemNS || s.Name != opSA {
				add("%s subjects[%d]: only ServiceAccount %s/%s is allowed (got %s %s/%s)", owner, i, systemNS, opSA, s.Kind, s.Namespace, s.Name)
			}
		}
	}
}

type webhookCheckInput struct {
	prefix        string
	annotations   map[string]string
	rules         []admissionregistrationv1.RuleWithOperations
	nsSelector    *metav1.LabelSelector
	objSelector   *metav1.LabelSelector
	failurePolicy *admissionregistrationv1.FailurePolicyType
	timeoutSecs   *int32
	sideEffects   *admissionregistrationv1.SideEffectClass
	matchPolicy   *admissionregistrationv1.MatchPolicyType
	reviewVers    []string
	clientConfig  admissionregistrationv1.WebhookClientConfig
}

func validateValidatingWebhook(vwc *admissionregistrationv1.ValidatingWebhookConfiguration, opts ValidateOptions, gm config.GroupMap, mode config.SliceMode, systemNS, webhookSvc, tlsSecretName string, add func(string, ...any)) {
	if vwc == nil {
		add("ValidatingWebhookConfiguration is missing")
		return
	}
	if len(vwc.Webhooks) == 0 {
		add("ValidatingWebhookConfiguration/%s must define at least one webhook", vwc.Name)
		return
	}
	for i, wh := range vwc.Webhooks {
		validateWebhookCommon(webhookCheckInput{
			prefix:        fmt.Sprintf("ValidatingWebhookConfiguration/%s webhooks[%d]", vwc.Name, i),
			annotations:   vwc.Annotations,
			rules:         wh.Rules,
			nsSelector:    wh.NamespaceSelector,
			objSelector:   wh.ObjectSelector,
			failurePolicy: wh.FailurePolicy,
			timeoutSecs:   wh.TimeoutSeconds,
			sideEffects:   wh.SideEffects,
			matchPolicy:   wh.MatchPolicy,
			reviewVers:    wh.AdmissionReviewVersions,
			clientConfig:  wh.ClientConfig,
		}, opts, gm, mode, systemNS, webhookSvc, tlsSecretName, add)
	}
}

func validateMutatingWebhook(mwc *admissionregistrationv1.MutatingWebhookConfiguration, opts ValidateOptions, gm config.GroupMap, mode config.SliceMode, systemNS, webhookSvc, tlsSecretName string, add func(string, ...any)) {
	if len(mwc.Webhooks) == 0 {
		add("MutatingWebhookConfiguration/%s must define at least one webhook", mwc.Name)
		return
	}
	for i, wh := range mwc.Webhooks {
		validateWebhookCommon(webhookCheckInput{
			prefix:        fmt.Sprintf("MutatingWebhookConfiguration/%s webhooks[%d]", mwc.Name, i),
			annotations:   mwc.Annotations,
			rules:         wh.Rules,
			nsSelector:    wh.NamespaceSelector,
			objSelector:   wh.ObjectSelector,
			failurePolicy: wh.FailurePolicy,
			timeoutSecs:   wh.TimeoutSeconds,
			sideEffects:   wh.SideEffects,
			matchPolicy:   wh.MatchPolicy,
			reviewVers:    wh.AdmissionReviewVersions,
			clientConfig:  wh.ClientConfig,
		}, opts, gm, mode, systemNS, webhookSvc, tlsSecretName, add)
	}
}

func validateWebhookCommon(
	in webhookCheckInput,
	opts ValidateOptions,
	gm config.GroupMap,
	mode config.SliceMode,
	systemNS string,
	webhookSvc string,
	tlsSecretName string,
	add func(string, ...any),
) {
	if len(in.rules) == 0 {
		add("%s: rules must not be empty", in.prefix)
	}
	for j, rule := range in.rules {
		if len(rule.APIGroups) == 0 {
			add("%s rules[%d]: apiGroups must not be empty", in.prefix, j)
		}
		for _, g := range rule.APIGroups {
			if g == "*" || (mode == config.ModeGroup && gm.HasBaseGroup(g)) {
				add("%s rules[%d]: forbidden apiGroup %q", in.prefix, j, g)
				continue
			}
			if mode == config.ModeGroup && !gm.HasTargetGroup(g) {
				add("%s rules[%d]: apiGroups must contain only %v, got %v", in.prefix, j, gm.TargetGroups(), rule.APIGroups)
			} else if mode == config.ModeShard && !gm.HasBaseGroup(g) {
				add("%s rules[%d]: apiGroups must contain only %v, got %v", in.prefix, j, gm.BaseGroups(), rule.APIGroups)
			}
		}
	}
	if in.nsSelector == nil {
		add("%s: namespaceSelector is required", in.prefix)
	} else if in.nsSelector.MatchLabels[config.LabelPreviewID] != opts.PreviewID {
		add("%s: namespaceSelector must lock %s=%q", in.prefix, config.LabelPreviewID, opts.PreviewID)
	}
	if mode == config.ModeShard {
		if in.objSelector == nil {
			add("%s: objectSelector is required in shard mode", in.prefix)
		} else if in.objSelector.MatchLabels[config.LabelPreviewID] != opts.PreviewID {
			add("%s: objectSelector must lock %s=%q in shard mode", in.prefix, config.LabelPreviewID, opts.PreviewID)
		}
	}
	if in.failurePolicy == nil || *in.failurePolicy != admissionregistrationv1.Fail {
		add("%s: failurePolicy must be Fail", in.prefix)
	}
	if in.timeoutSecs == nil || *in.timeoutSecs < 1 || *in.timeoutSecs > 10 {
		add("%s: timeoutSeconds must be set within [1, 10]", in.prefix)
	}
	if in.sideEffects == nil || *in.sideEffects != admissionregistrationv1.SideEffectClassNone {
		add("%s: sideEffects must be None", in.prefix)
	}
	if in.matchPolicy == nil || *in.matchPolicy != admissionregistrationv1.Exact {
		add("%s: matchPolicy must be Exact", in.prefix)
	}
	if !slices.Contains(in.reviewVers, "v1") {
		add("%s: admissionReviewVersions must contain \"v1\"", in.prefix)
	}
	if in.clientConfig.URL != nil && *in.clientConfig.URL != "" {
		add("%s: clientConfig.url is forbidden (must use in-cluster Service in %q)", in.prefix, systemNS)
	}
	if in.clientConfig.Service == nil {
		add("%s: clientConfig.service must reference an in-cluster Service in namespace %q", in.prefix, systemNS)
	} else {
		if in.clientConfig.Service.Namespace != systemNS {
			add("%s: clientConfig.service.namespace must equal %q", in.prefix, systemNS)
		}
		if in.clientConfig.Service.Name != webhookSvc {
			add("%s: clientConfig.service.name %q must equal %q", in.prefix, in.clientConfig.Service.Name, webhookSvc)
		}
	}
	if opts.CertManagerEnabled {
		wantInject := systemNS + "/" + tlsSecretName
		if got := in.annotations[config.AnnotationCertManagerInjectCA]; got != wantInject {
			add("%s: annotation %s=%q must equal %q", in.prefix, config.AnnotationCertManagerInjectCA, got, wantInject)
		}
	} else if len(in.clientConfig.CABundle) == 0 {
		add("%s: clientConfig.caBundle must not be empty", in.prefix)
	}
}
