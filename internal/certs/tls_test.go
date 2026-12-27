package certs

import (
	"crypto/x509"
	"encoding/pem"
	"testing"
)

func TestGenerateWebhookTLS(t *testing.T) {
	b, err := GenerateWebhookTLS("app-operator-webhook", "preview-pr-a")
	if err != nil {
		t.Fatalf("GenerateWebhookTLS: %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(b.CABundle) {
		t.Fatal("failed to parse CA bundle")
	}
	block, _ := pem.Decode(b.ServerCert)
	if block == nil {
		t.Fatal("failed to decode server cert PEM")
	}
	srvCert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse server cert: %v", err)
	}
	for _, host := range []string{
		"app-operator-webhook.preview-pr-a.svc",
		"app-operator-webhook.preview-pr-a.svc.cluster.local",
	} {
		if _, err := srvCert.Verify(x509.VerifyOptions{DNSName: host, Roots: roots}); err != nil {
			t.Errorf("server cert failed verify for %s: %v", host, err)
		}
	}
}
