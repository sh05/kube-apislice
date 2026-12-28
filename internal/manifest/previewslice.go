package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

// BundleConfigMapName returns the ConfigMap name storing a PreviewSlice's submitted manifest templates.
func BundleConfigMapName(previewID string) string {
	return "apislice-bundle-" + previewID
}

// BuildPreviewSliceSubmission packages a rendered Bundle (excluding TLS Secrets) into a BundleConfigMap
// and matching PreviewSlice CR for low-privilege CI submission to apislice-operator.
func BuildPreviewSliceSubmission(
	bundle *Bundle,
	rec *state.PreviewRecord,
	target *config.TargetConfig,
	certTTL time.Duration,
) (*corev1.ConfigMap, *platformv1alpha1.PreviewSlice, error) {
	if bundle == nil || rec == nil || target == nil {
		return nil, nil, fmt.Errorf("bundle, record, and target are required")
	}

	data := map[string]string{}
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
		data["crds.yaml"] = buf.String()
	}
	if bundle.ClusterRole != nil {
		b, err := yaml.Marshal(bundle.ClusterRole)
		if err != nil {
			return nil, nil, err
		}
		data["clusterrole.yaml"] = string(b)
	}
	if bundle.Deployment != nil {
		b, err := yaml.Marshal(bundle.Deployment)
		if err != nil {
			return nil, nil, err
		}
		data["deployment.yaml"] = string(b)
	}
	if bundle.ValidatingWebhook != nil {
		b, err := yaml.Marshal(bundle.ValidatingWebhook)
		if err != nil {
			return nil, nil, err
		}
		data["validatingwebhook.yaml"] = string(b)
	}
	if bundle.MutatingWebhook != nil {
		b, err := yaml.Marshal(bundle.MutatingWebhook)
		if err != nil {
			return nil, nil, err
		}
		data["mutatingwebhook.yaml"] = string(b)
	}

	cmName := BundleConfigMapName(bundle.PreviewID)
	cm := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      cmName,
			Namespace: config.PlatformNamespace,
			Labels: map[string]string{
				config.LabelPreviewID: bundle.PreviewID,
				config.LabelManagedBy: config.LabelManagedByValue,
			},
		},
		Data: data,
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
		crds = append(crds, platformv1alpha1.PreviewSliceCRD{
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
		opSpec = &platformv1alpha1.PreviewSliceOperator{
			ServiceAccountName:   target.Operator.ServiceAccountName,
			DeploymentName:       target.Operator.DeploymentName,
			WebhookServiceName:   target.Operator.WebhookServiceName,
			WebhookTLSSecretName: target.Operator.WebhookTLSSecretName,
		}
	}
	var extra []platformv1alpha1.PreviewSliceAllowedResource
	for _, e := range target.ExtraAllowedResources {
		extra = append(extra, platformv1alpha1.PreviewSliceAllowedResource{
			APIGroup:  e.APIGroup,
			Resources: append([]string(nil), e.Resources...),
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

	ps := &platformv1alpha1.PreviewSlice{
		TypeMeta: metav1.TypeMeta{
			APIVersion: platformv1alpha1.GroupVersion.String(),
			Kind:       "PreviewSlice",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      bundle.PreviewID,
			Namespace: config.PlatformNamespace,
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
		},
	}
	return cm, ps, nil
}
