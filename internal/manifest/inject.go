package manifest

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
)

// MainProxyInjectOptions configures offline staging-only injection of the `apislice apiproxy --mode=main`
// sidecar and webhook objectSelector exclusion without modifying production manifests or Go code.
type MainProxyInjectOptions struct {
	Namespace  string
	Group      string
	ProxyImage string
	ProxyPort  int32
	CertTTL    time.Duration
}

// InjectMainProxyYAML transforms a multi-document Kubernetes YAML stream by prepending
// Secret/apislice-apiproxy-tls and ConfigMap/apislice-proxy-ca, injecting the main-mode
// apiproxy native sidecar into every Deployment, and adding a DoesNotExist objectSelector
// for apislice.sh05.dev/preview-id to every Validating/MutatingWebhookConfiguration.
func InjectMainProxyYAML(rawYAML []byte, opts MainProxyInjectOptions) ([]byte, error) {
	if strings.TrimSpace(opts.Group) == "" {
		return nil, fmt.Errorf("group is required")
	}
	port := opts.ProxyPort
	if port <= 0 {
		port = config.DefaultProxyPort
	}
	if port < 1024 || port > 65534 {
		return nil, fmt.Errorf("proxy port %d must be within 1024..65534", port)
	}
	proxyImage := strings.TrimSpace(opts.ProxyImage)
	if proxyImage == "" {
		proxyImage = config.DefaultProxyImage
	}

	var rawDocs []map[string]any
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(rawYAML), 4096)
	for {
		var m map[string]any
		err := dec.Decode(&m)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decode input YAML: %w", err)
		}
		if len(m) == 0 {
			continue
		}
		rawDocs = append(rawDocs, m)
	}

	const defaultStagingMainCertTTL = 8760 * time.Hour // 365d avoids a 24h expiry on long-lived staging main deployments.
	certTTL := opts.CertTTL
	if certTTL <= 0 {
		certTTL = defaultStagingMainCertTTL
	}

	var defaultNS string
	if strings.TrimSpace(opts.Namespace) != "" {
		defaultNS = strings.TrimSpace(opts.Namespace)
	} else {
		for _, m := range rawDocs {
			u := &unstructured.Unstructured{Object: m}
			if u.GetKind() == "Deployment" && u.GetNamespace() != "" {
				defaultNS = u.GetNamespace()
				break
			}
		}
	}
	if defaultNS == "" {
		defaultNS = "default"
	}

	// Collect unique target namespaces across all Deployments so multi-NS streams get Secret/ConfigMap in each NS.
	var targetNSOrder []string
	seenNS := map[string]bool{}
	for _, m := range rawDocs {
		u := &unstructured.Unstructured{Object: m}
		if u.GetKind() != "Deployment" {
			continue
		}
		depNS := u.GetNamespace()
		if depNS == "" {
			depNS = defaultNS
		}
		if !seenNS[depNS] {
			seenNS[depNS] = true
			targetNSOrder = append(targetNSOrder, depNS)
		}
	}
	if len(targetNSOrder) == 0 {
		targetNSOrder = []string{defaultNS}
	}

	proxyTLS, err := certs.GenerateLocalhostTLSWithTTL(targetNSOrder[0], certTTL)
	if err != nil {
		return nil, fmt.Errorf("generate main proxy localhost TLS: %w", err)
	}

	labels := map[string]string{
		config.LabelManagedBy: config.LabelManagedByValue,
		config.LabelShardMode: "main",
	}

	var nsDocs [][]byte
	var otherDocs [][]byte
	appendTo := func(dst *[][]byte, obj any) error {
		b, err := yaml.Marshal(obj)
		if err != nil {
			return err
		}
		*dst = append(*dst, b)
		return nil
	}

	proxyOpts := proxySidecarOpts{
		Enabled:    true,
		Image:      proxyImage,
		Port:       port,
		HealthPort: port + 1,
		Mode:       "main",
		Group:      opts.Group,
		CertPEM:    proxyTLS.ServerCert,
	}

	for _, m := range rawDocs {
		docBytes, err := yaml.Marshal(m)
		if err != nil {
			return nil, err
		}
		u := &unstructured.Unstructured{Object: m}
		switch u.GetKind() {
		case "Namespace":
			nsDocs = append(nsDocs, docBytes)
		case "Deployment":
			var dep appsv1.Deployment
			if err := yaml.Unmarshal(docBytes, &dep); err != nil {
				return nil, fmt.Errorf("parse Deployment %s: %w", u.GetName(), err)
			}
			if dep.Namespace == "" {
				dep.Namespace = defaultNS
			}
			injectProxySidecar(&dep, proxyOpts)
			if err := appendTo(&otherDocs, &dep); err != nil {
				return nil, err
			}
		case "ValidatingWebhookConfiguration":
			var vwc admissionregistrationv1.ValidatingWebhookConfiguration
			if err := yaml.Unmarshal(docBytes, &vwc); err != nil {
				return nil, fmt.Errorf("parse ValidatingWebhookConfiguration %s: %w", u.GetName(), err)
			}
			for i := range vwc.Webhooks {
				vwc.Webhooks[i].ObjectSelector = addPreviewIDExclusion(vwc.Webhooks[i].ObjectSelector)
			}
			if err := appendTo(&otherDocs, &vwc); err != nil {
				return nil, err
			}
		case "MutatingWebhookConfiguration":
			var mwc admissionregistrationv1.MutatingWebhookConfiguration
			if err := yaml.Unmarshal(docBytes, &mwc); err != nil {
				return nil, fmt.Errorf("parse MutatingWebhookConfiguration %s: %w", u.GetName(), err)
			}
			for i := range mwc.Webhooks {
				mwc.Webhooks[i].ObjectSelector = addPreviewIDExclusion(mwc.Webhooks[i].ObjectSelector)
			}
			if err := appendTo(&otherDocs, &mwc); err != nil {
				return nil, err
			}
		default:
			otherDocs = append(otherDocs, docBytes)
		}
	}

	// Emit Namespaces first, then Secret/ConfigMap pairs per Deployment namespace, then remaining manifests.
	outDocs := make([][]byte, 0, len(nsDocs)+len(targetNSOrder)*2+len(otherDocs))
	outDocs = append(outDocs, nsDocs...)
	for _, ns := range targetNSOrder {
		secretObj := &corev1.Secret{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      config.ProxyTLSSecretName,
				Namespace: ns,
				Labels:    labels,
			},
			Type: corev1.SecretTypeTLS,
			Data: map[string][]byte{
				"ca.crt":  proxyTLS.CABundle,
				"tls.crt": proxyTLS.ServerCert,
				"tls.key": proxyTLS.ServerKey,
			},
		}
		cmObj := &corev1.ConfigMap{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      config.ProxyCAConfigMapName,
				Namespace: ns,
				Labels:    labels,
			},
			Data: map[string]string{
				"ca.crt": string(proxyTLS.CABundle),
			},
		}
		if err := appendTo(&outDocs, secretObj); err != nil {
			return nil, err
		}
		if err := appendTo(&outDocs, cmObj); err != nil {
			return nil, err
		}
	}
	outDocs = append(outDocs, otherDocs...)

	var buf bytes.Buffer
	for i, d := range outDocs {
		if i > 0 {
			buf.WriteString("---\n")
		}
		buf.Write(d)
	}
	return buf.Bytes(), nil
}

func addPreviewIDExclusion(sel *metav1.LabelSelector) *metav1.LabelSelector {
	var out *metav1.LabelSelector
	if sel == nil {
		out = &metav1.LabelSelector{}
	} else {
		out = sel.DeepCopy()
	}
	for _, expr := range out.MatchExpressions {
		if expr.Key == config.LabelPreviewID && expr.Operator == metav1.LabelSelectorOpDoesNotExist {
			return out
		}
	}
	out.MatchExpressions = append(out.MatchExpressions, metav1.LabelSelectorRequirement{
		Key:      config.LabelPreviewID,
		Operator: metav1.LabelSelectorOpDoesNotExist,
	})
	return out
}
