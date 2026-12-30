package initcfg

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/sh05/kube-apislice/internal/config"
)

const schemaHeader = "# yaml-language-server: $schema=https://raw.githubusercontent.com/sh05/kube-apislice/main/schemas/apislice.schema.json\n"

// Options configures apislice.yaml scaffolding from an existing operator repository.
type Options struct {
	SourceDir string
	Name      string
}

// Generate inspects CRDs, Kustomize directories, and Go reference files in opts.SourceDir
// and returns a validated TargetConfig plus ready-to-write apislice.yaml bytes.
func Generate(opts Options) (*config.TargetConfig, []byte, error) {
	sourceDir := opts.SourceDir
	if strings.TrimSpace(sourceDir) == "" {
		sourceDir = "."
	}
	absSource, err := filepath.Abs(sourceDir)
	if err != nil {
		return nil, nil, err
	}

	crdDir := filepath.Join(absSource, "config", "crd", "bases")
	crds, baseGroup, err := discoverCRDs(crdDir)
	if err != nil {
		return nil, nil, err
	}

	goRefs, err := discoverGoReferenceFiles(absSource, baseGroup)
	if err != nil {
		return nil, nil, err
	}
	if len(goRefs) == 0 {
		return nil, nil, fmt.Errorf("no Go files referencing API group %q found in %s", baseGroup, absSource)
	}

	kustomize := &config.KustomizeConfig{
		CRDBasesDir: "config/crd/bases",
	}
	if fileExists(filepath.Join(absSource, "config", "apislice", "kustomization.yaml")) {
		kustomize.Overlay = "config/apislice"
	}
	if fileExists(filepath.Join(absSource, "config", "rbac", "role.yaml")) {
		kustomize.RBACFile = "config/rbac/role.yaml"
	}
	if fileExists(filepath.Join(absSource, "config", "webhook", "manifests.yaml")) {
		kustomize.WebhookFile = "config/webhook/manifests.yaml"
	}
	if dirExists(filepath.Join(absSource, "config", "samples")) {
		kustomize.SamplesDir = "config/samples"
		applySampleProbeSpecs(filepath.Join(absSource, "config", "samples"), baseGroup, crds)
	}

	cgCfg := discoverControllerGen(absSource, kustomize.RBACFile)
	opCfg := discoverOperatorConfig(absSource)

	var manifestDirs []string
	for _, rel := range []string{
		"config/crd/bases",
		"config/rbac",
		"config/webhook",
		"config/samples",
		"config/apislice",
	} {
		if dirExists(filepath.Join(absSource, filepath.FromSlash(rel))) {
			manifestDirs = append(manifestDirs, rel)
		}
	}
	if len(manifestDirs) == 0 {
		manifestDirs = []string{"config/crd/bases"}
	}

	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = filepath.Base(absSource)
	}

	cfg := &config.TargetConfig{
		APIVersion:       "apislice.sh05.dev/v1alpha1",
		Kind:             "SliceConfig",
		Name:             name,
		DefaultMode:      config.ModeGroup,
		BaseGroup:        baseGroup,
		CRDs:             crds,
		Kustomize:        kustomize,
		ControllerGen:    cgCfg,
		Operator:         opCfg,
		GoReferenceFiles: goRefs,
		ManifestDirs:     manifestDirs,
		APIDiffPaths:     []string{"api/", "config/crd/"},
	}
	if err := cfg.Validate(); err != nil {
		return nil, nil, fmt.Errorf("generated config is invalid: %w", err)
	}

	raw, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal apislice.yaml: %w", err)
	}
	out := append([]byte(schemaHeader), raw...)
	return cfg, out, nil
}

func discoverCRDs(crdDir string) ([]config.CRDConfig, string, error) {
	entries, err := os.ReadDir(crdDir)
	if err != nil {
		return nil, "", fmt.Errorf("read CRD directory %s: %w", crdDir, err)
	}

	var crds []config.CRDConfig
	groups := map[string]bool{}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(crdDir, name))
		if err != nil {
			return nil, "", err
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
		for {
			var crd apiextensionsv1.CustomResourceDefinition
			err := dec.Decode(&crd)
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, "", fmt.Errorf("decode %s: %w", name, err)
			}
			if crd.Kind != "CustomResourceDefinition" || crd.Spec.Group == "" {
				continue
			}
			groups[crd.Spec.Group] = true

			var versions []string
			storageVer := ""
			for _, v := range crd.Spec.Versions {
				if v.Name == "" {
					continue
				}
				versions = append(versions, v.Name)
				if v.Storage {
					storageVer = v.Name
				}
			}
			if storageVer == "" && len(versions) > 0 {
				storageVer = versions[0]
			}
			convEnabled := crd.Spec.Conversion != nil && crd.Spec.Conversion.Strategy == apiextensionsv1.WebhookConverter
			crds = append(crds, config.CRDConfig{
				Kind:           crd.Spec.Names.Kind,
				Plural:         crd.Spec.Names.Plural,
				Versions:       versions,
				StorageVersion: storageVer,
				Conversion:     convEnabled,
			})
		}
	}

	if len(crds) == 0 {
		return nil, "", fmt.Errorf("no CustomResourceDefinition manifests found in %s", crdDir)
	}
	if len(groups) > 1 {
		var list []string
		for g := range groups {
			list = append(list, g)
		}
		sort.Strings(list)
		return nil, "", fmt.Errorf("multiple API groups found in %s: %v (expected a single baseGroup)", crdDir, list)
	}

	sort.Slice(crds, func(i, j int) bool {
		return crds[i].Plural < crds[j].Plural
	})
	var baseGroup string
	for g := range groups {
		baseGroup = g
	}
	return crds, baseGroup, nil
}

func discoverGoReferenceFiles(absSource, baseGroup string) ([]string, error) {
	dashed := config.GroupDashed(baseGroup)
	skipDirs := map[string]bool{
		".git":   true,
		"vendor": true,
		"bin":    true,
		".tmp":   true,
	}

	var refs []string
	err := filepath.WalkDir(absSource, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "zz_generated.") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(data)
		if strings.Contains(text, baseGroup) || strings.Contains(text, dashed) {
			rel, err := filepath.Rel(absSource, path)
			if err != nil {
				return err
			}
			refs = append(refs, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(refs)
	return refs, nil
}

func discoverControllerGen(absSource, rbacRel string) *config.ControllerGenConfig {
	roleName := "manager-role"
	if rbacRel != "" {
		if raw, err := os.ReadFile(filepath.Join(absSource, filepath.FromSlash(rbacRel))); err == nil {
			var cr rbacv1.ClusterRole
			if yaml.Unmarshal(raw, &cr) == nil && strings.TrimSpace(cr.Name) != "" {
				roleName = strings.TrimSpace(cr.Name)
			}
		}
	}
	internalPaths := "./..."
	switch {
	case dirExists(filepath.Join(absSource, "internal")):
		internalPaths = "./internal/..."
	case dirExists(filepath.Join(absSource, "controllers")):
		internalPaths = "./controllers/..."
	}
	return &config.ControllerGenConfig{
		APIPaths:      "./api/...",
		InternalPaths: internalPaths,
		RBACRoleName:  roleName,
	}
}

func discoverOperatorConfig(absSource string) *config.OperatorConfig {
	mgrPath := filepath.Join(absSource, "config", "manager", "manager.yaml")
	raw, err := os.ReadFile(mgrPath)
	if err != nil {
		return nil
	}
	var op config.OperatorConfig
	found := false
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for {
		var m map[string]any
		err := dec.Decode(&m)
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		if len(m) == 0 {
			continue
		}
		b, err := yaml.Marshal(m)
		if err != nil {
			continue
		}
		u := unstructured.Unstructured{Object: m}
		switch u.GetKind() {
		case "Deployment":
			var dep appsv1.Deployment
			if yaml.Unmarshal(b, &dep) == nil && dep.Name != "" {
				op.DeploymentName = dep.Name
				found = true
				if dep.Spec.Template.Spec.ServiceAccountName != "" {
					op.ServiceAccountName = dep.Spec.Template.Spec.ServiceAccountName
				}
			}
		case "ServiceAccount":
			var sa corev1.ServiceAccount
			if yaml.Unmarshal(b, &sa) == nil && sa.Name != "" && op.ServiceAccountName == "" {
				op.ServiceAccountName = sa.Name
				found = true
			}
		case "Service":
			var svc corev1.Service
			if yaml.Unmarshal(b, &svc) == nil && svc.Name != "" && op.WebhookServiceName == "" {
				op.WebhookServiceName = svc.Name
				found = true
			}
		}
	}
	if !found {
		return nil
	}
	return &op
}

func applySampleProbeSpecs(sampleDir, baseGroup string, crds []config.CRDConfig) {
	entries, err := os.ReadDir(sampleDir)
	if err != nil {
		return
	}
	idxByKind := map[string]int{}
	for i, c := range crds {
		idxByKind[c.Kind] = i
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && (strings.HasSuffix(e.Name(), ".yaml") || strings.HasSuffix(e.Name(), ".yml")) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(sampleDir, name))
		if err != nil {
			continue
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
		for {
			var m map[string]any
			err := dec.Decode(&m)
			if err == io.EOF {
				break
			}
			if err != nil {
				break
			}
			if len(m) == 0 {
				continue
			}
			u := unstructured.Unstructured{Object: m}
			if u.GroupVersionKind().Group != baseGroup {
				continue
			}
			idx, ok := idxByKind[u.GetKind()]
			if !ok || len(crds[idx].ProbeSpec) > 0 {
				continue
			}
			if spec, ok := m["spec"].(map[string]any); ok && len(spec) > 0 {
				crds[idx].ProbeSpec = spec
			}
		}
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
