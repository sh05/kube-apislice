package certs

import (
	"bytes"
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

func TestGenerateWebhookTLSLongCNAndMergeCABundles(t *testing.T) {
	// 20-char previewID => 30-char namespace "as-a123456789012345678-system" + long service name.
	ns := "as-a123456789012345678-system"
	svc := "very-long-operator-webhook-service-name-123456"
	b1, err := GenerateWebhookTLSWithTTL(svc, ns, 2*time.Hour)
	if err != nil {
		t.Fatalf("GenerateWebhookTLSWithTTL #1: %v", err)
	}
	caBlock, _ := pem.Decode(b1.CABundle)
	caCert, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	if len(caCert.Subject.CommonName) > 64 {
		t.Fatalf("CA CN exceeds 64 bytes (%d): %q", len(caCert.Subject.CommonName), caCert.Subject.CommonName)
	}
	srvBlock, _ := pem.Decode(b1.ServerCert)
	srvCert, err := x509.ParseCertificate(srvBlock.Bytes)
	if err != nil {
		t.Fatalf("parse server cert: %v", err)
	}
	if len(srvCert.Subject.CommonName) > 64 {
		t.Fatalf("server CN exceeds 64 bytes (%d): %q", len(srvCert.Subject.CommonName), srvCert.Subject.CommonName)
	}
	wantDNS := svc + "." + ns + ".svc.cluster.local"
	if len(srvCert.DNSNames) != 2 || srvCert.DNSNames[1] != wantDNS {
		t.Fatalf("expected full SAN DNSNames preserved, got %v", srvCert.DNSNames)
	}

	b2, err := GenerateWebhookTLSWithTTL(svc, ns, 2*time.Hour)
	if err != nil {
		t.Fatalf("GenerateWebhookTLSWithTTL #2: %v", err)
	}
	merged := MergeCABundles(b1.CABundle, b2.CABundle)
	if !bytes.Contains(merged, bytes.TrimSpace(b1.CABundle)) || !bytes.Contains(merged, bytes.TrimSpace(b2.CABundle)) {
		t.Fatalf("merged CA bundle missing old or new CA")
	}
	dedup := MergeCABundles(b2.CABundle, b2.CABundle)
	if !bytes.Equal(bytes.TrimSpace(dedup), bytes.TrimSpace(b2.CABundle)) {
		t.Fatalf("expected identical CA merge to stay deduplicated")
	}
	// Expired prevCA must be pruned relative to future 'now'.
	pruned := MergeCABundlesAt(b1.CABundle, b2.CABundle, b1.NotAfter.Add(time.Minute))
	if bytes.Contains(pruned, bytes.TrimSpace(b1.CABundle)) {
		t.Fatalf("expected expired CA to be pruned from merged bundle")
	}
}

func TestGenerateLocalhostTLSWithTTL(t *testing.T) {
	ns := "as-a123456789012345678-system"
	b, err := GenerateLocalhostTLSWithTTL(ns, 6*time.Hour)
	if err != nil {
		t.Fatalf("GenerateLocalhostTLSWithTTL: %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(b.CABundle) {
		t.Fatal("failed to parse proxy CA bundle")
	}
	caBlock, _ := pem.Decode(b.CABundle)
	caCert, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		t.Fatalf("parse proxy CA cert: %v", err)
	}
	if len(caCert.Subject.CommonName) > 64 {
		t.Fatalf("proxy CA CN exceeds 64 bytes (%d): %q", len(caCert.Subject.CommonName), caCert.Subject.CommonName)
	}
	srvBlock, _ := pem.Decode(b.ServerCert)
	if srvBlock == nil {
		t.Fatal("failed to decode proxy server cert PEM")
	}
	srvCert, err := x509.ParseCertificate(srvBlock.Bytes)
	if err != nil {
		t.Fatalf("parse proxy server cert: %v", err)
	}
	if len(srvCert.Subject.CommonName) > 64 {
		t.Fatalf("proxy server CN exceeds 64 bytes (%d): %q", len(srvCert.Subject.CommonName), srvCert.Subject.CommonName)
	}
	for _, host := range []string{"127.0.0.1", "localhost"} {
		if _, err := srvCert.Verify(x509.VerifyOptions{DNSName: host, Roots: roots}); err != nil {
			t.Errorf("proxy server cert failed verify for %s: %v", host, err)
		}
	}
	rem := time.Until(b.NotAfter)
	if rem < 5*time.Hour || rem > 7*time.Hour {
		t.Fatalf("expected ~6h remaining validity, got %s", rem)
	}
}
