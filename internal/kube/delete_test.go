package kube

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextfake "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

func setupFakeSlice(t *testing.T, previewID string, mode config.SliceMode, withStuckCR bool, withStuckRuntimeNS bool) (*Clients, *state.PreviewRecord) {
	t.Helper()
	const (
		baseGroup = "workloads.example.io"
		version   = "v1alpha1"
		kind      = "AppWorkload"
		plural    = "appworkloads"
	)
	targetGroup := config.TargetGroup(previewID, baseGroup)
	if mode == config.ModeShard {
		targetGroup = baseGroup
	}
	systemNS := config.SystemNamespace(previewID)
	tenantA := config.TenantNamespace(previewID, "team-alpha")
	tenantB := config.TenantNamespace(previewID, "team-beta")
	tenants := []string{tenantA, tenantB}
	applySetID := applyset.ComputeID(config.PreviewRecordName(previewID), config.PlatformNamespace, "ConfigMap", "")
	memberLabels := applyset.MemberLabels(applySetID, previewID)
	crdName := config.PreviewCRDName(plural, targetGroup)
	owned := state.NewOwnedResources(previewID, mode, []string{crdName}, true, false, tenants)
	crdRec := state.CRDRecord{
		Name:           crdName,
		Kind:           kind,
		Plural:         plural,
		Versions:       []string{version},
		StorageVersion: version,
	}

	rec := &state.PreviewRecord{
		PreviewID:         previewID,
		Mode:              mode,
		ApplySetID:        applySetID,
		BaseGroup:         baseGroup,
		TargetGroup:       targetGroup,
		Version:           version,
		Kind:              kind,
		Plural:            plural,
		CRDs:              []state.CRDRecord{crdRec},
		SystemNamespace:   systemNS,
		TenantNamespaces:  tenants,
		NamespacePrefix:   config.NamespacePrefix(previewID),
		Image:             "example.local/app-operator:" + previewID,
		Phase:             state.PhaseReady,
		OwnedResources:    owned,
		VerificationScope: state.NewVerificationScope(mode, baseGroup, targetGroup, []state.CRDRecord{crdRec}),
		Members: []applyset.MemberRef{
			{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: systemNS},
			{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: tenantA},
			{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: tenantB},
		},
	}

	objs := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: systemNS, Labels: memberLabels}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: tenantA, Labels: memberLabels}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: tenantB, Labels: memberLabels}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: owned.ServiceAccount, Namespace: systemNS, Labels: memberLabels}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: owned.TLSSecret, Namespace: systemNS, Labels: memberLabels}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: owned.Service, Namespace: systemNS, Labels: memberLabels}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: owned.Deployment, Namespace: systemNS, Labels: memberLabels}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: owned.ClusterRole, Labels: memberLabels}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: owned.ClusterRoleBinding, Labels: memberLabels}},
		&admissionregistrationv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: owned.ValidatingWebhook, Labels: memberLabels}},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "app-operator-pod", Namespace: systemNS, Labels: map[string]string{"app.kubernetes.io/name": "app-operator"}},
			Status: corev1.PodStatus{
				Phase:      corev1.PodRunning,
				Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			},
		},
	}
	if withStuckRuntimeNS {
		objs = append(objs, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: config.NamespacePrefix(previewID) + "rt-stuck",
				Labels: map[string]string{
					config.LabelPreviewID: previewID,
					config.LabelCreatedBy: config.CreatedByPreviewController,
				},
			},
		})
	}

	kubeClient := kubefake.NewClientset(objs...)
	crdLabels := memberLabels
	if mode == config.ModeShard {
		crdLabels = map[string]string{"app.kubernetes.io/part-of": "app-operator-main"}
	}
	apiExtClient := apiextfake.NewSimpleClientset(
		&apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: crdName, Labels: crdLabels}},
	)

	scheme := runtime.NewScheme()
	gvr := schema.GroupVersionResource{Group: targetGroup, Version: version, Resource: plural}
	listKinds := map[schema.GroupVersionResource]string{gvr: kind + "List"}

	var dynObjs []runtime.Object
	if !withStuckRuntimeNS || withStuckCR {
		meta := map[string]any{
			"name":       "demo-cr",
			"namespace":  tenantB,
			"finalizers": []any{"appworkload." + targetGroup + "/finalizer"},
		}
		if mode == config.ModeShard {
			meta["labels"] = map[string]any{config.LabelPreviewID: previewID}
		}
		dynObjs = append(dynObjs, &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": targetGroup + "/" + version,
				"kind":       kind,
				"metadata":   meta,
				"status": map[string]any{
					"phase":   "Terminating",
					"message": "holding finalizer",
				},
			},
		})
	}
	if mode == config.ModeShard {
		// Unrelated main CR on the same shared CRD must NEVER be deleted by shard teardown.
		dynObjs = append(dynObjs, &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": baseGroup + "/" + version,
				"kind":       kind,
				"metadata": map[string]any{
					"name":      "main-cr",
					"namespace": "team-alpha",
				},
			},
		})
	}
	dynClient := dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds, dynObjs...)
	if withStuckCR {
		dynClient.PrependReactor("delete", plural, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, nil
		})
	}

	if err := state.Save(t.Context(), kubeClient, rec); err != nil {
		t.Fatalf("state.Save: %v", err)
	}
	return &Clients{
		Kube:    kubeClient,
		APIExt:  apiExtClient,
		Dynamic: dynClient,
	}, rec
}

func TestDeleteHappyPathOrder(t *testing.T) {
	clients, rec := setupFakeSlice(t, "pr-ok", config.ModeGroup, false, false)
	var order []string
	record := func(step string) {
		order = append(order, step)
	}

	clients.Dynamic.(*dynfake.FakeDynamicClient).PrependReactor("delete", "appworkloads", func(k8stesting.Action) (bool, runtime.Object, error) {
		record("cr")
		return false, nil, nil
	})
	clients.Kube.(*kubefake.Clientset).PrependReactor("delete", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		record(a.GetResource().Resource)
		return false, nil, nil
	})
	clients.APIExt.(*apiextfake.Clientset).PrependReactor("delete", "customresourcedefinitions", func(k8stesting.Action) (bool, runtime.Object, error) {
		record("crd")
		return false, nil, nil
	})

	if _, err := Delete(context.Background(), clients, DeleteOptions{PreviewID: "pr-ok", Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	idx := func(name string) int {
		return slices.Index(order, name)
	}
	if idx("cr") < 0 || idx("validatingwebhookconfigurations") < 0 || idx("deployments") < 0 || idx("crd") < 0 || idx("namespaces") < 0 {
		t.Fatalf("missing expected deletion steps: %v", order)
	}
	if idx("cr") >= idx("validatingwebhookconfigurations") ||
		idx("validatingwebhookconfigurations") >= idx("deployments") ||
		idx("deployments") >= idx("crd") ||
		idx("crd") >= idx("namespaces") {
		t.Fatalf("unexpected deletion order: %v", order)
	}
	if _, err := state.Load(t.Context(), clients.Kube, rec.PreviewID); err == nil {
		t.Fatal("expected ApplySet parent PreviewRecord to be deleted after teardown")
	}
}

func TestDeleteShardModePreservesSharedCRDAndMainCR(t *testing.T) {
	clients, rec := setupFakeSlice(t, "pr-sh", config.ModeShard, false, false)
	if _, err := Delete(context.Background(), clients, DeleteOptions{PreviewID: "pr-sh", Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("shard Delete failed: %v", err)
	}
	if _, err := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(t.Context(), rec.CRDs[0].Name, metav1.GetOptions{}); err != nil {
		t.Fatalf("shared CRD must remain after shard delete: %v", err)
	}
	gvr := schema.GroupVersionResource{Group: rec.BaseGroup, Version: rec.Version, Resource: rec.Plural}
	if _, err := clients.Dynamic.Resource(gvr).Namespace("team-alpha").Get(t.Context(), "main-cr", metav1.GetOptions{}); err != nil {
		t.Fatalf("main CR must remain after shard delete: %v", err)
	}
	if _, err := clients.Dynamic.Resource(gvr).Namespace(rec.TenantNamespaces[1]).Get(t.Context(), "demo-cr", metav1.GetOptions{}); err == nil {
		t.Fatalf("shard CR should have been deleted")
	}
}

func TestDeleteStalledOnCRAndManagedRuntimeNamespace(t *testing.T) {
	clients, rec := setupFakeSlice(t, "pr-stuck", config.ModeGroup, true, true)
	_, err := Delete(context.Background(), clients, DeleteOptions{PreviewID: "pr-stuck", Timeout: 700 * time.Millisecond})
	var stallErr *StallError
	if !errors.As(err, &stallErr) {
		t.Fatalf("expected *StallError, got %v", err)
	}
	if stallErr.Diagnostics.StalledPhase != state.PhaseWaitingCRDeletion {
		t.Fatalf("unexpected stalled phase: %s", stallErr.Diagnostics.StalledPhase)
	}
	if len(stallErr.Diagnostics.RemainingCRs) != 1 || stallErr.Diagnostics.RemainingCRs[0].Name != "demo-cr" {
		t.Fatalf("unexpected remainingCRs: %+v", stallErr.Diagnostics.RemainingCRs)
	}
	if len(stallErr.Diagnostics.RemainingManagedNamespaces) != 1 || stallErr.Diagnostics.RemainingManagedNamespaces[0] != "as-pr-stuck-rt-stuck" {
		t.Fatalf("unexpected remainingManagedNamespaces: %+v", stallErr.Diagnostics.RemainingManagedNamespaces)
	}
	if len(stallErr.Diagnostics.ControllerPods) != 1 {
		t.Fatalf("expected controller pod health in diagnostics, got %+v", stallErr.Diagnostics.ControllerPods)
	}

	if _, err := clients.Kube.AppsV1().Deployments(rec.SystemNamespace).Get(t.Context(), rec.OwnedResources.Deployment, metav1.GetOptions{}); err != nil {
		t.Fatalf("Deployment should stay intact on stall: %v", err)
	}
	if _, err := clients.Kube.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(t.Context(), rec.OwnedResources.ValidatingWebhook, metav1.GetOptions{}); err != nil {
		t.Fatalf("Webhook should stay intact on stall: %v", err)
	}
	if _, err := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(t.Context(), rec.OwnedResources.CRD, metav1.GetOptions{}); err != nil {
		t.Fatalf("CRD should stay intact on stall: %v", err)
	}
}

func TestPruneRemovedTenantNamespace(t *testing.T) {
	clients, rec := setupFakeSlice(t, "pr-prune", config.ModeGroup, false, false)
	gamma := "as-pr-prune-team-gamma"
	gammaNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   gamma,
			Labels: applyset.MemberLabels(rec.ApplySetID, rec.PreviewID),
		},
	}
	if _, err := clients.Kube.CoreV1().Namespaces().Create(t.Context(), gammaNS, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	removed := []applyset.MemberRef{{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: gamma}}
	if err := pruneRemovedMembers(t.Context(), clients, rec, removed); err != nil {
		t.Fatalf("pruneRemovedMembers failed: %v", err)
	}
	if _, err := clients.Kube.CoreV1().Namespaces().Get(t.Context(), gamma, metav1.GetOptions{}); err == nil {
		t.Fatalf("expected pruned namespace %s to be deleted", gamma)
	}

	err := pruneRemovedMembers(t.Context(), clients, rec, []applyset.MemberRef{
		{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: "as-pr-prune-team-beta"},
	})
	if err == nil || !strings.Contains(err.Error(), "live CR(s)") {
		t.Fatalf("expected refusal when live CR exists, got: %v", err)
	}
}

func TestDeleteStallDiagnosticsCustomDeploymentName(t *testing.T) {
	clients, rec := setupFakeSlice(t, "pr-cust", config.ModeGroup, true, false)
	rec.OwnedResources.Deployment = "my-custom-operator"
	if err := state.Save(t.Context(), clients.Kube, rec); err != nil {
		t.Fatalf("state.Save: %v", err)
	}
	if _, err := clients.Kube.CoreV1().Pods(rec.SystemNamespace).Create(t.Context(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-custom-operator-pod",
			Namespace: rec.SystemNamespace,
			Labels:    map[string]string{"app.kubernetes.io/name": "my-custom-operator"},
		},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create custom operator pod: %v", err)
	}

	_, err := Delete(context.Background(), clients, DeleteOptions{PreviewID: "pr-cust", Timeout: 600 * time.Millisecond})
	var stallErr *StallError
	if !errors.As(err, &stallErr) {
		t.Fatalf("expected *StallError, got %v", err)
	}
	foundCustom := false
	for _, p := range stallErr.Diagnostics.ControllerPods {
		if p.Name == "my-custom-operator-pod" && p.Ready {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatalf("expected custom operator pod in StallDiagnostics.ControllerPods, got %+v", stallErr.Diagnostics.ControllerPods)
	}
}

func TestDeleteRejectsTamperedRecord(t *testing.T) {
	ctx := context.Background()
	kubeCS := kubefake.NewClientset()
	clients := &Clients{
		Kube:    kubeCS,
		APIExt:  apiextfake.NewSimpleClientset(),
		Dynamic: dynfake.NewSimpleDynamicClient(runtime.NewScheme()),
	}

	t.Run("systemNamespace outside as-<id>-system rejected", func(t *testing.T) {
		rec := &state.PreviewRecord{
			PreviewID:       "pr-bad",
			Mode:            config.ModeGroup,
			BaseGroup:       "workloads.example.io",
			TargetGroup:     "pr-bad.workloads.example.io",
			SystemNamespace: "kube-system",
		}
		if err := state.Save(ctx, kubeCS, rec); err != nil {
			t.Fatal(err)
		}
		_, err := Delete(ctx, clients, DeleteOptions{PreviewID: "pr-bad", Timeout: 500 * time.Millisecond})
		if err == nil || !strings.Contains(err.Error(), "systemNamespace") {
			t.Fatalf("expected systemNamespace rejection, got: %v", err)
		}
	})

	t.Run("group mode targetGroup equal to baseGroup rejected", func(t *testing.T) {
		rec := &state.PreviewRecord{
			PreviewID:       "pr-bad2",
			Mode:            config.ModeGroup,
			BaseGroup:       "workloads.example.io",
			TargetGroup:     "workloads.example.io",
			SystemNamespace: config.SystemNamespace("pr-bad2"),
		}
		if err := state.Save(ctx, kubeCS, rec); err != nil {
			t.Fatal(err)
		}
		_, err := Delete(ctx, clients, DeleteOptions{PreviewID: "pr-bad2", Timeout: 500 * time.Millisecond})
		if err == nil || !strings.Contains(err.Error(), "targetGroup") {
			t.Fatalf("expected targetGroup rejection, got: %v", err)
		}
	})
}

func TestDeleteWebhooklessCertManagerDoesNotDeleteEmptyCertName(t *testing.T) {
	ctx := context.Background()
	clients, rec := setupFakeSlice(t, "pr-wlcm", config.ModeGroup, false, false)
	rec.CertIssuerRef = &config.CertIssuerRef{Name: "staging-ca", Kind: "ClusterIssuer", Group: "cert-manager.io"}
	rec.OwnedResources.TLSSecret = ""
	rec.OwnedResources.TLSCertificate = ""
	if err := state.Save(ctx, clients.Kube, rec); err != nil {
		t.Fatal(err)
	}
	var deletedCerts []string
	clients.Dynamic.(*dynfake.FakeDynamicClient).PrependReactor("delete", "certificates", func(a k8stesting.Action) (bool, runtime.Object, error) {
		deletedCerts = append(deletedCerts, a.(k8stesting.DeleteAction).GetName())
		return true, nil, nil
	})
	if _, err := Delete(ctx, clients, DeleteOptions{PreviewID: "pr-wlcm", Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("webhookless cert-manager Delete failed: %v", err)
	}
	if len(deletedCerts) != 0 {
		t.Fatalf("expected no certificate delete calls with empty name, got %v", deletedCerts)
	}
}

func TestDeleteMultiGroupDrainsBothGroupsAndRejectsTamperedCRDGroup(t *testing.T) {
	ctx := context.Background()
	const previewID = "pr-mgdel"
	gm := config.NewGroupMap(previewID, config.ModeGroup, []string{"apps.example.io", "net.example.io"})
	tg1 := gm.TargetGroupFor("apps.example.io")
	tg2 := gm.TargetGroupFor("net.example.io")
	systemNS := config.SystemNamespace(previewID)
	tenantA := config.TenantNamespace(previewID, "team-alpha")
	applySetID := applyset.ComputeID(config.PreviewRecordName(previewID), config.PlatformNamespace, "ConfigMap", "")
	memberLabels := applyset.MemberLabels(applySetID, previewID)
	crd1Name := config.PreviewCRDName("spokeapps", tg1)
	crd2Name := config.PreviewCRDName("spokeroutes", tg2)
	owned := state.NewOwnedResources(previewID, config.ModeGroup, []string{crd1Name, crd2Name}, false, false, []string{tenantA})
	target := &config.TargetConfig{
		Name:      "mg",
		BaseGroup: "apps.example.io",
		CRDs: []config.CRDConfig{
			{Kind: "SpokeApp", Plural: "spokeapps", Versions: []string{"v1alpha1"}},
			{Group: "net.example.io", Kind: "SpokeRoute", Plural: "spokeroutes", Versions: []string{"v1alpha1"}},
		},
	}
	crdRecs := state.NewCRDRecordsForGroups(target, gm)
	rec := &state.PreviewRecord{
		PreviewID:         previewID,
		Mode:              config.ModeGroup,
		ApplySetID:        applySetID,
		BaseGroup:         "apps.example.io",
		TargetGroup:       tg1,
		Version:           "v1alpha1",
		Kind:              "SpokeApp",
		Plural:            "spokeapps",
		CRDs:              crdRecs,
		SystemNamespace:   systemNS,
		TenantNamespaces:  []string{tenantA},
		NamespacePrefix:   config.NamespacePrefix(previewID),
		Phase:             state.PhaseReady,
		OwnedResources:    owned,
		VerificationScope: state.NewVerificationScope(config.ModeGroup, "apps.example.io", tg1, crdRecs),
	}

	kubeCS := kubefake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: systemNS, Labels: memberLabels}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: tenantA, Labels: memberLabels}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: owned.ServiceAccount, Namespace: systemNS, Labels: memberLabels}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: owned.TLSSecret, Namespace: systemNS, Labels: memberLabels}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: owned.Service, Namespace: systemNS, Labels: memberLabels}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: owned.Deployment, Namespace: systemNS, Labels: memberLabels}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: owned.ClusterRole, Labels: memberLabels}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: owned.ClusterRoleBinding, Labels: memberLabels}},
	)
	apiExtCS := apiextfake.NewSimpleClientset(
		&apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: crd1Name, Labels: memberLabels}},
		&apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: crd2Name, Labels: memberLabels}},
	)
	listKinds := map[schema.GroupVersionResource]string{
		{Group: tg1, Version: "v1alpha1", Resource: "spokeapps"}:   "SpokeAppList",
		{Group: tg2, Version: "v1alpha1", Resource: "spokeroutes"}: "SpokeRouteList",
	}
	dynCS := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds,
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": tg1 + "/v1alpha1", "kind": "SpokeApp", "metadata": map[string]any{"name": "a1", "namespace": tenantA}}},
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": tg2 + "/v1alpha1", "kind": "SpokeRoute", "metadata": map[string]any{"name": "r1", "namespace": tenantA}}},
	)
	var deletedGroups []string
	dynCS.PrependReactor("delete", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		deletedGroups = append(deletedGroups, a.GetResource().Group)
		return false, nil, nil
	})
	if err := state.Save(ctx, kubeCS, rec); err != nil {
		t.Fatal(err)
	}
	clients := &Clients{Kube: kubeCS, APIExt: apiExtCS, Dynamic: dynCS}
	if _, err := Delete(ctx, clients, DeleteOptions{PreviewID: previewID, Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("multi-group Delete failed: %v", err)
	}
	if !slices.Contains(deletedGroups, tg1) || !slices.Contains(deletedGroups, tg2) {
		t.Fatalf("expected CR deletions in both %s and %s, got %v", tg1, tg2, deletedGroups)
	}

	// Tampered secondary CRD targetGroup must be rejected.
	badRec := *rec
	badRec.CRDs = append([]state.CRDRecord(nil), rec.CRDs...)
	badRec.CRDs[1].TargetGroup = "net.example.io"
	if err := state.Save(ctx, kubeCS, &badRec); err != nil {
		t.Fatal(err)
	}
	if _, err := Delete(ctx, clients, DeleteOptions{PreviewID: previewID, Timeout: 500 * time.Millisecond}); err == nil || !strings.Contains(err.Error(), "targetGroup") {
		t.Fatalf("expected tampered secondary CRD targetGroup rejection, got %v", err)
	}
}
