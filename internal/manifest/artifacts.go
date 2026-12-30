package manifest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/sh05/kube-apislice/internal/config"
)

type loadedArtifacts struct {
	CRDs              []*apiextensionsv1.CustomResourceDefinition
	ClusterRole       *rbacv1.ClusterRole
	ServiceAccount    *corev1.ServiceAccount
	Deployment        *appsv1.Deployment
	Service           *corev1.Service
	ValidatingWebhook *admissionregistrationv1.ValidatingWebhookConfiguration
	MutatingWebhook   *admissionregistrationv1.MutatingWebhookConfiguration
}

// BuildBundle constructs a multi-tenant, ApplySet-labeled, VAP-fenced preview Bundle.
// In ModeGroup it isolates all CRDs under <previewID>.<baseGroup>.
// In ModeShard it omits shared CRDs and locks webhooks + samples with apislice.sh05.dev/preview-id.

func loadArtifacts(ctx context.Context, rootDir string, target *config.TargetConfig) (*loadedArtifacts, error) {
	if overlay := target.KustomizeOverlay(); overlay != "" {
		overlayDir := filepath.Join(rootDir, overlay)
		info, err := os.Stat(overlayDir)
		if err != nil {
			return nil, fmt.Errorf("configured kustomize overlay %q not accessible: %w", overlay, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("configured kustomize overlay %q is not a directory", overlay)
		}
		return loadArtifactsFromKustomize(ctx, overlayDir)
	}
	return loadArtifactsFromFiles(rootDir, target)
}

func loadArtifactsFromKustomize(ctx context.Context, overlayDir string) (*loadedArtifacts, error) {
	raw, err := BuildKustomize(ctx, overlayDir)
	if err != nil {
		return nil, err
	}
	return decodeArtifactsYAML(raw, overlayDir, false)
}

func decodeArtifactsYAML(raw []byte, source string, strictBundle bool) (*loadedArtifacts, error) {
	art := &loadedArtifacts{}
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for {
		var m map[string]any
		err := dec.Decode(&m)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decode manifests from %s: %w", source, err)
		}
		if len(m) == 0 {
			continue
		}
		docBytes, err := yaml.Marshal(m)
		if err != nil {
			return nil, err
		}
		u := &unstructured.Unstructured{Object: m}
		switch u.GetKind() {
		case "CustomResourceDefinition":
			var crd apiextensionsv1.CustomResourceDefinition
			if err := yaml.Unmarshal(docBytes, &crd); err != nil {
				return nil, fmt.Errorf("parse CRD from %s: %w", source, err)
			}
			crd.TypeMeta = metav1.TypeMeta{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition"}
			art.CRDs = append(art.CRDs, &crd)
		case "ClusterRole":
			var cr rbacv1.ClusterRole
			if err := yaml.Unmarshal(docBytes, &cr); err != nil {
				return nil, fmt.Errorf("parse ClusterRole from %s: %w", source, err)
			}
			if art.ClusterRole == nil {
				art.ClusterRole = &cr
			} else {
				art.ClusterRole.Rules = append(art.ClusterRole.Rules, cr.Rules...)
			}
		case "ServiceAccount":
			var sa corev1.ServiceAccount
			if err := yaml.Unmarshal(docBytes, &sa); err != nil {
				return nil, fmt.Errorf("parse ServiceAccount from %s: %w", source, err)
			}
			art.ServiceAccount = &sa
		case "Deployment":
			var dep appsv1.Deployment
			if err := yaml.Unmarshal(docBytes, &dep); err != nil {
				return nil, fmt.Errorf("parse Deployment from %s: %w", source, err)
			}
			art.Deployment = &dep
		case "Service":
			var svc corev1.Service
			if err := yaml.Unmarshal(docBytes, &svc); err != nil {
				return nil, fmt.Errorf("parse Service from %s: %w", source, err)
			}
			art.Service = &svc
		case "ValidatingWebhookConfiguration":
			var vwc admissionregistrationv1.ValidatingWebhookConfiguration
			if err := yaml.Unmarshal(docBytes, &vwc); err != nil {
				return nil, fmt.Errorf("parse ValidatingWebhookConfiguration from %s: %w", source, err)
			}
			if art.ValidatingWebhook == nil {
				art.ValidatingWebhook = &vwc
			} else {
				art.ValidatingWebhook.Webhooks = append(art.ValidatingWebhook.Webhooks, vwc.Webhooks...)
			}
		case "MutatingWebhookConfiguration":
			var mwc admissionregistrationv1.MutatingWebhookConfiguration
			if err := yaml.Unmarshal(docBytes, &mwc); err != nil {
				return nil, fmt.Errorf("parse MutatingWebhookConfiguration from %s: %w", source, err)
			}
			if art.MutatingWebhook == nil {
				art.MutatingWebhook = &mwc
			} else {
				art.MutatingWebhook.Webhooks = append(art.MutatingWebhook.Webhooks, mwc.Webhooks...)
			}
		default:
			if !strictBundle {
				switch u.GetKind() {
				case "Namespace", "ClusterRoleBinding", "Role", "RoleBinding", "ConfigMap", "ServiceMonitor", "PodDisruptionBudget", "NetworkPolicy", "Secret":
					continue
				}
			}
			return nil, fmt.Errorf("unsupported resource kind %q (%s) in %s", u.GetKind(), u.GetName(), source)
		}
	}
	sort.Slice(art.CRDs, func(i, j int) bool {
		return art.CRDs[i].Name < art.CRDs[j].Name
	})
	if art.ClusterRole == nil && !strings.HasSuffix(source, "manager.yaml") {
		return nil, fmt.Errorf("%s did not produce a ClusterRole", source)
	}
	return art, nil
}

func loadArtifactsFromFiles(rootDir string, target *config.TargetConfig) (*loadedArtifacts, error) {
	art := &loadedArtifacts{}
	crdDir := filepath.Join(rootDir, target.CRDBasesDir())
	entries, err := os.ReadDir(crdDir)
	if err != nil {
		return nil, fmt.Errorf("read CRD dir %s: %w", crdDir, err)
	}
	for _, e := range entries {
		if e.IsDir() || (!strings.HasSuffix(e.Name(), ".yaml") && !strings.HasSuffix(e.Name(), ".yml")) {
			continue
		}
		crd, err := loadCRD(filepath.Join(crdDir, e.Name()))
		if err != nil {
			return nil, err
		}
		art.CRDs = append(art.CRDs, crd)
	}
	sort.Slice(art.CRDs, func(i, j int) bool {
		return art.CRDs[i].Name < art.CRDs[j].Name
	})

	cr, err := loadClusterRole(filepath.Join(rootDir, target.RBACFile()))
	if err != nil {
		return nil, err
	}
	art.ClusterRole = cr

	whPath := filepath.Join(rootDir, target.WebhookFile())
	if raw, err := os.ReadFile(whPath); err == nil {
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
		for {
			var m map[string]any
			err := dec.Decode(&m)
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("parse webhook manifest %s: %w", whPath, err)
			}
			if len(m) == 0 {
				continue
			}
			docBytes, err := yaml.Marshal(m)
			if err != nil {
				return nil, err
			}
			u := &unstructured.Unstructured{Object: m}
			switch u.GetKind() {
			case "ValidatingWebhookConfiguration":
				var vwc admissionregistrationv1.ValidatingWebhookConfiguration
				if err := yaml.Unmarshal(docBytes, &vwc); err != nil {
					return nil, err
				}
				if art.ValidatingWebhook == nil {
					art.ValidatingWebhook = &vwc
				} else {
					art.ValidatingWebhook.Webhooks = append(art.ValidatingWebhook.Webhooks, vwc.Webhooks...)
				}
			case "MutatingWebhookConfiguration":
				var mwc admissionregistrationv1.MutatingWebhookConfiguration
				if err := yaml.Unmarshal(docBytes, &mwc); err != nil {
					return nil, err
				}
				if art.MutatingWebhook == nil {
					art.MutatingWebhook = &mwc
				} else {
					art.MutatingWebhook.Webhooks = append(art.MutatingWebhook.Webhooks, mwc.Webhooks...)
				}
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read webhook manifest %s: %w", whPath, err)
	}
	mgrPath := filepath.Join(rootDir, "config", "manager", "manager.yaml")
	if raw, err := os.ReadFile(mgrPath); err == nil {
		mgrArt, parseErr := decodeArtifactsYAML(raw, mgrPath, false)
		if parseErr != nil {
			return nil, parseErr
		}
		if art.Deployment == nil && mgrArt.Deployment != nil {
			art.Deployment = mgrArt.Deployment
		}
		if art.ServiceAccount == nil && mgrArt.ServiceAccount != nil {
			art.ServiceAccount = mgrArt.ServiceAccount
		}
		if art.Service == nil && mgrArt.Service != nil {
			art.Service = mgrArt.Service
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read manager manifest %s: %w", mgrPath, err)
	}
	return art, nil
}


func loadCRD(path string) (*apiextensionsv1.CustomResourceDefinition, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read CRD %s: %w", path, err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(data, &crd); err != nil {
		return nil, fmt.Errorf("parse CRD %s: %w", path, err)
	}
	crd.TypeMeta = metav1.TypeMeta{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition"}
	return &crd, nil
}

func loadClusterRole(path string) (*rbacv1.ClusterRole, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read RBAC %s: %w", path, err)
	}
	var cr rbacv1.ClusterRole
	if err := yaml.Unmarshal(data, &cr); err != nil {
		return nil, fmt.Errorf("parse RBAC %s: %w", path, err)
	}
	return &cr, nil
}


func loadSamples(sampleDir, namespace string) ([]*unstructured.Unstructured, error) {
	entries, err := os.ReadDir(sampleDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && (strings.HasSuffix(e.Name(), ".yaml") || strings.HasSuffix(e.Name(), ".yml")) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	var samples []*unstructured.Unstructured
	for _, n := range names {
		data, err := os.ReadFile(filepath.Join(sampleDir, n))
		if err != nil {
			return nil, err
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
		for {
			var m map[string]any
			err := dec.Decode(&m)
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("parse sample %s: %w", n, err)
			}
			if len(m) == 0 {
				continue
			}
			u := &unstructured.Unstructured{Object: m}
			u.SetNamespace(namespace)
			samples = append(samples, u)
		}
	}
	return samples, nil
}

func mergeMaps(a, b map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
