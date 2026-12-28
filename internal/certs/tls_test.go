package certs

import (
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"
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
	if b.NotAfter.IsZero() {
		t.Fatal("expected NotAfter to be set")
	}
}

func TestGenerateWebhookTLSWithTTLAndEffectiveCertTTL(t *testing.T) {
	if got := EffectiveCertTTL(0, 0); got != 24*time.Hour {
		t.Fatalf("expected 24h default, got %s", got)
	}
	if got := EffectiveCertTTL(0, 12*time.Hour); got != 24*time.Hour {
		t.Fatalf("expected 24h floor for 12h sliceTTL, got %s", got)
	}
	if got := EffectiveCertTTL(0, 48*time.Hour); got != 54*time.Hour {
		t.Fatalf("expected 54h (48h+6h), got %s", got)
	}
	if got := EffectiveCertTTL(72*time.Hour, 48*time.Hour); got != 72*time.Hour {
		t.Fatalf("expected explicit 72h, got %s", got)
	}

	b, err := GenerateWebhookTLSWithTTL("custom-svc", "as-pr-x-system", 72*time.Hour)
	if err != nil {
		t.Fatalf("GenerateWebhookTLSWithTTL: %v", err)
	}
	parsedNotAfter, err := ParseLeafNotAfter(b.ServerCert)
	if err != nil {
		t.Fatalf("ParseLeafNotAfter: %v", err)
	}
	rem := time.Until(parsedNotAfter)
	if rem < 71*time.Hour || rem > 73*time.Hour {
		t.Fatalf("expected ~72h remaining validity, got %s", rem)
	}
}
