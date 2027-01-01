package manifest

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/sh05/kube-apislice/internal/config"
)

var protectedTransformNamespaces = map[string]bool{
	"default":         true,
	"kube-system":     true,
	"kube-public":     true,
	"kube-node-lease": true,
	"apislice-system": true,
}

// TransformCROptions configures offline rewriting of raw CR YAML streams for a slice.
type TransformCROptions struct {
	PreviewID        string
	Mode             config.SliceMode
	GroupMap         config.GroupMap
	PrefixNamespaces bool
	NamespaceMap     map[string]string
}

// TransformCRYAML rewrites a multi-document YAML stream of custom resources (and optional Namespaces)
// for a target slice:
// - In ModeGroup: rewrites matching apiVersion groups to their isolated target groups.
// - In ModeShard: attaches apislice.sh05.dev/preview-id=<id> label to matching CRs.
// - Optionally remaps namespace names via NamespaceMap or PrefixNamespaces (skipping protected system namespaces).
func TransformCRYAML(rawYAML []byte, opts TransformCROptions) ([]byte, error) {
	if err := config.ValidatePreviewID(opts.PreviewID); err != nil {
		return nil, err
	}
	mode := opts.Mode
	if mode == "" || mode == config.ModeAuto {
		mode = config.ModeGroup
	}
	if mode != config.ModeGroup && mode != config.ModeShard {
		return nil, fmt.Errorf("invalid transform mode %q (must be group or shard)", opts.Mode)
	}
	if opts.GroupMap.Len() == 0 {
		return nil, fmt.Errorf("at least one API group is required for transform-cr")
	}

	prefix := config.NamespacePrefix(opts.PreviewID)
	remapNS := func(orig string) string {
		if orig == "" {
			return orig
		}
		if opts.NamespaceMap != nil {
			if mapped, ok := opts.NamespaceMap[orig]; ok && strings.TrimSpace(mapped) != "" {
				return strings.TrimSpace(mapped)
			}
		}
		if opts.PrefixNamespaces && !protectedTransformNamespaces[orig] && !strings.HasPrefix(orig, prefix) {
			return prefix + orig
		}
		return orig
	}

	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(rawYAML), 4096)
	var outDocs [][]byte
	for {
		var m map[string]any
		err := dec.Decode(&m)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decode input YAML: %w", err)
		}
		if len(m) == 0 {
			continue
		}
		u := &unstructured.Unstructured{Object: m}
		if u.GetKind() == "Namespace" {
			if name := u.GetName(); name != "" {
				u.SetName(remapNS(name))
			}
		} else if ns := u.GetNamespace(); ns != "" {
			u.SetNamespace(remapNS(ns))
		}

		gvk := u.GroupVersionKind()
		if gvk.Group != "" && opts.GroupMap.HasBaseGroup(gvk.Group) {
			if mode == config.ModeGroup {
				u.SetAPIVersion(opts.GroupMap.TargetGroupFor(gvk.Group) + "/" + gvk.Version)
			} else {
				labels := u.GetLabels()
				if labels == nil {
					labels = map[string]string{}
				}
				labels[config.LabelPreviewID] = opts.PreviewID
				u.SetLabels(labels)
			}
		}

		docBytes, err := yaml.Marshal(u.Object)
		if err != nil {
			return nil, fmt.Errorf("marshal transformed document: %w", err)
		}
		outDocs = append(outDocs, docBytes)
	}

	var buf bytes.Buffer
	for i, d := range outDocs {
		if i > 0 {
			buf.WriteString("---\n")
		}
		buf.Write(d)
	}
	return buf.Bytes(), nil
}
