package manifest

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

const maxDecompressedBundleDocBytes = 8 * 1024 * 1024

// BundleConfigMapName returns the ConfigMap name storing a PreviewSlice's submitted manifest templates.
func BundleConfigMapName(previewID string) string {
	return "apislice-bundle-" + previewID
}

// EncodeBundleConfigMapDocs gzip-compresses each YAML document into "<name>.gz" for ConfigMap.BinaryData.
func EncodeBundleConfigMapDocs(docs map[string][]byte) (map[string][]byte, error) {
	out := make(map[string][]byte, len(docs))
	for k, v := range docs {
		key := k
		if !strings.HasSuffix(key, ".gz") {
			key += ".gz"
		}
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write(v); err != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("gzip bundle doc %s: %w", k, err)
		}
		if err := zw.Close(); err != nil {
			return nil, fmt.Errorf("finalize gzip bundle doc %s: %w", k, err)
		}
		out[key] = buf.Bytes()
	}
	return out, nil
}

// DecodeBundleConfigMap extracts YAML documents from both legacy Data entries and gzip-compressed BinaryData entries.
func DecodeBundleConfigMap(cm *corev1.ConfigMap) (map[string][]byte, error) {
	if cm == nil {
		return nil, fmt.Errorf("bundle ConfigMap is nil")
	}
	docs := make(map[string][]byte, len(cm.Data)+len(cm.BinaryData))
	for k, v := range cm.Data {
		docs[k] = []byte(v)
	}
	for k, raw := range cm.BinaryData {
		if !strings.HasSuffix(k, ".gz") {
			docs[k] = append([]byte(nil), raw...)
			continue
		}
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("open gzip bundle doc %s: %w", k, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(zr, maxDecompressedBundleDocBytes+1))
		closeErr := zr.Close()
		if readErr != nil {
			return nil, fmt.Errorf("decompress bundle doc %s: %w", k, readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close gzip bundle doc %s: %w", k, closeErr)
		}
		if len(data) > maxDecompressedBundleDocBytes {
			return nil, fmt.Errorf("bundle doc %s exceeds max decompressed size (%d bytes)", k, maxDecompressedBundleDocBytes)
		}
		docs[strings.TrimSuffix(k, ".gz")] = data
	}
	return docs, nil
}

// SetBundleConfigMapDoc gzip-compresses content into cm.BinaryData under "<docName>.gz" and clears any legacy Data key.
func SetBundleConfigMapDoc(cm *corev1.ConfigMap, docName string, content []byte) error {
	encoded, err := EncodeBundleConfigMapDocs(map[string][]byte{docName: content})
	if err != nil {
		return err
	}
	if cm.BinaryData == nil {
		cm.BinaryData = map[string][]byte{}
	}
	for k, v := range encoded {
		cm.BinaryData[k] = v
	}
	if cm.Data != nil {
		delete(cm.Data, docName)
	}
	return nil
}

// SubmissionOptions passes resolved CLI overrides into BuildPreviewSliceSubmissionWithOptions.
type SubmissionOptions struct {
	// APIProxy, when non-nil, overrides target.APIProxy directly.
	// Leave Image empty when the user did not explicitly set an image so operator --proxy-image applies.
	APIProxy *config.APIProxyConfig
}

// BuildPreviewSliceSubmission packages a rendered Bundle (excluding TLS Secrets) into a BundleConfigMap
// and matching PreviewSlice CR for low-privilege CI submission to apislice-operator.
func BuildPreviewSliceSubmission(
	bundle *Bundle,
	rec *state.PreviewRecord,
	target *config.TargetConfig,
	certTTL time.Duration,
) (*corev1.ConfigMap, *platformv1alpha1.PreviewSlice, error) {
	return BuildPreviewSliceSubmissionWithOptions(bundle, rec, target, certTTL, SubmissionOptions{})
}

// BuildPreviewSliceSubmissionWithOptions packages a rendered Bundle into a clean, reversible
// BundleConfigMap (stripping injected apiproxy sidecar mutations) and matching PreviewSlice CR.
func BuildPreviewSliceSubmissionWithOptions(
	bundle *Bundle,
	rec *state.PreviewRecord,
	target *config.TargetConfig,
	certTTL time.Duration,
	opts SubmissionOptions,
) (*corev1.ConfigMap, *platformv1alpha1.PreviewSlice, error) {
	if bundle == nil || rec == nil || target == nil {
		return nil, nil, fmt.Errorf("bundle, record, and target are required")
	}

	rawDocs := map[string][]byte{}
	if len(bundle.CRDs) > 0 {
		var buf bytes.Buffer
		for i, crd := range bundle.CRDs {
			b, err := yaml.Marshal(crd)
			if err != nil {
				return nil, nil, err
			}
			if i > 0 {
				buf.WriteString("---\n")
			}
			buf.Write(b)
		}
		rawDocs["crds.yaml"] = buf.Bytes()
	}
	if bundle.ClusterRole != nil {
		b, err := yaml.Marshal(bundle.ClusterRole)
		if err != nil {
			return nil, nil, err
		}
		rawDocs["clusterrole.yaml"] = b
	}
	if bundle.Deployment != nil {
		// Store a clean, pre-proxy-injection Deployment template so toggling apiProxy true->false is reversible.
		cleanDep := bundle.Deployment.DeepCopy()
		injectProxySidecar(cleanDep, proxySidecarOpts{Enabled: false})
		b, err := yaml.Marshal(cleanDep)
		if err != nil {
			return nil, nil, err
		}
		rawDocs["deployment.yaml"] = b
	}
	if bundle.ValidatingWebhook != nil {
		b, err := yaml.Marshal(bundle.ValidatingWebhook)
		if err != nil {
			return nil, nil, err
		}
		rawDocs["validatingwebhook.yaml"] = b
	}
	if bundle.MutatingWebhook != nil {
		b, err := yaml.Marshal(bundle.MutatingWebhook)
		if err != nil {
			return nil, nil, err
		}
		rawDocs["mutatingwebhook.yaml"] = b
	}

	binaryData, err := EncodeBundleConfigMapDocs(rawDocs)
	if err != nil {
		return nil, nil, err
	}

	platNS := config.ResolvePlatformNamespace(bundle.PlatformNamespace)
	cmName := BundleConfigMapName(bundle.PreviewID)
	cm := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      cmName,
			Namespace: platNS,
			Labels: map[string]string{
				config.LabelPreviewID: bundle.PreviewID,
				config.LabelManagedBy: config.LabelManagedByValue,
			},
		},
		BinaryData: binaryData,
	}

	// Store logical tenant names (strip as-<id>- prefix).
	prefix := config.NamespacePrefix(bundle.PreviewID)
	logicalTenants := make([]string, 0, len(bundle.TenantNSNames))
	for _, full := range bundle.TenantNSNames {
		logicalTenants = append(logicalTenants, strings.TrimPrefix(full, prefix))
	}

	crds := make([]platformv1alpha1.PreviewSliceCRD, 0, len(rec.CRDs))
	for _, c := range rec.CRDs {
		var probeJSON string
		if len(c.ProbeSpec) > 0 {
			b, _ := json.Marshal(c.ProbeSpec)
			probeJSON = string(b)
		}
		var verProbes map[string]string
		if len(c.VersionProbeSpecs) > 0 {
			verProbes = map[string]string{}
			for ver, spec := range c.VersionProbeSpecs {
				b, _ := json.Marshal(spec)
				verProbes[ver] = string(b)
			}
		}
		crdGroup := ""
		if c.Group != "" && c.Group != rec.BaseGroup {
			crdGroup = c.Group
		}
		crds = append(crds, platformv1alpha1.PreviewSliceCRD{
			Group:                 crdGroup,
			Kind:                  c.Kind,
			Plural:                c.Plural,
			Versions:              append([]string(nil), c.Versions...),
			StorageVersion:        c.StorageVersion,
			ConversionEnabled:     c.ConversionEnabled,
			ProbeSpecJSON:         probeJSON,
			VersionProbeSpecsJSON: verProbes,
		})
	}

	var opSpec *platformv1alpha1.PreviewSliceOperator
	if target.Operator != nil {
		var extraNS, extraPod map[string]string
		if len(target.Operator.ExtraNamespaceLabels) > 0 {
			extraNS = make(map[string]string, len(target.Operator.ExtraNamespaceLabels))
			for k, v := range target.Operator.ExtraNamespaceLabels {
				extraNS[k] = v
			}
		}
		if len(target.Operator.ExtraPodLabels) > 0 {
			extraPod = make(map[string]string, len(target.Operator.ExtraPodLabels))
			for k, v := range target.Operator.ExtraPodLabels {
				extraPod[k] = v
			}
		}
		opSpec = &platformv1alpha1.PreviewSliceOperator{
			ServiceAccountName:   target.Operator.ServiceAccountName,
			DeploymentName:       target.Operator.DeploymentName,
			WebhookServiceName:   target.Operator.WebhookServiceName,
			WebhookTLSSecretName: target.Operator.WebhookTLSSecretName,
			Args:                 append([]string(nil), target.Operator.Args...),
			WebhookCertDir:       target.Operator.WebhookCertDir,
			WebhookPort:          target.Operator.WebhookPort,
			HealthPort:           target.Operator.HealthPort,
			ExtraNamespaceLabels: extraNS,
			ExtraPodLabels:       extraPod,
		}
	}
	var extra []platformv1alpha1.PreviewSliceAllowedResource
	for _, e := range target.ExtraAllowedResources {
		extra = append(extra, platformv1alpha1.PreviewSliceAllowedResource{
			APIGroup:  e.APIGroup,
			Resources: append([]string(nil), e.Resources...),
			ReadOnly:  e.ReadOnly,
		})
	}

	certTTLStr := ""
	if certTTL > 0 {
		certTTLStr = certTTL.String()
	}

	var certIssuerSpec *platformv1alpha1.PreviewSliceCertIssuerRef
	if rec.CertIssuerRef != nil {
		norm := rec.CertIssuerRef.Normalized()
		certIssuerSpec = &platformv1alpha1.PreviewSliceCertIssuerRef{
			Name:  norm.Name,
			Kind:  norm.Kind,
			Group: norm.Group,
		}
	}

	var apiProxySpec *platformv1alpha1.PreviewSliceAPIProxy
	if opts.APIProxy != nil {
		if opts.APIProxy.Enabled {
			apiProxySpec = &platformv1alpha1.PreviewSliceAPIProxy{
				Enabled:           true,
				Image:             strings.TrimSpace(opts.APIProxy.Image),
				Port:              opts.APIProxy.Port,
				RewriteNamespaces: opts.APIProxy.RewriteNamespaces,
			}
		}
	} else if bundle.ProxyCAConfigMap != nil || (target.APIProxy != nil && target.APIProxy.Enabled) {
		var rawImg string
		var rawPort int32
		var rawRewrite bool
		if target.APIProxy != nil {
			rawImg = strings.TrimSpace(target.APIProxy.Image)
			rawPort = target.APIProxy.Port
			rawRewrite = target.APIProxy.RewriteNamespaces
		}
		if rawPort <= 0 {
			rawPort = config.DefaultProxyPort
		}
		apiProxySpec = &platformv1alpha1.PreviewSliceAPIProxy{
			Enabled:           true,
			Image:             rawImg,
			Port:              rawPort,
			RewriteNamespaces: rawRewrite,
		}
	}

	ps := &platformv1alpha1.PreviewSlice{
		TypeMeta: metav1.TypeMeta{
			APIVersion: platformv1alpha1.GroupVersion.String(),
			Kind:       "PreviewSlice",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      bundle.PreviewID,
			Namespace: platNS,
			Labels: map[string]string{
				config.LabelPreviewID: bundle.PreviewID,
				config.LabelManagedBy: config.LabelManagedByValue,
				config.LabelShardMode: string(bundle.Mode),
			},
		},
		Spec: platformv1alpha1.PreviewSliceSpec{
			PreviewID:             bundle.PreviewID,
			Mode:                  string(bundle.Mode),
			BaseGroup:             bundle.BaseGroup,
			TargetGroup:           bundle.TargetGroup,
			Image:                 bundle.Image,
			TenantNamespaces:      logicalTenants,
			TTL:                   rec.TTL,
			CertTTL:               certTTLStr,
			CertIssuerRef:         certIssuerSpec,
			BundleConfigMapName:   cmName,
			CRDs:                  crds,
			Operator:              opSpec,
			ExtraAllowedResources: extra,
			EnforcePSARestricted:  bundle.SystemNamespace != nil && bundle.SystemNamespace.Labels[config.LabelPSAEnforce] == "restricted",
			NetworkPolicy:         bundle.NetworkPolicy != nil,
			APIProxy:              apiProxySpec,
		},
	}
	return cm, ps, nil
}
