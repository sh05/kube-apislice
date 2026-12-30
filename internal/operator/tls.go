package operator

import (
	"context"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
)

func (r *PreviewSliceReconciler) loadOrGenerateTLSBundle(
	ctx context.Context,
	systemNS string,
	secretName string,
	certTTL time.Duration,
	generate func(time.Duration) (*certs.Bundle, error),
) (*certs.Bundle, error) {
	var prevCA []byte
	now := r.now()
	sec, err := r.KubeClients.Kube.CoreV1().Secrets(systemNS).Get(ctx, secretName, metav1.GetOptions{})
	if err == nil {
		ca := sec.Data["ca.crt"]
		prevCA = ca
		crt := sec.Data["tls.crt"]
		key := sec.Data["tls.key"]
		if len(ca) > 0 && len(crt) > 0 && len(key) > 0 {
			if notAfter, parseErr := certs.ParseLeafNotAfter(crt); parseErr == nil {
				remaining := notAfter.Sub(now)
				minRemaining := certTTL / 3
				if minRemaining > 8*time.Hour {
					minRemaining = 8 * time.Hour
				}
				if remaining > minRemaining {
					return &certs.Bundle{
						CABundle:   ca,
						ServerCert: crt,
						ServerKey:  key,
						NotAfter:   notAfter,
					}, nil
				}
			}
		}
	} else if !apierrors.IsNotFound(err) {
		return nil, err
	}
	next, genErr := generate(certTTL)
	if genErr != nil {
		return nil, genErr
	}
	// Dual-CA overlap avoids x509 outages during rolling update / secret propagation.
	if len(prevCA) > 0 {
		next.CABundle = certs.MergeCABundlesAt(prevCA, next.CABundle, now)
	}
	return next, nil
}

func (r *PreviewSliceReconciler) loadOrGenerateTLS(ctx context.Context, systemNS string, op config.OperatorConfig, certTTL time.Duration) (*certs.Bundle, error) {
	return r.loadOrGenerateTLSBundle(ctx, systemNS, op.WebhookTLSSecretName, certTTL, func(ttl time.Duration) (*certs.Bundle, error) {
		return certs.GenerateWebhookTLSWithTTL(op.WebhookServiceName, systemNS, ttl)
	})
}

func (r *PreviewSliceReconciler) loadOrGenerateProxyTLS(ctx context.Context, systemNS string, certTTL time.Duration) (*certs.Bundle, error) {
	return r.loadOrGenerateTLSBundle(ctx, systemNS, config.ProxyTLSSecretName, certTTL, func(ttl time.Duration) (*certs.Bundle, error) {
		return certs.GenerateLocalhostTLSWithTTL(systemNS, ttl)
	})
}
