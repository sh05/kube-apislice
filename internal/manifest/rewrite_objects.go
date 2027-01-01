package manifest

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sh05/kube-apislice/internal/config"
)

// rewriteLoadedArtifacts rewrites CRD groups/names, ClusterRole apiGroups, and webhook names/rules
// in-memory for manifest-only group isolation while strictly preserving webhook clientConfig.service.path
// so pre-built binaries with hardcoded HTTP handler routes continue to function.
func rewriteLoadedArtifacts(art *loadedArtifacts, gm config.GroupMap) {
	if art == nil || gm.Len() == 0 {
		return
	}
	pairs := gm.PairsLongestFirst()

	for _, crd := range art.CRDs {
		if crd == nil || !gm.HasBaseGroup(crd.Spec.Group) {
			continue
		}
		tg := gm.TargetGroupFor(crd.Spec.Group)
		crd.Spec.Group = tg
		if crd.Spec.Names.Plural != "" {
			crd.Name = config.PreviewCRDName(crd.Spec.Names.Plural, tg)
		}
	}

	if art.ClusterRole != nil {
		for i := range art.ClusterRole.Rules {
			for j, g := range art.ClusterRole.Rules[i].APIGroups {
				if gm.HasBaseGroup(g) {
					art.ClusterRole.Rules[i].APIGroups[j] = gm.TargetGroupFor(g)
				}
			}
		}
	}

	if art.ValidatingWebhook != nil {
		for i := range art.ValidatingWebhook.Webhooks {
			wh := &art.ValidatingWebhook.Webhooks[i]
			wh.Name = replaceGroupsLongestFirst(wh.Name, pairs)
			for j := range wh.Rules {
				for k, g := range wh.Rules[j].APIGroups {
					if gm.HasBaseGroup(g) {
						wh.Rules[j].APIGroups[k] = gm.TargetGroupFor(g)
					}
				}
			}
			// Intentionally preserve wh.ClientConfig.Service.Path for pre-built operators.
		}
	}

	if art.MutatingWebhook != nil {
		for i := range art.MutatingWebhook.Webhooks {
			wh := &art.MutatingWebhook.Webhooks[i]
			wh.Name = replaceGroupsLongestFirst(wh.Name, pairs)
			for j := range wh.Rules {
				for k, g := range wh.Rules[j].APIGroups {
					if gm.HasBaseGroup(g) {
						wh.Rules[j].APIGroups[k] = gm.TargetGroupFor(g)
					}
				}
			}
			// Intentionally preserve wh.ClientConfig.Service.Path for pre-built operators.
		}
	}
}

func rewriteSampleCRs(samples []*unstructured.Unstructured, gm config.GroupMap) {
	if gm.Len() == 0 {
		return
	}
	for _, s := range samples {
		if s == nil {
			continue
		}
		gvk := s.GroupVersionKind()
		if gvk.Group == "" || !gm.HasBaseGroup(gvk.Group) {
			continue
		}
		s.SetAPIVersion(gm.TargetGroupFor(gvk.Group) + "/" + gvk.Version)
	}
}

func replaceGroupsLongestFirst(s string, pairs []config.GroupPair) string {
	out := replaceGroupForm(s, pairs, false)
	return replaceGroupForm(out, pairs, true)
}

func replaceGroupForm(s string, pairs []config.GroupPair, dashed bool) string {
	type item struct {
		base        string
		target      string
		placeholder string
	}
	items := make([]item, len(pairs))
	for i, p := range pairs {
		b, t := p.BaseGroup, p.TargetGroup
		if dashed {
			b = config.GroupDashed(b)
			t = config.GroupDashed(t)
		}
		items[i] = item{
			base:        b,
			target:      t,
			placeholder: fmt.Sprintf("\x00__APISLICE_TGT_%d__\x00", i),
		}
	}
	out := s
	for _, it := range items {
		if it.target != "" {
			out = strings.ReplaceAll(out, it.target, it.placeholder)
		}
	}
	for _, it := range items {
		if it.base != "" {
			out = strings.ReplaceAll(out, it.base, it.placeholder)
		}
	}
	for _, it := range items {
		if it.target != "" {
			out = strings.ReplaceAll(out, it.placeholder, it.target)
		}
	}
	return out
}
