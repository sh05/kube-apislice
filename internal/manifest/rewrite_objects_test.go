package manifest

import (
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sh05/kube-apislice/internal/config"
)

func TestRewriteLoadedArtifactsPreservesWebhookPath(t *testing.T) {
	gm := config.NewGroupMap("pr-mo", config.ModeGroup, []string{"apps.spoke.example.io", "sub.apps.spoke.example.io"})
	whPath := "/validate-apps-spoke-example-io-v1alpha1-spokeapp"
	subWHPath := "/validate-sub-apps-spoke-example-io-v1alpha1-subapp"
	art := &loadedArtifacts{
		CRDs: []*apiextensionsv1.CustomResourceDefinition{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "spokeapps.apps.spoke.example.io"},
				Spec: apiextensionsv1.CustomResourceDefinitionSpec{
					Group: "apps.spoke.example.io",
					Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: "spokeapps"},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "subapps.sub.apps.spoke.example.io"},
				Spec: apiextensionsv1.CustomResourceDefinitionSpec{
					Group: "sub.apps.spoke.example.io",
					Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: "subapps"},
				},
			},
		},
		ClusterRole: &rbacv1.ClusterRole{
			Rules: []rbacv1.PolicyRule{
				{APIGroups: []string{"apps.spoke.example.io", "sub.apps.spoke.example.io", ""}, Resources: []string{"spokeapps"}, Verbs: []string{"get"}},
			},
		},
		ValidatingWebhook: &admissionregistrationv1.ValidatingWebhookConfiguration{
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "vspokeapp.apps.spoke.example.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{Name: "wh", Namespace: "sys", Path: &whPath},
					},
					Rules: []admissionregistrationv1.RuleWithOperations{
						{Rule: admissionregistrationv1.Rule{APIGroups: []string{"apps.spoke.example.io"}}},
					},
				},
				{
					Name: "vsubapp.sub.apps.spoke.example.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{Name: "wh", Namespace: "sys", Path: &subWHPath},
					},
					Rules: []admissionregistrationv1.RuleWithOperations{
						{Rule: admissionregistrationv1.Rule{APIGroups: []string{"sub.apps.spoke.example.io"}}},
					},
				},
			},
		},
	}

	rewriteLoadedArtifacts(art, gm)

	if art.CRDs[0].Spec.Group != "pr-mo.apps.spoke.example.io" || art.CRDs[0].Name != "spokeapps.pr-mo.apps.spoke.example.io" {
		t.Fatalf("unexpected CRD[0]: %+v", art.CRDs[0])
	}
	if art.CRDs[1].Spec.Group != "pr-mo.sub.apps.spoke.example.io" || art.CRDs[1].Name != "subapps.pr-mo.sub.apps.spoke.example.io" {
		t.Fatalf("unexpected CRD[1]: %+v", art.CRDs[1])
	}
	gotGroups := art.ClusterRole.Rules[0].APIGroups
	if gotGroups[0] != "pr-mo.apps.spoke.example.io" || gotGroups[1] != "pr-mo.sub.apps.spoke.example.io" || gotGroups[2] != "" {
		t.Fatalf("unexpected ClusterRole apiGroups: %v", gotGroups)
	}
	if art.ValidatingWebhook.Webhooks[0].Name != "vspokeapp.pr-mo.apps.spoke.example.io" {
		t.Fatalf("unexpected webhook[0] name: %s", art.ValidatingWebhook.Webhooks[0].Name)
	}
	if art.ValidatingWebhook.Webhooks[1].Name != "vsubapp.pr-mo.sub.apps.spoke.example.io" {
		t.Fatalf("unexpected webhook[1] name: %s", art.ValidatingWebhook.Webhooks[1].Name)
	}
	if *art.ValidatingWebhook.Webhooks[0].ClientConfig.Service.Path != whPath || *art.ValidatingWebhook.Webhooks[1].ClientConfig.Service.Path != subWHPath {
		t.Fatalf("webhook paths must be strictly preserved")
	}
	if art.ValidatingWebhook.Webhooks[0].Rules[0].APIGroups[0] != "pr-mo.apps.spoke.example.io" {
		t.Fatalf("unexpected webhook[0] rule apiGroup: %v", art.ValidatingWebhook.Webhooks[0].Rules[0].APIGroups)
	}

	samples := []*unstructured.Unstructured{
		{Object: map[string]any{"apiVersion": "apps.spoke.example.io/v1alpha1", "kind": "SpokeApp"}},
		{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap"}},
	}
	rewriteSampleCRs(samples, gm)
	if samples[0].GetAPIVersion() != "pr-mo.apps.spoke.example.io/v1alpha1" || samples[1].GetAPIVersion() != "v1" {
		t.Fatalf("unexpected rewritten sample apiVersions: %s, %s", samples[0].GetAPIVersion(), samples[1].GetAPIVersion())
	}
}

func TestTransformCRYAML(t *testing.T) {
	gmGroup := config.NewGroupMap("pr-tx", config.ModeGroup, []string{"apps.spoke.example.io", "net.spoke.example.io"})
	raw := `apiVersion: v1
kind: Namespace
metadata:
  name: team-alpha
---
apiVersion: v1
kind: Namespace
metadata:
  name: kube-system
---
apiVersion: apps.spoke.example.io/v1alpha1
kind: SpokeApp
metadata:
  name: a1
  namespace: team-alpha
spec:
  message: hi
---
apiVersion: net.spoke.example.io/v1alpha1
kind: SpokeRoute
metadata:
  name: r1
  namespace: custom-ns
spec:
  host: a1.example
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: cm1
  namespace: kube-system
`
	outGroup, err := TransformCRYAML([]byte(raw), TransformCROptions{
		PreviewID:        "pr-tx",
		Mode:             config.ModeGroup,
		GroupMap:         gmGroup,
		PrefixNamespaces: true,
		NamespaceMap:     map[string]string{"custom-ns": "mapped-ns"},
	})
	if err != nil {
		t.Fatalf("TransformCRYAML group: %v", err)
	}
	text := string(outGroup)
	for _, want := range []string{
		"name: as-pr-tx-team-alpha",
		"name: kube-system",
		"apiVersion: pr-tx.apps.spoke.example.io/v1alpha1",
		"namespace: as-pr-tx-team-alpha",
		"apiVersion: pr-tx.net.spoke.example.io/v1alpha1",
		"namespace: mapped-ns",
		"namespace: kube-system",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("group transform missing %q:\n%s", want, text)
		}
	}

	gmShard := config.NewGroupMap("pr-tx", config.ModeShard, []string{"apps.spoke.example.io"})
	outShard, err := TransformCRYAML([]byte(raw), TransformCROptions{
		PreviewID: "pr-tx",
		Mode:      config.ModeShard,
		GroupMap:  gmShard,
	})
	if err != nil {
		t.Fatalf("TransformCRYAML shard: %v", err)
	}
	shardText := string(outShard)
	if !strings.Contains(shardText, "apiVersion: apps.spoke.example.io/v1alpha1") || !strings.Contains(shardText, config.LabelPreviewID+": pr-tx") {
		t.Fatalf("unexpected shard transform output:\n%s", shardText)
	}
}
