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

	ns := strings.TrimSpace(opts.Namespace)
	if ns == "" {
		for _, m := range rawDocs {
			u := &unstructured.Unstructured{Object: m}
			if u.GetKind() == "Deployment" && u.GetNamespace() != "" {
				ns = u.GetNamespace()
				break
			}
		}
	}
	if ns == "" {
		ns = "default"
	}

	proxyTLS, err := certs.GenerateLocalhostTLSWithTTL(ns, opts.CertTTL)
	if err != nil {
		return nil, fmt.Errorf("generate main proxy localhost TLS: %w", err)
	}

	labels := map[string]string{
		config.LabelManagedBy: config.LabelManagedByValue,
		config.LabelShardMode: "main",
	}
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

	var outDocs [][]byte
	appendObj := func(obj any) error {
		b, err := yaml.Marshal(obj)
		if err != nil {
			return err
		}
		outDocs = append(outDocs, b)
		return nil
	}
	if err := appendObj(secretObj); err != nil {
		return nil, err
	}
	if err := appendObj(cmObj); err != nil {
		return nil, err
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
		case "Deployment":
			var dep appsv1.Deployment
			if err := yaml.Unmarshal(docBytes, &dep); err != nil {
				return nil, fmt.Errorf("parse Deployment %s: %w", u.GetName(), err)
			}
			if dep.Namespace == "" {
				dep.Namespace = ns
			}
			injectProxySidecar(&dep, proxyOpts)
			if err := appendObj(&dep); err != nil {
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
			if err := appendObj(&vwc); err != nil {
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
			if err := appendObj(&mwc); err != nil {
				return nil, err
			}
		default:
			outDocs = append(outDocs, docBytes)
		}
	}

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
