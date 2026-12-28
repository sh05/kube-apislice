package config

import (
	"strings"
	"testing"
)

func FuzzValidatePreviewID(f *testing.F) {
	for _, seed := range []string{
		"pr-1",
		"pr-a",
		"main",
		"system",
		"default",
		"",
		"UPPER",
		"a-very-long-preview-id-over-20-chars",
		"-leading-dash",
		"trailing-dash-",
		"bad/slash",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, id string) {
		if err := ValidatePreviewID(id); err == nil {
			if len(id) < 1 || len(id) > 20 {
				t.Fatalf("accepted out-of-range preview ID %q (len=%d)", id, len(id))
			}
			sysNS := SystemNamespace(id)
			prefix := NamespacePrefix(id)
			if !strings.HasPrefix(sysNS, prefix) {
				t.Fatalf("SystemNamespace(%q)=%q does not start with prefix %q", id, sysNS, prefix)
			}
		}
	})
}

func FuzzParseCertIssuerFlag(f *testing.F) {
	for _, seed := range []string{
		"",
		"staging-ca",
		"ClusterIssuer/ca",
		"Issuer/ns-ca",
		"clusterissuer/lower-ca",
		"Secret/bad",
		"a/b/c",
		"ClusterIssuer/",
		"ClusterIssuer/INVALID_NAME",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		ref, err := ParseCertIssuerFlag(raw)
		if err == nil && ref != nil {
			if verr := ValidateCertIssuerRef(ref); verr != nil {
				t.Fatalf("ParseCertIssuerFlag(%q) returned invalid ref %+v: %v", raw, ref, verr)
			}
		}
	})
}
