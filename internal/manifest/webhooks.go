package manifest

import (
	"fmt"
	"strings"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/sh05/kube-apislice/internal/config"
)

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

