package doctor

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextfake "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/kube"
)

func checkByName(t *testing.T, rep Report, name string) Check {
	t.Helper()
	for _, c := range rep.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("check %q not found in report: %+v", name, rep.Checks)
	return Check{}
}

func TestDoctorOfflinePassAndInvalidSource(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	fakeLookPath := func(name string) (string, error) {
		return "/usr/local/bin/" + name, nil
	}

	rep := Run(context.Background(), Options{
		SourceDir: srcDir,
		LookPath:  fakeLookPath,
	})
	if !rep.OK {
		t.Fatalf("expected offline doctor OK=true, got:\n%s", FormatText(rep))
	}
	if len(rep.Checks) != 4 {
		t.Fatalf("expected 4 offline checks, got %d", len(rep.Checks))
	}
	if got := FormatMarkdown(rep); !strings.Contains(got, "| `target-config` | `pass` |") {
		t.Fatalf("unexpected markdown output:\n%s", got)
	}

	badRep := Run(context.Background(), Options{
		SourceDir: t.TempDir(),
		LookPath:  func(string) (string, error) { return "", errors.New("not found") },
	})
	if badRep.OK {
		t.Fatalf("expected OK=false for missing apislice.yaml")
	}
	if c := checkByName(t, badRep, "target-config"); c.Status != StatusFail {
		t.Fatalf("expected target-config fail, got %+v", c)
	}
}

func TestDoctorClusterChecks(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	fakeLookPath := func(name string) (string, error) {
		return "/usr/local/bin/" + name, nil
	}

	makeVAPs := func(names ...string) []runtime.Object {
		var out []runtime.Object
		for _, n := range names {
			out = append(out, &admissionregistrationv1.ValidatingAdmissionPolicy{
				ObjectMeta: metav1.ObjectMeta{Name: n},
			})
		}
		return out
	}

	t.Run("all healthy with operator", func(t *testing.T) {
		objs := []runtime.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}},
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: operatorDeploymentName, Namespace: config.PlatformNamespace},
				Status:     appsv1.DeploymentStatus{AvailableReplicas: 1},
			},
		}
		objs = append(objs, makeVAPs(requiredPlatformVAPs...)...)
		clients := &kube.Clients{
			Kube: kubefake.NewClientset(objs...),
			APIExt: apiextfake.NewSimpleClientset(&apiextensionsv1.CustomResourceDefinition{
				ObjectMeta: metav1.ObjectMeta{Name: previewSliceCRDName},
			}),
			Dynamic: dynfake.NewSimpleDynamicClient(runtime.NewScheme()),
		}
		rep := Run(context.Background(), Options{
			SourceDir: srcDir,
			Clients:   clients,
			LookPath:  fakeLookPath,
		})
		if !rep.OK {
			t.Fatalf("expected OK=true, got:\n%s", FormatText(rep))
		}
		if c := checkByName(t, rep, "platform-vaps"); c.Status != StatusPass {
			t.Fatalf("expected platform-vaps pass, got %+v", c)
		}
		if c := checkByName(t, rep, "operator-deployment"); c.Status != StatusPass {
			t.Fatalf("expected operator-deployment pass, got %+v", c)
		}
	})

	t.Run("missing VAP fails", func(t *testing.T) {
		objs := []runtime.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}},
		}
		objs = append(objs, makeVAPs(requiredPlatformVAPs[:3]...)...)
		clients := &kube.Clients{
			Kube:    kubefake.NewClientset(objs...),
			APIExt:  apiextfake.NewSimpleClientset(),
			Dynamic: dynfake.NewSimpleDynamicClient(runtime.NewScheme()),
		}
		rep := Run(context.Background(), Options{
			SourceDir: srcDir,
			Clients:   clients,
			LookPath:  fakeLookPath,
		})
		if rep.OK {
			t.Fatalf("expected OK=false when a required VAP is missing")
		}
		c := checkByName(t, rep, "platform-vaps")
		if c.Status != StatusFail || !strings.Contains(c.Message, "apislice-platform-gc-guard") {
			t.Fatalf("unexpected platform-vaps check: %+v", c)
		}
	})

	t.Run("CLI-only mode warns when operator absent but remains OK", func(t *testing.T) {
		objs := []runtime.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}},
		}
		objs = append(objs, makeVAPs(requiredPlatformVAPs...)...)
		clients := &kube.Clients{
			Kube:    kubefake.NewClientset(objs...),
			APIExt:  apiextfake.NewSimpleClientset(),
			Dynamic: dynfake.NewSimpleDynamicClient(runtime.NewScheme()),
		}
		rep := Run(context.Background(), Options{
			SourceDir: srcDir,
			Clients:   clients,
			LookPath:  fakeLookPath,
		})
		if !rep.OK {
			t.Fatalf("expected OK=true in CLI-only mode, got:\n%s", FormatText(rep))
		}
		if c := checkByName(t, rep, "operator-crd"); c.Status != StatusWarn {
			t.Fatalf("expected operator-crd warn, got %+v", c)
		}
		if c := checkByName(t, rep, "operator-deployment"); c.Status != StatusWarn {
			t.Fatalf("expected operator-deployment warn, got %+v", c)
		}
	})

	t.Run("cert-manager --cert-issuer passes when CRD and ClusterIssuer Ready", func(t *testing.T) {
		objs := []runtime.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}},
		}
		objs = append(objs, makeVAPs(requiredPlatformVAPs...)...)
		listKinds := map[schema.GroupVersionResource]string{
			{Group: "cert-manager.io", Version: "v1", Resource: "clusterissuers"}: "ClusterIssuerList",
		}
		issuerObj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "cert-manager.io/v1",
				"kind":       "ClusterIssuer",
				"metadata":   map[string]any{"name": "staging-ca"},
				"status": map[string]any{
					"conditions": []any{
						map[string]any{"type": "Ready", "status": "True"},
					},
				},
			},
		}
		clients := &kube.Clients{
			Kube: kubefake.NewClientset(objs...),
			APIExt: apiextfake.NewSimpleClientset(&apiextensionsv1.CustomResourceDefinition{
				ObjectMeta: metav1.ObjectMeta{Name: certManagerCRDName},
			}),
			Dynamic: dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, issuerObj),
		}
		rep := Run(context.Background(), Options{
			SourceDir:  srcDir,
			CertIssuer: &config.CertIssuerRef{Name: "staging-ca", Kind: "ClusterIssuer", Group: "cert-manager.io"},
			Clients:    clients,
			LookPath:   fakeLookPath,
		})
		if !rep.OK {
			t.Fatalf("expected OK=true when cert-manager CRD & issuer Ready, got:\n%s", FormatText(rep))
		}
		if c := checkByName(t, rep, "cert-manager-crd"); c.Status != StatusPass {
			t.Fatalf("expected cert-manager-crd pass, got %+v", c)
		}
		if c := checkByName(t, rep, "cert-manager-issuer"); c.Status != StatusPass {
			t.Fatalf("expected cert-manager-issuer pass, got %+v", c)
		}
	})

	t.Run("cert-manager --cert-issuer fails when CRD or ClusterIssuer missing", func(t *testing.T) {
		objs := []runtime.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}},
		}
		objs = append(objs, makeVAPs(requiredPlatformVAPs...)...)
		listKinds := map[schema.GroupVersionResource]string{
			{Group: "cert-manager.io", Version: "v1", Resource: "clusterissuers"}: "ClusterIssuerList",
		}
		clients := &kube.Clients{
			Kube:    kubefake.NewClientset(objs...),
			APIExt:  apiextfake.NewSimpleClientset(),
			Dynamic: dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds),
		}
		rep := Run(context.Background(), Options{
			SourceDir:  srcDir,
			CertIssuer: &config.CertIssuerRef{Name: "missing-ca", Kind: "ClusterIssuer", Group: "cert-manager.io"},
			Clients:    clients,
			LookPath:   fakeLookPath,
		})
		if rep.OK {
			t.Fatal("expected OK=false when cert-manager CRD and issuer are missing")
		}
		if c := checkByName(t, rep, "cert-manager-crd"); c.Status != StatusFail {
			t.Fatalf("expected cert-manager-crd fail, got %+v", c)
		}
		if c := checkByName(t, rep, "cert-manager-issuer"); c.Status != StatusFail {
			t.Fatalf("expected cert-manager-issuer fail, got %+v", c)
		}
	})

	t.Run("custom PlatformNamespace and ClusterIssuer Ready=Unknown warn", func(t *testing.T) {
		objs := []runtime.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "custom-platform"}},
		}
		objs = append(objs, makeVAPs(requiredPlatformVAPs...)...)
		listKinds := map[schema.GroupVersionResource]string{
			{Group: "cert-manager.io", Version: "v1", Resource: "clusterissuers"}: "ClusterIssuerList",
		}
		issuerObj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "cert-manager.io/v1",
				"kind":       "ClusterIssuer",
				"metadata":   map[string]any{"name": "pending-ca"},
				"status": map[string]any{
					"conditions": []any{
						map[string]any{"type": "Ready", "status": "Unknown"},
					},
				},
			},
		}
		clients := &kube.Clients{
			Kube: kubefake.NewClientset(objs...),
			APIExt: apiextfake.NewSimpleClientset(&apiextensionsv1.CustomResourceDefinition{
				ObjectMeta: metav1.ObjectMeta{Name: certManagerCRDName},
			}),
			Dynamic: dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, issuerObj),
		}
		rep := Run(context.Background(), Options{
			SourceDir:         srcDir,
			PlatformNamespace: "custom-platform",
			CertIssuer:        &config.CertIssuerRef{Name: "pending-ca", Kind: "ClusterIssuer", Group: "cert-manager.io"},
			Clients:           clients,
			LookPath:          fakeLookPath,
		})
		if c := checkByName(t, rep, "platform-namespace"); c.Status != StatusPass || !strings.Contains(c.Message, "custom-platform") {
			t.Fatalf("expected platform-namespace pass for custom-platform, got %+v", c)
		}
		if c := checkByName(t, rep, "cert-manager-issuer"); c.Status != StatusWarn {
			t.Fatalf("expected cert-manager-issuer warn on Ready=Unknown, got %+v", c)
		}
	})
}
