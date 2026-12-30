package certs

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"time"
)

const (
	// maxCommonNameLen enforces RFC 5280 ub-common-name (64 bytes).
	maxCommonNameLen = 64

	// DefaultCertTTL is the default lifetime for slice-local self-signed TLS certificates.
	DefaultCertTTL = 24 * time.Hour

	// CertTTLBuffer is added on top of slice TTL when auto-sizing certificate lifetime.
	CertTTLBuffer = 6 * time.Hour
)

// Bundle holds a self-signed CA and matching server TLS certificate/key pair.
type Bundle struct {
	CABundle   []byte
	ServerCert []byte
	ServerKey  []byte
	NotAfter   time.Time
}

// EffectiveCertTTL computes the TLS certificate lifetime from explicit certTTL and sliceTTL.
// Explicit certTTL wins; otherwise sliceTTL + 6h (floored at 24h); otherwise 24h.
func EffectiveCertTTL(certTTL, sliceTTL time.Duration) time.Duration {
	if certTTL > 0 {
		return certTTL
	}
	if sliceTTL > 0 {
		candidate := sliceTTL + CertTTLBuffer
		if candidate > DefaultCertTTL {
			return candidate
		}
	}
	return DefaultCertTTL
}

// GenerateWebhookTLS generates an ECDSA P-256 CA and server certificate valid for 24h
// covering <serviceName>.<namespace>.svc and <serviceName>.<namespace>.svc.cluster.local.
func GenerateWebhookTLS(serviceName, namespace string) (*Bundle, error) {
	return GenerateWebhookTLSWithTTL(serviceName, namespace, DefaultCertTTL)
}

// GenerateWebhookTLSWithTTL generates an ECDSA P-256 CA and server certificate valid for ttl
// (defaulting to DefaultCertTTL when ttl <= 0).
func GenerateWebhookTLSWithTTL(serviceName, namespace string, ttl time.Duration) (*Bundle, error) {
	if ttl <= 0 {
		ttl = DefaultCertTTL
	}
	now := time.Now().UTC()
	notAfter := now.Add(ttl)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}
	caSerial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	caTmpl := &x509.Certificate{
		SerialNumber: caSerial,
		Subject: pkix.Name{
			CommonName: truncateCN(fmt.Sprintf("pr-preview-ca-%s-%s", namespace, serviceName), maxCommonNameLen),
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("create CA cert: %w", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, fmt.Errorf("parse CA cert: %w", err)
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate server key: %w", err)
	}
	srvSerial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	dnsNames := []string{
		fmt.Sprintf("%s.%s.svc", serviceName, namespace),
		fmt.Sprintf("%s.%s.svc.cluster.local", serviceName, namespace),
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: srvSerial,
		Subject: pkix.Name{
			CommonName: truncateCN(dnsNames[0], maxCommonNameLen),
		},
		DNSNames:              dnsNames,
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("create server cert: %w", err)
	}
	srvKeyDER, err := x509.MarshalECPrivateKey(srvKey)
	if err != nil {
		return nil, fmt.Errorf("marshal server key: %w", err)
	}

	return &Bundle{
		CABundle:   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		ServerCert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER}),
		ServerKey:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: srvKeyDER}),
		NotAfter:   notAfter,
	}, nil
}

// GenerateLocalhostTLSWithTTL generates an ECDSA P-256 CA and localhost server certificate
// valid for ttl covering IP SAN 127.0.0.1 and DNS SAN localhost for the apiproxy sidecar.
func GenerateLocalhostTLSWithTTL(namespace string, ttl time.Duration) (*Bundle, error) {
	if ttl <= 0 {
		ttl = DefaultCertTTL
	}
	now := time.Now().UTC()
	notAfter := now.Add(ttl)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate proxy CA key: %w", err)
	}
	caSerial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	caTmpl := &x509.Certificate{
		SerialNumber: caSerial,
		Subject: pkix.Name{
			CommonName: truncateCN(fmt.Sprintf("apislice-proxy-ca-%s", namespace), maxCommonNameLen),
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("create proxy CA cert: %w", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, fmt.Errorf("parse proxy CA cert: %w", err)
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate proxy server key: %w", err)
	}
	srvSerial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: srvSerial,
		Subject: pkix.Name{
			CommonName: "127.0.0.1",
		},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("create proxy server cert: %w", err)
	}
	srvKeyDER, err := x509.MarshalECPrivateKey(srvKey)
	if err != nil {
		return nil, fmt.Errorf("marshal proxy server key: %w", err)
	}

	return &Bundle{
		CABundle:   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		ServerCert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER}),
		ServerKey:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: srvKeyDER}),
		NotAfter:   notAfter,
	}, nil
}

// ParseLeafNotAfter returns the expiration timestamp of a PEM-encoded leaf certificate.
func ParseLeafNotAfter(certPEM []byte) (time.Time, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return time.Time{}, fmt.Errorf("failed to decode PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse certificate: %w", err)
	}
	return cert.NotAfter.UTC(), nil
}

func truncateCN(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

// MergeCABundles concatenates non-expired certs from newCA and prevCA for zero-downtime CA rotation overlap.
func MergeCABundles(prevCA, newCA []byte) []byte {
	return MergeCABundlesAt(prevCA, newCA, time.Now().UTC())
}

// MergeCABundlesAt merges newCA (first) and prevCA, pruning expired certificates relative to now
// and deduplicating identical raw DER blocks. If all parsed certificates are expired or unparseable,
// falls back to concatenating trimmed newCA and prevCA bytes without dropping them unexpectedly.
func MergeCABundlesAt(prevCA, newCA []byte, now time.Time) []byte {
	seen := map[string]bool{}
	var out bytes.Buffer
	parsedAny := false

	appendPEM := func(raw []byte) {
		rest := bytes.TrimSpace(raw)
		for len(rest) > 0 {
			block, next := pem.Decode(rest)
			if block == nil {
				break
			}
			rest = next
			if block.Type != "CERTIFICATE" {
				continue
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				continue
			}
			parsedAny = true
			if cert.NotAfter.Before(now) {
				continue
			}
			key := string(block.Bytes)
			if seen[key] {
				continue
			}
			seen[key] = true
			_ = pem.Encode(&out, block)
		}
	}

	appendPEM(newCA)
	appendPEM(prevCA)
	if out.Len() > 0 {
		return out.Bytes()
	}
	if parsedAny {
		// All certs were expired; still keep trimmed newCA so callers never get an empty bundle.
		if trimmed := bytes.TrimSpace(newCA); len(trimmed) > 0 {
			return append(append([]byte(nil), trimmed...), '\n')
		}
		return append([]byte(nil), prevCA...)
	}
	prev := bytes.TrimSpace(prevCA)
	cur := bytes.TrimSpace(newCA)
	if len(prev) == 0 {
		return append([]byte(nil), newCA...)
	}
	if len(cur) == 0 {
		return append([]byte(nil), prevCA...)
	}
	if bytes.Equal(prev, cur) || bytes.Contains(cur, prev) {
		return append([]byte(nil), newCA...)
	}
	out.Write(cur)
	out.WriteByte('\n')
	out.Write(prev)
	out.WriteByte('\n')
	return out.Bytes()
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	s, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate serial: %w", err)
	}
	return s, nil
}
