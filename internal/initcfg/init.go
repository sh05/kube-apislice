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

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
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
	}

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
		BaseGroup:        baseGroup,
		CRDs:             crds,
		Kustomize:        kustomize,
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

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
