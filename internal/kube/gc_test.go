package kube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiextfake "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	dynfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

func addSliceToFake(t *testing.T, kubeClient *kubefake.Clientset, apiExtClient *apiextfake.Clientset, previewID string, mode config.SliceMode, phase state.Phase, updatedAt time.Time, ttl string) *state.PreviewRecord {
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
	applySetID := applyset.ComputeID(config.PreviewRecordName(previewID), config.PlatformNamespace, "ConfigMap", "")
	memberLabels := applyset.MemberLabels(applySetID, previewID)
	crdName := config.PreviewCRDName(plural, targetGroup)
	owned := state.NewOwnedResources(previewID, mode, []string{crdName}, true, false, []string{tenantA})
	crdRec := state.CRDRecord{Name: crdName, Kind: kind, Plural: plural, Versions: []string{version}, StorageVersion: version}
	rec := &state.PreviewRecord{
		PreviewID:        previewID,
		Mode:             mode,
		ApplySetID:       applySetID,
		BaseGroup:        baseGroup,
		TargetGroup:      targetGroup,
		Version:          version,
		Kind:             kind,
		Plural:           plural,
		CRDs:             []state.CRDRecord{crdRec},
		SystemNamespace:  systemNS,
		TenantNamespaces: []string{tenantA},
		NamespacePrefix:  config.NamespacePrefix(previewID),
		Phase:            phase,
		TTL:              ttl,
		OwnedResources:   owned,
		Members: []applyset.MemberRef{
			{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: systemNS},
			{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: tenantA},
		},
	}

	objs := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: systemNS, Labels: memberLabels}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: tenantA, Labels: memberLabels}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: owned.ServiceAccount, Namespace: systemNS, Labels: memberLabels}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: owned.TLSSecret, Namespace: systemNS, Labels: memberLabels}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: owned.Service, Namespace: systemNS, Labels: memberLabels}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: owned.Deployment, Namespace: systemNS, Labels: memberLabels}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: owned.ClusterRole, Labels: memberLabels}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: owned.ClusterRoleBinding, Labels: memberLabels}},
		&admissionregistrationv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: owned.ValidatingWebhook, Labels: memberLabels}},
	}
	for _, o := range objs {
		switch v := o.(type) {
		case *corev1.Namespace:
			_, _ = kubeClient.CoreV1().Namespaces().Create(t.Context(), v, metav1.CreateOptions{})
		case *corev1.ServiceAccount:
			_, _ = kubeClient.CoreV1().ServiceAccounts(systemNS).Create(t.Context(), v, metav1.CreateOptions{})
		case *corev1.Secret:
			_, _ = kubeClient.CoreV1().Secrets(systemNS).Create(t.Context(), v, metav1.CreateOptions{})
		case *corev1.Service:
			_, _ = kubeClient.CoreV1().Services(systemNS).Create(t.Context(), v, metav1.CreateOptions{})
		case *appsv1.Deployment:
			_, _ = kubeClient.AppsV1().Deployments(systemNS).Create(t.Context(), v, metav1.CreateOptions{})
		case *rbacv1.ClusterRole:
			_, _ = kubeClient.RbacV1().ClusterRoles().Create(t.Context(), v, metav1.CreateOptions{})
		case *rbacv1.ClusterRoleBinding:
			_, _ = kubeClient.RbacV1().ClusterRoleBindings().Create(t.Context(), v, metav1.CreateOptions{})
		case *admissionregistrationv1.ValidatingWebhookConfiguration:
			_, _ = kubeClient.AdmissionregistrationV1().ValidatingWebhookConfigurations().Create(t.Context(), v, metav1.CreateOptions{})
		}
	}
	crdLabels := memberLabels
	if mode == config.ModeShard {
		crdLabels = map[string]string{"app.kubernetes.io/part-of": "app-operator-main"}
	}
	_, _ = apiExtClient.ApiextensionsV1().CustomResourceDefinitions().Create(t.Context(),
		&apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: crdName, Labels: crdLabels}}, metav1.CreateOptions{})

	if err := state.Save(t.Context(), kubeClient, rec); err != nil {
		t.Fatalf("state.Save(%s): %v", previewID, err)
	}
	// Backdate UpdatedAt directly in the ConfigMap to simulate age deterministically.
	rec.UpdatedAt = updatedAt
	rec.CreatedAt = updatedAt
	raw, _ := json.MarshalIndent(rec, "", "  ")
	cm, err := kubeClient.CoreV1().ConfigMaps(config.PlatformNamespace).Get(t.Context(), config.PreviewRecordName(previewID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[state.RecordDataKey] = string(raw)
	if _, err := kubeClient.CoreV1().ConfigMaps(config.PlatformNamespace).Update(t.Context(), cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestRunGCDryRunExecuteAndIsolation(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	kubeClient := kubefake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}})
	apiExtClient := apiextfake.NewSimpleClientset()
	scheme := runtime.NewScheme()
	listKinds := map[schema.GroupVersionResource]string{
		previewSliceGVR: "PreviewSliceList",
		{Group: "workloads.example.io", Version: "v1alpha1", Resource: "appworkloads"}:            "AppWorkloadList",
		{Group: "pr-old.workloads.example.io", Version: "v1alpha1", Resource: "appworkloads"}:     "AppWorkloadList",
		{Group: "pr-fresh.workloads.example.io", Version: "v1alpha1", Resource: "appworkloads"}:   "AppWorkloadList",
		{Group: "pr-stalled.workloads.example.io", Version: "v1alpha1", Resource: "appworkloads"}: "AppWorkloadList",
		{Group: "pr-ttl.workloads.example.io", Version: "v1alpha1", Resource: "appworkloads"}:     "AppWorkloadList",
	}
	dynClient := dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds)

	addSliceToFake(t, kubeClient, apiExtClient, "pr-old", config.ModeGroup, state.PhaseReady, now.Add(-2*time.Hour), "")
	addSliceToFake(t, kubeClient, apiExtClient, "pr-fresh", config.ModeGroup, state.PhaseReady, now.Add(-5*time.Minute), "")
	addSliceToFake(t, kubeClient, apiExtClient, "pr-ttl", config.ModeGroup, state.PhaseReady, now.Add(-20*time.Minute), "15m")
	addSliceToFake(t, kubeClient, apiExtClient, "pr-shard", config.ModeShard, state.PhaseReady, now.Add(-2*time.Hour), "")
	addSliceToFake(t, kubeClient, apiExtClient, "pr-stalled", config.ModeGroup, state.PhaseDeleteStalled, now.Add(-1*time.Minute), "")

	// Make pr-stalled stay stuck via a runtime namespace that never disappears.
	_, _ = kubeClient.CoreV1().Namespaces().Create(t.Context(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "as-pr-stalled-rt-held",
			Labels: map[string]string{
				config.LabelPreviewID: "pr-stalled",
				config.LabelCreatedBy: config.CreatedByPreviewController,
			},
		},
	}, metav1.CreateOptions{})
	kubeClient.PrependReactor("delete", "namespaces", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if del, ok := a.(k8stesting.DeleteAction); ok && del.GetName() == "as-pr-stalled-rt-held" {
			return true, nil, nil
		}
		return false, nil, nil
	})

	clients := &Clients{Kube: kubeClient, APIExt: apiExtClient, Dynamic: dynClient}

	// 1. Dry-run: nothing deleted; pr-fresh skipped; others would-delete.
	dryRep, err := RunGC(context.Background(), clients, GCOptions{
		TTL:                  1 * time.Hour,
		IncludeDeleteStalled: true,
		DryRun:               true,
		Now:                  now,
	})
	if err != nil {
		t.Fatalf("RunGC dry-run: %v", err)
	}
	if dryRep.Total != 5 || dryRep.Candidates != 4 || dryRep.SkippedCount != 1 {
		t.Fatalf("unexpected dry-run counts: %+v", dryRep)
	}
	actions := map[string]GCAction{}
	for _, it := range dryRep.Items {
		actions[it.PreviewID] = it.Action
	}
	if actions["pr-fresh"] != GCActionSkipped || actions["pr-old"] != GCActionWouldDelete || actions["pr-ttl"] != GCActionWouldDelete || actions["pr-shard"] != GCActionWouldDelete || actions["pr-stalled"] != GCActionWouldDelete {
		t.Fatalf("unexpected dry-run actions: %+v", actions)
	}

	// 2. Execute: pr-stalled stays stalled, while pr-old, pr-ttl, and pr-shard are STILL deleted!
	execRep, err := RunGC(context.Background(), clients, GCOptions{
		TTL:                  1 * time.Hour,
		IncludeDeleteStalled: true,
		DeleteTimeout:        600 * time.Millisecond,
		Now:                  now,
	})
	if err != nil {
		t.Fatalf("RunGC execute: %v", err)
	}
	if execRep.DeletedCount != 3 || execRep.StalledCount != 1 || execRep.SkippedCount != 1 || execRep.FailedCount != 0 {
		t.Fatalf("unexpected execute counts: %+v", execRep)
	}
	// Shared CRD must survive pr-shard GC.
	if _, err := apiExtClient.ApiextensionsV1().CustomResourceDefinitions().Get(t.Context(), "appworkloads.workloads.example.io", metav1.GetOptions{}); err != nil {
		t.Fatalf("shared CRD must remain after shard GC: %v", err)
	}
	// pr-fresh must remain untouched.
	if _, err := state.Load(t.Context(), kubeClient, "pr-fresh"); err != nil {
		t.Fatalf("pr-fresh should remain untouched: %v", err)
	}

	// 3. Verify metrics file export + webhook notification (called only when stalled/failed > 0).
	var alertCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alertCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	metricsPath := filepath.Join(t.TempDir(), "metrics", "gc.prom")
	if _, err := RunGC(context.Background(), clients, GCOptions{
		TTL:         1 * time.Hour,
		DryRun:      true,
		MetricsFile: metricsPath,
		WebhookURL:  srv.URL,
		Now:         now,
	}); err != nil {
		t.Fatalf("RunGC metrics dry-run: %v", err)
	}
	metricsBytes, err := os.ReadFile(metricsPath)
	if err != nil {
		t.Fatalf("read metrics file: %v", err)
	}
	for _, needle := range []string{"apislice_gc_slices_total 2", "apislice_gc_last_run_timestamp_seconds"} {
		if !strings.Contains(string(metricsBytes), needle) {
			t.Fatalf("metrics file missing %q:\n%s", needle, string(metricsBytes))
		}
	}
	if alertCalls.Load() != 0 {
		t.Fatalf("expected 0 alert calls when stalled/failed == 0, got %d", alertCalls.Load())
	}

	if _, err := RunGC(context.Background(), clients, GCOptions{
		TTL:                  1 * time.Hour,
		IncludeDeleteStalled: true,
		DeleteTimeout:        400 * time.Millisecond,
		WebhookURL:           srv.URL,
		Now:                  now,
	}); err != nil {
		t.Fatalf("RunGC alert execute: %v", err)
	}
	if alertCalls.Load() != 1 {
		t.Fatalf("expected 1 alert call when stalled > 0, got %d", alertCalls.Load())
	}
}

func TestNotifyGCAlertRejectsNonHTTPURL(t *testing.T) {
	for _, bad := range []string{"file:///etc/passwd", "ftp://example.com/hook", "not-a-url", "https://"} {
		if err := NotifyGCAlert(context.Background(), bad, &GCReport{}); err == nil {
			t.Fatalf("expected error for invalid webhook URL %q", bad)
		}
	}
}

func TestRunGCDelegatesPreviewSliceToOperator(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	kubeClient := kubefake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}})
	apiExtClient := apiextfake.NewSimpleClientset()
	listKinds := map[schema.GroupVersionResource]string{
		previewSliceGVR: "PreviewSliceList",
		{Group: "pr-del-op.workloads.example.io", Version: "v1alpha1", Resource: "appworkloads"}: "AppWorkloadList",
		{Group: "pr-st-op.workloads.example.io", Version: "v1alpha1", Resource: "appworkloads"}:  "AppWorkloadList",
	}
	dynClient := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)

	addSliceToFake(t, kubeClient, apiExtClient, "pr-del-op", config.ModeGroup, state.PhaseReady, now.Add(-2*time.Hour), "")
	addSliceToFake(t, kubeClient, apiExtClient, "pr-st-op", config.ModeGroup, state.PhaseDeleteStalled, now.Add(-2*time.Hour), "")

	// Seed PreviewSlice CRs for both slices (pr-st-op already terminating).
	delTS := now.Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name string
		del  bool
	}{
		{name: "pr-del-op", del: false},
		{name: "pr-st-op", del: true},
	} {
		meta := map[string]any{
			"name":      tc.name,
			"namespace": config.PlatformNamespace,
		}
		if tc.del {
			meta["deletionTimestamp"] = delTS
		}
		obj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "platform.apislice.sh05.dev/v1alpha1",
				"kind":       "PreviewSlice",
				"metadata":   meta,
			},
		}
		if _, err := dynClient.Resource(previewSliceGVR).Namespace(config.PlatformNamespace).Create(t.Context(), obj, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	clients := &Clients{Kube: kubeClient, APIExt: apiExtClient, Dynamic: dynClient}

	// 1. Dry-run mentions PreviewSlice CR delegation.
	dryRep, err := RunGC(context.Background(), clients, GCOptions{
		TTL:                  1 * time.Hour,
		IncludeDeleteStalled: true,
		DryRun:               true,
		Now:                  now,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	for _, it := range dryRep.Items {
		if it.Action != GCActionWouldDelete || !strings.Contains(it.Reason, "PreviewSlice CR") {
			t.Fatalf("expected would-delete via PreviewSlice CR, got %+v", it)
		}
	}

	// 2. Execute: pr-del-op delegates to PreviewSlice CR deletion (leaving PreviewRecord CM intact);
	// pr-st-op stays DeleteStalled and triggers webhook alert.
	var alertCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alertCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	metricsPath := filepath.Join(t.TempDir(), "gc-delegated.prom")
	rep, err := RunGC(context.Background(), clients, GCOptions{
		TTL:                  1 * time.Hour,
		IncludeDeleteStalled: true,
		MetricsFile:          metricsPath,
		WebhookURL:           srv.URL,
		Now:                  now,
	})
	if err != nil {
		t.Fatalf("RunGC delegated execute failed: %v", err)
	}
	if rep.DelegatedCount != 1 || rep.StalledCount != 1 || rep.DeletedCount != 0 || rep.FailedCount != 0 {
		t.Fatalf("unexpected delegated GC report: %+v", rep)
	}
	if _, err := dynClient.Resource(previewSliceGVR).Namespace(config.PlatformNamespace).Get(t.Context(), "pr-del-op", metav1.GetOptions{}); err == nil {
		t.Fatal("expected pr-del-op PreviewSlice CR deleted by GC delegation")
	}
	if _, err := state.Load(t.Context(), kubeClient, "pr-del-op"); err != nil {
		t.Fatalf("expected PreviewRecord CM preserved for operator teardown, got err=%v", err)
	}
	if alertCalls.Load() != 1 {
		t.Fatalf("expected 1 webhook alert for terminating stalled PreviewSlice, got %d", alertCalls.Load())
	}
	metricsRaw, err := os.ReadFile(metricsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(metricsRaw), "apislice_gc_delegated_total 1") {
		t.Fatalf("metrics file missing apislice_gc_delegated_total 1:\n%s", string(metricsRaw))
	}
}

func TestRunGCReclaimsOrphanFailedPreviewSliceAndSetsMetricsMode(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	kubeClient := kubefake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}})
	apiExtClient := apiextfake.NewSimpleClientset()
	listKinds := map[schema.GroupVersionResource]string{
		previewSliceGVR: "PreviewSliceList",
	}
	orphan := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "platform.apislice.sh05.dev/v1alpha1",
			"kind":       "PreviewSlice",
			"metadata": map[string]any{
				"name":              "pr-orphan",
				"namespace":         config.PlatformNamespace,
				"creationTimestamp": now.Add(-3 * time.Hour).UTC().Format(time.RFC3339),
			},
			"spec": map[string]any{
				"previewID": "pr-orphan",
				"mode":      "shard",
				"ttl":       "1h",
			},
			"status": map[string]any{
				"phase": "Failed",
			},
		},
	}
	dynClient := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, orphan)
	metricsPath := filepath.Join(t.TempDir(), "orphan.prom")
	rep, err := RunGC(t.Context(), &Clients{Kube: kubeClient, APIExt: apiExtClient, Dynamic: dynClient}, GCOptions{
		TTL:         1 * time.Hour,
		MetricsFile: metricsPath,
		Now:         now,
	})
	if err != nil {
		t.Fatalf("RunGC orphan failed: %v", err)
	}
	if rep.DelegatedCount != 1 || rep.FailedCount != 0 {
		t.Fatalf("expected orphan Failed PreviewSlice delegated/deleted, got %+v", rep)
	}
	if _, err := dynClient.Resource(previewSliceGVR).Namespace(config.PlatformNamespace).Get(t.Context(), "pr-orphan", metav1.GetOptions{}); err == nil {
		t.Fatal("expected orphan PreviewSlice deleted")
	}
	fi, err := os.Stat(metricsPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("expected metrics file mode 0644, got %o", fi.Mode().Perm())
	}
}
