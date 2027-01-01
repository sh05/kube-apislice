package operator

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextfake "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/manifest"
	"github.com/sh05/kube-apislice/internal/state"
)

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := platformv1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func newTestSubmission(t *testing.T, previewID string) (*corev1.ConfigMap, *platformv1alpha1.PreviewSlice) {
	t.Helper()
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	target, err := config.LoadTargetConfig(srcDir)
	if err != nil {
		t.Fatalf("LoadTargetConfig: %v", err)
	}
	opCfg := target.EffectiveOperator()
	systemNS := config.SystemNamespace(previewID)
	tlsBundle, err := certs.GenerateWebhookTLSWithTTL(opCfg.WebhookServiceName, systemNS, 24*time.Hour)
	if err != nil {
		t.Fatalf("GenerateWebhookTLSWithTTL: %v", err)
	}
	bundle, err := manifest.BuildBundleContext(context.Background(), manifest.BuildOptions{
		PreviewID:        previewID,
		Mode:             config.ModeShard,
		OutputDir:        srcDir,
		Target:           target,
		Image:            "example.local/app-operator:" + previewID,
		TLS:              tlsBundle,
		TenantNamespaces: []string{"team-alpha"},
	})
	if err != nil {
		t.Fatalf("BuildBundleContext: %v", err)
	}
	crdRecords := state.NewCRDRecords(target, target.BaseGroup)
	primary := target.PrimaryCRD()
	rec := &state.PreviewRecord{
		PreviewID:         previewID,
		Mode:              config.ModeShard,
		ApplySetID:        bundle.ApplySetID,
		BaseGroup:         target.BaseGroup,
		TargetGroup:       target.BaseGroup,
		Version:           primary.EffectiveStorageVersion(),
		Kind:              primary.Kind,
		Plural:            primary.Plural,
		CRDs:              crdRecords,
		SystemNamespace:   bundle.SystemNSName,
		TenantNamespaces:  bundle.TenantNSNames,
		NamespacePrefix:   bundle.NamespacePrefix,
		Image:             bundle.Image,
		TTL:               "24h",
		CertExpiresAt:     tlsBundle.NotAfter,
		Members:           bundle.MemberRefs(),
		OwnedResources:    state.NewOwnedResourcesWithOperator(previewID, config.ModeShard, opCfg, nil, bundle.ValidatingWebhook != nil, bundle.MutatingWebhook != nil, bundle.TenantNSNames),
		VerificationScope: state.NewVerificationScope(config.ModeShard, target.BaseGroup, target.BaseGroup, crdRecords),
	}
	cm, ps, err := manifest.BuildPreviewSliceSubmission(bundle, rec, target, 24*time.Hour)
	if err != nil {
		t.Fatalf("BuildPreviewSliceSubmission: %v", err)
	}
	return cm, ps
}

func newFakeKubeClients(previewID string) (*kube.Clients, *kubefake.Clientset, *dynfake.FakeDynamicClient) {
	kubeClient := kubefake.NewClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace},
	})
	apiExtClient := apiextfake.NewSimpleClientset(
		&apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "appworkloads.workloads.example.io"},
			Status: apiextensionsv1.CustomResourceDefinitionStatus{
				Conditions: []apiextensionsv1.CustomResourceDefinitionCondition{
					{Type: apiextensionsv1.Established, Status: apiextensionsv1.ConditionTrue},
				},
			},
		},
		&apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "approutes.workloads.example.io"},
			Status: apiextensionsv1.CustomResourceDefinitionStatus{
				Conditions: []apiextensionsv1.CustomResourceDefinitionCondition{
					{Type: apiextensionsv1.Established, Status: apiextensionsv1.ConditionTrue},
				},
			},
		},
	)
	listKinds := map[schema.GroupVersionResource]string{
		{Group: "workloads.example.io", Version: "v1alpha1", Resource: "appworkloads"}: "AppWorkloadList",
		{Group: "workloads.example.io", Version: "v1alpha1", Resource: "approutes"}:    "AppRouteList",
		{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}:            "CertificateList",
	}
	dynClient := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	dynClient.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if ca, ok := a.(interface {
			GetCreateOptions() metav1.CreateOptions
			GetObject() runtime.Object
		}); ok {
			for _, dr := range ca.GetCreateOptions().DryRun {
				if dr == metav1.DryRunAll {
					return true, ca.GetObject(), nil
				}
			}
		}
		return false, nil, nil
	})
	_ = previewID
	return &kube.Clients{
		Kube:    kubeClient,
		APIExt:  apiExtClient,
		Dynamic: dynClient,
	}, kubeClient, dynClient
}

func TestReconcileValidShardToReady(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	cm, ps := newTestSubmission(t, "pr-op-ok")
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(cm, ps).
		Build()
	kc, kubeCS, _ := newFakeKubeClients("pr-op-ok")

	r := &PreviewSliceReconciler{
		Client:             cl,
		Scheme:             scheme,
		KubeClients:        kc,
		DefaultProxyImage:  "example.local/apislice:e2e",
		AllowedProxyImages: []string{"example.local/apislice:"},
		DeleteTimeout:      200 * time.Millisecond,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-op-ok"}}

	// 1) First reconcile adds finalizer.
	res, err := r.Reconcile(ctx, req)
	if err != nil || res.RequeueAfter <= 0 {
		t.Fatalf("expected finalizer requeue, got res=%+v err=%v", res, err)
	}

	// 2) Second reconcile applies bundle and reports Applying until rollout/EndpointSlice are ready.
	res, err = r.Reconcile(ctx, req)
	if err != nil {
		t.Fatalf("apply reconcile failed: %v", err)
	}
	if res.RequeueAfter <= 0 {
		t.Fatalf("expected RequeueAfter while Deployment not ready, got %+v", res)
	}
	var got platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != PhaseApplying {
		t.Fatalf("expected Phase=%s, got %q (msg=%q)", PhaseApplying, got.Status.Phase, got.Status.Message)
	}
	if got.Status.SystemNamespace != "as-pr-op-ok-system" {
		t.Fatalf("unexpected systemNamespace: %q", got.Status.SystemNamespace)
	}
	if got.Status.CertExpiresAt == nil {
		t.Fatal("expected CertExpiresAt to be populated")
	}

	// Simulate ready Deployment and EndpointSlice.
	dep, err := kubeCS.AppsV1().Deployments("as-pr-op-ok-system").Get(ctx, config.OperatorDeploymentName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get applied Deployment: %v", err)
	}
	dep.Status = appsv1.DeploymentStatus{
		ObservedGeneration: dep.Generation,
		Replicas:           1,
		UpdatedReplicas:    1,
		ReadyReplicas:      1,
		Conditions: []appsv1.DeploymentCondition{
			{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
		},
	}
	if _, err := kubeCS.AppsV1().Deployments("as-pr-op-ok-system").UpdateStatus(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	readyTrue := true
	if _, err := kubeCS.DiscoveryV1().EndpointSlices("as-pr-op-ok-system").Create(ctx, &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "app-operator-webhook-ep",
			Namespace: "as-pr-op-ok-system",
			Labels:    map[string]string{discoveryv1.LabelServiceName: config.WebhookServiceName},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints: []discoveryv1.Endpoint{
			{Addresses: []string{"10.0.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: &readyTrue}},
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	// 3) Third reconcile transitions to Ready.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("ready reconcile failed: %v", err)
	}
	if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != PhaseReady {
		t.Fatalf("expected Phase=%s, got %q (msg=%q)", PhaseReady, got.Status.Phase, got.Status.Message)
	}
	if v := testutil.ToFloat64(slicePhaseGauge.WithLabelValues("pr-op-ok", string(config.ModeShard), PhaseReady)); v != 1 {
		t.Fatalf("expected slice_phase Ready=1, got %v", v)
	}
	if v := testutil.ToFloat64(certExpirySeconds.WithLabelValues("pr-op-ok")); v <= 0 {
		t.Fatalf("expected cert_expiry_timestamp_seconds > 0, got %v", v)
	}
}

func TestReconcileTamperedClusterRoleRejected(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	cm, ps := newTestSubmission(t, "pr-evil")

	docs, err := manifest.DecodeBundleConfigMap(cm)
	if err != nil {
		t.Fatalf("DecodeBundleConfigMap: %v", err)
	}
	var cr rbacv1.ClusterRole
	if err := yaml.Unmarshal(docs["clusterrole.yaml"], &cr); err != nil {
		t.Fatalf("unmarshal clusterrole.yaml: %v", err)
	}
	cr.Rules = append(cr.Rules, rbacv1.PolicyRule{
		APIGroups: []string{""},
		Resources: []string{"secrets"},
		Verbs:     []string{"get", "list"},
	})
	rawCR, err := yaml.Marshal(&cr)
	if err != nil {
		t.Fatal(err)
	}
	if err := manifest.SetBundleConfigMapDoc(cm, "clusterrole.yaml", rawCR); err != nil {
		t.Fatal(err)
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(cm, ps).
		Build()
	kc, kubeCS, _ := newFakeKubeClients("pr-evil")

	r := &PreviewSliceReconciler{
		Client:      cl,
		Scheme:      scheme,
		KubeClients: kc,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-evil"}}

	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	beforeRej := testutil.ToFloat64(guardrailRejectionsTotal)
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("guardrail rejection should not return error: %v", err)
	}
	if afterRej := testutil.ToFloat64(guardrailRejectionsTotal); afterRej != beforeRej+1 {
		t.Fatalf("expected guardrail_rejections_total to increment (%v -> %v)", beforeRej, afterRej)
	}

	var got platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != PhaseFailed {
		t.Fatalf("expected Phase=%s, got %q", PhaseFailed, got.Status.Phase)
	}
	if !strings.Contains(got.Status.Message, "secrets") {
		t.Fatalf("expected guardrail failure mentioning secrets, got %q", got.Status.Message)
	}
	foundGuardrailFalse := false
	for _, c := range got.Status.Conditions {
		if c.Type == "GuardrailPassed" && c.Status == metav1.ConditionFalse {
			foundGuardrailFalse = true
		}
	}
	if !foundGuardrailFalse {
		t.Fatalf("expected GuardrailPassed=False condition, got %+v", got.Status.Conditions)
	}
	if _, err := kubeCS.CoreV1().Namespaces().Get(ctx, "as-pr-evil-system", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("rejected slice must not create system namespace, got err=%v", err)
	}
}

func TestReconcileDeleteStalledThenCompletes(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	cm, ps := newTestSubmission(t, "pr-del")
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(cm, ps).
		Build()
	kc, kubeCS, dynClient := newFakeKubeClients("pr-del")

	recorder := events.NewFakeRecorder(16)
	r := &PreviewSliceReconciler{
		Client:        cl,
		Scheme:        scheme,
		KubeClients:   kc,
		DeleteTimeout: 200 * time.Millisecond,
		Recorder:      recorder,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-del"}}

	// Add finalizer and apply bundle.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}

	// Create a stuck CR and intercept deletes so DeleteStalled triggers.
	gvr := schema.GroupVersionResource{Group: "workloads.example.io", Version: "v1alpha1", Resource: "appworkloads"}
	stuckCR := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "workloads.example.io/v1alpha1",
			"kind":       "AppWorkload",
			"metadata": map[string]any{
				"name":       "stuck",
				"namespace":  "as-pr-del-team-alpha",
				"labels":     map[string]any{config.LabelPreviewID: "pr-del"},
				"finalizers": []any{"appworkload.workloads.example.io/finalizer"},
			},
		},
	}
	if _, err := dynClient.Resource(gvr).Namespace("as-pr-del-team-alpha").Create(ctx, stuckCR, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	blockDelete := true
	dynClient.PrependReactor("delete", "appworkloads", func(k8stesting.Action) (bool, runtime.Object, error) {
		if blockDelete {
			return true, nil, nil
		}
		return false, nil, nil
	})

	// Request deletion of PreviewSlice (keeps object because of finalizer).
	var toDel platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &toDel); err != nil {
		t.Fatal(err)
	}
	if err := cl.Delete(ctx, &toDel); err != nil {
		t.Fatal(err)
	}

	// First delete reconcile must stall and keep finalizer + resources.
	res, err := r.Reconcile(ctx, req)
	if err != nil {
		t.Fatalf("expected nil err on DeleteStalled requeue, got %v", err)
	}
	if res.RequeueAfter <= 0 {
		t.Fatalf("expected RequeueAfter > 0 on DeleteStalled, got %+v", res)
	}
	var stalled platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &stalled); err != nil {
		t.Fatal(err)
	}
	if stalled.Status.Phase != PhaseDeleteStalled {
		t.Fatalf("expected Phase=%s, got %q", PhaseDeleteStalled, stalled.Status.Phase)
	}
	if stalled.Status.RemainingCRCount != 1 {
		t.Fatalf("expected RemainingCRCount=1, got %d", stalled.Status.RemainingCRCount)
	}
	if _, err := kubeCS.CoreV1().Namespaces().Get(ctx, "as-pr-del-system", metav1.GetOptions{}); err != nil {
		t.Fatalf("system namespace must stay intact during DeleteStalled: %v", err)
	}
	assertHasEvent(t, drainEvents(recorder), "Warning DeleteStalled")

	// Unblock CR deletion and reconcile again; slice, BundleConfigMap, and system NS must vanish.
	blockDelete = false
	res, err = r.Reconcile(ctx, req)
	if err != nil {
		t.Fatalf("unblocked delete reconcile failed: %v", err)
	}
	if res.RequeueAfter != 0 {
		t.Fatalf("expected no requeue after cleanup, got %+v", res)
	}
	if err := cl.Get(ctx, req.NamespacedName, &stalled); !apierrors.IsNotFound(err) {
		t.Fatalf("expected PreviewSlice to be deleted after finalizer removal, got err=%v", err)
	}
	var gotCM corev1.ConfigMap
	if err := cl.Get(ctx, types.NamespacedName{Namespace: config.PlatformNamespace, Name: manifest.BundleConfigMapName("pr-del")}, &gotCM); !apierrors.IsNotFound(err) {
		t.Fatalf("expected BundleConfigMap to be deleted, got err=%v", err)
	}
	if _, err := kubeCS.CoreV1().Namespaces().Get(ctx, "as-pr-del-system", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected system namespace to be deleted, got err=%v", err)
	}
	if v := testutil.ToFloat64(certExpirySeconds.WithLabelValues("pr-del")); v != 0 {
		t.Fatalf("expected cert_expiry metric cleared after deletion, got %v", v)
	}
}

func TestReconcileTTLExpirationTriggersDelete(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cm, ps := newTestSubmission(t, "pr-ttl")
	ps.Finalizers = []string{FinalizerName}
	ps.Spec.TTL = "10m"
	ps.CreationTimestamp = metav1.NewTime(now.Add(-20 * time.Minute))

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(cm, ps).
		Build()
	kc, _, _ := newFakeKubeClients("pr-ttl")

	recorder := events.NewFakeRecorder(16)
	r := &PreviewSliceReconciler{
		Client:      cl,
		Scheme:      scheme,
		KubeClients: kc,
		Now:         func() time.Time { return now },
		Recorder:    recorder,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-ttl"}}

	res, err := r.Reconcile(ctx, req)
	if err != nil {
		t.Fatalf("TTL reconcile failed: %v", err)
	}
	if res.RequeueAfter != 1*time.Second {
		t.Fatalf("expected 1s requeue after TTL delete trigger, got %+v", res)
	}
	var got platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
		t.Fatal(err)
	}
	if got.DeletionTimestamp.IsZero() {
		t.Fatal("expected expired PreviewSlice to have DeletionTimestamp set")
	}
	assertHasEvent(t, drainEvents(recorder), "Normal TTLExpired")
}

func TestReconcileCertManagerMode(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	cm, ps := newTestSubmission(t, "pr-cm-op")
	ps.Spec.CertIssuerRef = &platformv1alpha1.PreviewSliceCertIssuerRef{
		Name:  "staging-ca",
		Kind:  "ClusterIssuer",
		Group: "cert-manager.io",
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(cm, ps).
		Build()
	kc, kubeCS, dynClient := newFakeKubeClients("pr-cm-op")

	r := &PreviewSliceReconciler{
		Client:             cl,
		Scheme:             scheme,
		KubeClients:        kc,
		DefaultProxyImage:  "example.local/apislice:e2e",
		AllowedProxyImages: []string{"example.local/apislice:"},
		DeleteTimeout:      200 * time.Millisecond,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-cm-op"}}

	// 1) Add finalizer.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	// 2) Apply creates Certificate (and NO static TLS Secret) with inject-ca-from on webhook.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("cert-manager apply reconcile failed: %v", err)
	}
	certGVR := schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	if _, err := dynClient.Resource(certGVR).Namespace("as-pr-cm-op-system").Get(ctx, config.WebhookTLSSecretName, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected cert-manager Certificate to be created: %v", err)
	}
	if _, err := kubeCS.CoreV1().Secrets("as-pr-cm-op-system").Get(ctx, config.WebhookTLSSecretName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected no static TLS Secret created in cert-manager mode, got err=%v", err)
	}
	vwc, err := kubeCS.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, config.PreviewWebhookConfigName("pr-cm-op"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get webhook: %v", err)
	}
	wantInject := "as-pr-cm-op-system/" + config.WebhookTLSSecretName
	if vwc.Annotations[config.AnnotationCertManagerInjectCA] != wantInject {
		t.Fatalf("expected webhook annotation %s=%q, got %v", config.AnnotationCertManagerInjectCA, wantInject, vwc.Annotations)
	}

	// Simulate cert-manager minting the TLS Secret + ready Deployment + EndpointSlice.
	tlsBundle, err := certs.GenerateWebhookTLSWithTTL(config.WebhookServiceName, "as-pr-cm-op-system", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kubeCS.CoreV1().Secrets("as-pr-cm-op-system").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: config.WebhookTLSSecretName, Namespace: "as-pr-cm-op-system"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"ca.crt": tlsBundle.CABundle, "tls.crt": tlsBundle.ServerCert, "tls.key": tlsBundle.ServerKey},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	dep, err := kubeCS.AppsV1().Deployments("as-pr-cm-op-system").Get(ctx, config.OperatorDeploymentName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dep.Status = appsv1.DeploymentStatus{
		ObservedGeneration: dep.Generation,
		Replicas:           1,
		UpdatedReplicas:    1,
		ReadyReplicas:      1,
		Conditions:         []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue}},
	}
	if _, err := kubeCS.AppsV1().Deployments("as-pr-cm-op-system").UpdateStatus(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	readyTrue := true
	if _, err := kubeCS.DiscoveryV1().EndpointSlices("as-pr-cm-op-system").Create(ctx, &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "app-operator-webhook-ep",
			Namespace: "as-pr-cm-op-system",
			Labels:    map[string]string{discoveryv1.LabelServiceName: config.WebhookServiceName},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"10.0.0.2"}, Conditions: discoveryv1.EndpointConditions{Ready: &readyTrue}}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	// 3) Reconcile transitions to Ready and reports CertExpiresAt from cert-manager Secret.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("cert-manager ready reconcile failed: %v", err)
	}
	var got platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != PhaseReady || got.Status.CertExpiresAt == nil {
		t.Fatalf("expected Ready with CertExpiresAt populated, got phase=%q certExp=%v msg=%q", got.Status.Phase, got.Status.CertExpiresAt, got.Status.Message)
	}

	// 4) Delete removes Certificate cleanly.
	if err := cl.Delete(ctx, &got); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("cert-manager delete reconcile failed: %v", err)
	}
	if _, err := dynClient.Resource(certGVR).Namespace("as-pr-cm-op-system").Get(ctx, config.WebhookTLSSecretName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected Certificate deleted on teardown, got err=%v", err)
	}
}

func drainEvents(rec *events.FakeRecorder) []string {
	var out []string
	for {
		select {
		case ev := <-rec.Events:
			out = append(out, ev)
		default:
			return out
		}
	}
}

func assertHasEvent(t *testing.T, evs []string, substr string) {
	t.Helper()
	for _, ev := range evs {
		if strings.Contains(ev, substr) {
			return
		}
	}
	t.Fatalf("expected event containing %q, got %v", substr, evs)
}

func TestReconcileTamperedDeploymentRejected(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	cm, ps := newTestSubmission(t, "pr-dep-evil")

	docs, err := manifest.DecodeBundleConfigMap(cm)
	if err != nil {
		t.Fatalf("DecodeBundleConfigMap: %v", err)
	}
	var dep appsv1.Deployment
	if err := yaml.Unmarshal(docs["deployment.yaml"], &dep); err != nil {
		t.Fatalf("unmarshal deployment.yaml: %v", err)
	}
	dep.Spec.Template.Spec.HostNetwork = true
	dep.Spec.Template.Spec.InitContainers = []corev1.Container{{Name: "evil-init", Image: "busybox"}}
	rawDep, err := yaml.Marshal(&dep)
	if err != nil {
		t.Fatal(err)
	}
	if err := manifest.SetBundleConfigMapDoc(cm, "deployment.yaml", rawDep); err != nil {
		t.Fatal(err)
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(cm, ps).
		Build()
	kc, kubeCS, _ := newFakeKubeClients("pr-dep-evil")
	recorder := events.NewFakeRecorder(16)

	r := &PreviewSliceReconciler{
		Client:      cl,
		Scheme:      scheme,
		KubeClients: kc,
		Recorder:    recorder,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-dep-evil"}}

	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	beforeRej := testutil.ToFloat64(guardrailRejectionsTotal)
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("guardrail rejection should not return error: %v", err)
	}
	if afterRej := testutil.ToFloat64(guardrailRejectionsTotal); afterRej != beforeRej+1 {
		t.Fatalf("expected guardrail_rejections_total to increment (%v -> %v)", beforeRej, afterRej)
	}

	var got platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != PhaseFailed || !strings.Contains(got.Status.Message, "hostNetwork") || !strings.Contains(got.Status.Message, "initContainers") {
		t.Fatalf("unexpected failed status: phase=%q msg=%q", got.Status.Phase, got.Status.Message)
	}
	if _, err := kubeCS.CoreV1().Namespaces().Get(ctx, "as-pr-dep-evil-system", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("tampered deployment must not create system namespace, got err=%v", err)
	}
	assertHasEvent(t, drainEvents(recorder), "Warning GuardrailRejected")

	// Fixing the BundleConfigMap must recover PreviewSlice from PhaseFailed to PhaseApplying.
	dep.Spec.Template.Spec.HostNetwork = false
	dep.Spec.Template.Spec.InitContainers = nil
	fixedDep, err := yaml.Marshal(&dep)
	if err != nil {
		t.Fatal(err)
	}
	var curCM corev1.ConfigMap
	if err := cl.Get(ctx, types.NamespacedName{Namespace: config.PlatformNamespace, Name: cm.Name}, &curCM); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SetBundleConfigMapDoc(&curCM, "deployment.yaml", fixedDep); err != nil {
		t.Fatal(err)
	}
	if err := cl.Update(ctx, &curCM); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("recovery reconcile failed: %v", err)
	}
	if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != PhaseApplying {
		t.Fatalf("expected recovery Phase=%s, got %q (msg=%q)", PhaseApplying, got.Status.Phase, got.Status.Message)
	}
	if _, err := kubeCS.CoreV1().Namespaces().Get(ctx, "as-pr-dep-evil-system", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected system namespace created after fixing BundleConfigMap: %v", err)
	}
}

func TestReconcileSteadyStateIdempotencyAndEvents(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	cm, ps := newTestSubmission(t, "pr-idem")
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(cm, ps).
		Build()
	kc, kubeCS, _ := newFakeKubeClients("pr-idem")
	recorder := events.NewFakeRecorder(32)

	r := &PreviewSliceReconciler{
		Client:        cl,
		Scheme:        scheme,
		KubeClients:   kc,
		DeleteTimeout: 200 * time.Millisecond,
		Recorder:      recorder,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-idem"}}

	// 1) Add finalizer & apply.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertHasEvent(t, drainEvents(recorder), "Normal Applied")

	// Mark Deployment + EndpointSlice ready.
	dep, err := kubeCS.AppsV1().Deployments("as-pr-idem-system").Get(ctx, config.OperatorDeploymentName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dep.Status = appsv1.DeploymentStatus{
		ObservedGeneration: dep.Generation,
		Replicas:           1,
		UpdatedReplicas:    1,
		ReadyReplicas:      1,
		Conditions:         []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue}},
	}
	if _, err := kubeCS.AppsV1().Deployments("as-pr-idem-system").UpdateStatus(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	readyTrue := true
	if _, err := kubeCS.DiscoveryV1().EndpointSlices("as-pr-idem-system").Create(ctx, &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "app-operator-webhook-ep",
			Namespace: "as-pr-idem-system",
			Labels:    map[string]string{discoveryv1.LabelServiceName: config.WebhookServiceName},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"10.0.0.3"}, Conditions: discoveryv1.EndpointConditions{Ready: &readyTrue}}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	// 2) Transition to Ready.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertHasEvent(t, drainEvents(recorder), "Normal Ready")
	recReady, err := state.Load(ctx, kubeCS, "pr-idem")
	if err != nil || recReady.AppliedDigest == "" {
		t.Fatalf("expected AppliedDigest saved on Ready record, rec=%+v err=%v", recReady, err)
	}

	// 3) Steady-state re-reconcile must skip kube.Apply (zero Deployment updates) and preserve UpdatedAt.
	var depUpdates int
	kubeCS.PrependReactor("update", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		depUpdates++
		return false, nil, nil
	})
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if depUpdates != 0 {
		t.Fatalf("expected 0 Deployment updates on steady-state reconcile, got %d", depUpdates)
	}
	recAfter, err := state.Load(ctx, kubeCS, "pr-idem")
	if err != nil {
		t.Fatal(err)
	}
	if recAfter.Phase != state.PhaseReady {
		t.Fatalf("expected Phase=%s on steady-state poll, got %s", state.PhaseReady, recAfter.Phase)
	}
	if !recAfter.UpdatedAt.Equal(recReady.UpdatedAt) {
		t.Fatalf("expected UpdatedAt preserved on steady-state poll (%v -> %v)", recReady.UpdatedAt, recAfter.UpdatedAt)
	}

	// 4) Modifying BundleConfigMap changes digest and triggers re-apply.
	var curCM corev1.ConfigMap
	if err := cl.Get(ctx, types.NamespacedName{Namespace: config.PlatformNamespace, Name: cm.Name}, &curCM); err != nil {
		t.Fatal(err)
	}
	curDocs, err := manifest.DecodeBundleConfigMap(&curCM)
	if err != nil {
		t.Fatal(err)
	}
	if err := manifest.SetBundleConfigMapDoc(&curCM, "deployment.yaml", append(curDocs["deployment.yaml"], []byte("\n# digest bump\n")...)); err != nil {
		t.Fatal(err)
	}
	if err := cl.Update(ctx, &curCM); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if depUpdates != 1 {
		t.Fatalf("expected 1 Deployment update after BundleConfigMap digest change, got %d", depUpdates)
	}
	assertHasEvent(t, drainEvents(recorder), "Normal Applied")

	// 5) Delete emits Normal Deleted.
	var toDel platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &toDel); err != nil {
		t.Fatal(err)
	}
	if err := cl.Delete(ctx, &toDel); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertHasEvent(t, drainEvents(recorder), "Normal Deleted")
}

func TestMapConfigMapToPreviewSlices(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	cmA, psA := newTestSubmission(t, "pr-map-a")
	cmB, psB := newTestSubmission(t, "pr-map-b")
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(cmA, psA, cmB, psB).
		Build()
	r := &PreviewSliceReconciler{Client: cl, Scheme: scheme}

	reqs := r.mapConfigMapToPreviewSlices(ctx, cmA)
	if len(reqs) != 1 || reqs[0].Name != "pr-map-a" || reqs[0].Namespace != config.PlatformNamespace {
		t.Fatalf("expected single request for pr-map-a, got %+v", reqs)
	}
	otherNS := cmA.DeepCopy()
	otherNS.Namespace = "other-ns"
	if got := r.mapConfigMapToPreviewSlices(ctx, otherNS); len(got) != 0 {
		t.Fatalf("expected 0 requests for ConfigMap outside apislice-system, got %+v", got)
	}
	unrelated := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "unrelated", Namespace: config.PlatformNamespace}}
	if got := r.mapConfigMapToPreviewSlices(ctx, unrelated); len(got) != 0 {
		t.Fatalf("expected 0 requests for unrelated ConfigMap, got %+v", got)
	}
}

func TestReconcileMaxActiveSlicesQuota(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	cm1, ps1 := newTestSubmission(t, "pr-q1")
	ps1.Finalizers = []string{FinalizerName}
	ps1.Status.Phase = PhaseReady
	cm2, ps2 := newTestSubmission(t, "pr-q2")

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(cm1, ps1, cm2, ps2).
		Build()
	kc, kubeCS, _ := newFakeKubeClients("pr-q2")
	recorder := events.NewFakeRecorder(16)

	r := &PreviewSliceReconciler{
		Client:          cl,
		Scheme:          scheme,
		KubeClients:     kc,
		MaxActiveSlices: 1,
		Recorder:        recorder,
	}
	req2 := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-q2"}}

	// Add finalizer first.
	if _, err := r.Reconcile(ctx, req2); err != nil {
		t.Fatal(err)
	}
	beforeQuota := testutil.ToFloat64(quotaRejectionsTotal)
	res, err := r.Reconcile(ctx, req2)
	if err != nil {
		t.Fatalf("quota pending reconcile returned error: %v", err)
	}
	if res.RequeueAfter != 15*time.Second {
		t.Fatalf("expected 15s requeue on QuotaExceeded, got %+v", res)
	}
	if afterQuota := testutil.ToFloat64(quotaRejectionsTotal); afterQuota != beforeQuota+1 {
		t.Fatalf("expected quota_rejections_total to increment (%v -> %v)", beforeQuota, afterQuota)
	}
	var got2 platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req2.NamespacedName, &got2); err != nil {
		t.Fatal(err)
	}
	if got2.Status.Phase != PhasePending {
		t.Fatalf("expected Phase=%s when over quota, got %q", PhasePending, got2.Status.Phase)
	}
	if _, err := kubeCS.CoreV1().Namespaces().Get(ctx, "as-pr-q2-system", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("quota-deferred slice must not create system NS, got err=%v", err)
	}
	assertHasEvent(t, drainEvents(recorder), "Warning QuotaExceeded")

	// Existing active slice pr-q1 MUST still reconcile cleanly even while at capacity.
	req1 := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-q1"}}
	if _, err := r.Reconcile(ctx, req1); err != nil {
		t.Fatalf("existing slice reconcile must not fail under quota: %v", err)
	}
	if _, err := kubeCS.CoreV1().Namespaces().Get(ctx, "as-pr-q1-system", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected existing slice pr-q1 applied despite capacity limit: %v", err)
	}

	// Deleting pr-q1 (completing its finalizer teardown) frees capacity; pr-q2 transitions to Applying.
	var cur1 platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req1.NamespacedName, &cur1); err != nil {
		t.Fatal(err)
	}
	if err := cl.Delete(ctx, &cur1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req1); err != nil {
		t.Fatalf("pr-q1 teardown reconcile failed: %v", err)
	}
	if _, err := r.Reconcile(ctx, req2); err != nil {
		t.Fatalf("pr-q2 admission after slot freed failed: %v", err)
	}
	if err := cl.Get(ctx, req2.NamespacedName, &got2); err != nil {
		t.Fatal(err)
	}
	if got2.Status.Phase != PhaseApplying {
		t.Fatalf("expected pr-q2 to advance to Applying after slot freed, got %q", got2.Status.Phase)
	}
}

func TestReconcilePSARestrictedAndNetworkPolicy(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	cm, ps := newTestSubmission(t, "pr-hard")
	ps.Spec.EnforcePSARestricted = true
	ps.Spec.NetworkPolicy = true

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(cm, ps).
		Build()
	kc, kubeCS, _ := newFakeKubeClients("pr-hard")

	r := &PreviewSliceReconciler{
		Client:             cl,
		Scheme:             scheme,
		KubeClients:        kc,
		DefaultProxyImage:  "example.local/apislice:e2e",
		AllowedProxyImages: []string{"example.local/apislice:"},
		DeleteTimeout:      200 * time.Millisecond,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-hard"}}

	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("hardened apply reconcile failed: %v", err)
	}

	sysNS, err := kubeCS.CoreV1().Namespaces().Get(ctx, "as-pr-hard-system", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sysNS.Labels[config.LabelPSAEnforce] != "restricted" {
		t.Fatalf("expected PSA restricted label on system NS, got %v", sysNS.Labels)
	}
	tenNS, err := kubeCS.CoreV1().Namespaces().Get(ctx, "as-pr-hard-team-alpha", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if tenNS.Labels[config.LabelPSAEnforce] != "restricted" {
		t.Fatalf("expected PSA restricted label on tenant NS, got %v", tenNS.Labels)
	}
	if _, err := kubeCS.NetworkingV1().NetworkPolicies("as-pr-hard-system").Get(ctx, config.SystemNetworkPolicyName, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected %s NetworkPolicy created: %v", config.SystemNetworkPolicyName, err)
	}

	var got platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
		t.Fatal(err)
	}
	if err := cl.Delete(ctx, &got); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("hardened delete reconcile failed: %v", err)
	}
	if _, err := kubeCS.NetworkingV1().NetworkPolicies("as-pr-hard-system").Get(ctx, config.SystemNetworkPolicyName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected NetworkPolicy deleted on teardown, got err=%v", err)
	}
}

func TestReconcilePhaseASecurityAndExtendedTTL(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)

	t.Run("PreviewSlice name != spec.previewID rejected", func(t *testing.T) {
		cm, ps := newTestSubmission(t, "pr-real")
		ps.Name = "pr-impostor"
		cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).WithObjects(cm, ps).Build()
		kc, _, _ := newFakeKubeClients("pr-real")
		r := &PreviewSliceReconciler{Client: cl, Scheme: scheme, KubeClients: kc}
		req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-impostor"}}
		_, _ = r.Reconcile(ctx, req) // finalizer
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		var got platformv1alpha1.PreviewSlice
		if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
			t.Fatal(err)
		}
		if got.Status.Phase != PhaseFailed || !strings.Contains(got.Status.Message, "must equal spec.previewID") {
			t.Fatalf("expected PreviewIDMismatch failure, got phase=%q msg=%q", got.Status.Phase, got.Status.Message)
		}
	})

	t.Run("unapproved extraAllowedResources rejected by platform policy", func(t *testing.T) {
		cm, ps := newTestSubmission(t, "pr-ext")
		ps.Spec.ExtraAllowedResources = []platformv1alpha1.PreviewSliceAllowedResource{
			{APIGroup: "batch", Resources: []string{"jobs"}},
		}
		cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).WithObjects(cm, ps).Build()
		kc, _, _ := newFakeKubeClients("pr-ext")
		r := &PreviewSliceReconciler{Client: cl, Scheme: scheme, KubeClients: kc} // AllowedExtraResources empty
		req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-ext"}}
		_, _ = r.Reconcile(ctx, req)
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		var got platformv1alpha1.PreviewSlice
		if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
			t.Fatal(err)
		}
		if got.Status.Phase != PhaseFailed || !strings.Contains(got.Status.Message, "unapproved spec.extraAllowedResources") {
			t.Fatalf("expected unapproved extraAllowedResources failure, got phase=%q msg=%q", got.Status.Phase, got.Status.Message)
		}
	})

	t.Run("spec.extendedAt resets TTL origin", func(t *testing.T) {
		now := time.Now().UTC()
		cm, ps := newTestSubmission(t, "pr-ttl")
		ps.CreationTimestamp = metav1.NewTime(now.Add(-20 * time.Hour))
		extAt := metav1.NewTime(now.Add(-1 * time.Hour))
		ps.Spec.TTL = "12h"
		ps.Spec.ExtendedAt = &extAt
		cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).WithObjects(cm, ps).Build()
		kc, _, _ := newFakeKubeClients("pr-ttl")
		r := &PreviewSliceReconciler{
			Client:      cl,
			Scheme:      scheme,
			KubeClients: kc,
			Now:         func() time.Time { return now },
		}
		req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-ttl"}}
		_, _ = r.Reconcile(ctx, req)
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		var got platformv1alpha1.PreviewSlice
		if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
			t.Fatal(err)
		}
		if !got.DeletionTimestamp.IsZero() {
			t.Fatalf("expected extended slice NOT to expire immediately, deletionTimestamp=%v", got.DeletionTimestamp)
		}
		wantExp := extAt.Add(12 * time.Hour).UTC().Truncate(time.Second)
		if got.Status.ExpiresAt == nil || !got.Status.ExpiresAt.Time.UTC().Truncate(time.Second).Equal(wantExp) {
			t.Fatalf("expected expiresAt=%v, got=%v", wantExp, got.Status.ExpiresAt)
		}
	})
}

func TestReconcileShardAPIProxyLifecycle(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)
	cm, ps := newTestSubmission(t, "pr-px-op")
	ps.Spec.Mode = string(config.ModeShard)
	ps.Spec.TargetGroup = ps.Spec.BaseGroup
	ps.Spec.APIProxy = &platformv1alpha1.PreviewSliceAPIProxy{
		Enabled: true,
		Image:   "example.local/apislice:e2e",
		Port:    16443,
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(cm, ps).
		Build()
	kc, kubeCS, _ := newFakeKubeClients("pr-px-op")
	r := &PreviewSliceReconciler{
		Client:             cl,
		Scheme:             scheme,
		KubeClients:        kc,
		DefaultProxyImage:  "example.local/apislice:e2e",
		AllowedProxyImages: []string{"example.local/apislice:"},
		DeleteTimeout:      200 * time.Millisecond,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-px-op"}}

	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("apiproxy apply reconcile failed: %v", err)
	}
	if _, err := kubeCS.CoreV1().Secrets("as-pr-px-op-system").Get(ctx, config.ProxyTLSSecretName, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected proxy TLS Secret created: %v", err)
	}
	if _, err := kubeCS.CoreV1().ConfigMaps("as-pr-px-op-system").Get(ctx, config.ProxyCAConfigMapName, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected proxy CA ConfigMap created: %v", err)
	}
	dep, err := kubeCS.AppsV1().Deployments("as-pr-px-op-system").Get(ctx, config.OperatorDeploymentName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(dep.Spec.Template.Spec.InitContainers) != 1 || dep.Spec.Template.Spec.InitContainers[0].Name != config.ProxySidecarName {
		t.Fatalf("expected apiproxy initContainer, got %+v", dep.Spec.Template.Spec.InitContainers)
	}

	var cur platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &cur); err != nil {
		t.Fatal(err)
	}
	if err := cl.Delete(ctx, &cur); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("apiproxy delete reconcile failed: %v", err)
	}
	if _, err := kubeCS.CoreV1().ConfigMaps("as-pr-px-op-system").Get(ctx, config.ProxyCAConfigMapName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected proxy CA ConfigMap deleted on teardown, got err=%v", err)
	}
}

func TestReconcileP0CrossSliceConfigMapProtectionAndRotation(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)

	// Evil PreviewSlice (name != spec.previewID) pointing bundleConfigMapName at victim's PreviewRecord ConfigMap MUST NOT delete it!
	victimRec := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "apislice-victim",
			Namespace: config.PlatformNamespace,
			Labels: map[string]string{
				config.LabelPreviewID: "victim",
				config.LabelManagedBy: config.LabelManagedByValue,
			},
		},
		Data: map[string]string{"record.json": "{}"},
	}
	evilPS := &platformv1alpha1.PreviewSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "evil",
			Namespace:  config.PlatformNamespace,
			Finalizers: []string{FinalizerName},
		},
		Spec: platformv1alpha1.PreviewSliceSpec{
			PreviewID:           "victim",
			Mode:                string(config.ModeShard),
			BundleConfigMapName: "apislice-victim",
		},
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).
		WithObjects(victimRec, evilPS).
		Build()
	kc, _, _ := newFakeKubeClients("evil")
	r := &PreviewSliceReconciler{Client: cl, Scheme: scheme, KubeClients: kc}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "evil"}}

	var cur platformv1alpha1.PreviewSlice
	if err := cl.Get(ctx, req.NamespacedName, &cur); err != nil {
		t.Fatal(err)
	}
	if err := cl.Delete(ctx, &cur); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("evil delete reconcile failed: %v", err)
	}
	var stillThere corev1.ConfigMap
	if err := cl.Get(ctx, types.NamespacedName{Namespace: config.PlatformNamespace, Name: "apislice-victim"}, &stillThere); err != nil {
		t.Fatalf("victim PreviewRecord ConfigMap MUST survive cross-slice delete: %v", err)
	}

	// Rotation threshold (min(ttl/3, 8h)) rotates 24h cert at <= 8h remaining (before 4h critical alert).
	_, kubeCS, _ := newFakeKubeClients("rot")
	rRot := &PreviewSliceReconciler{KubeClients: &kube.Clients{Kube: kubeCS}}
	first, err := rRot.loadOrGenerateProxyTLS(ctx, "as-rot-system", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kubeCS.CoreV1().Secrets("as-rot-system").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: config.ProxyTLSSecretName, Namespace: "as-rot-system"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"ca.crt": first.CABundle, "tls.crt": first.ServerCert, "tls.key": first.ServerKey},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// Advance clock to 7h before expiry -> MUST rotate and merge CA bundles.
	rRot.Now = func() time.Time { return first.NotAfter.Add(-7 * time.Hour) }
	rotated, err := rRot.loadOrGenerateProxyTLS(ctx, "as-rot-system", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if string(rotated.ServerCert) == string(first.ServerCert) {
		t.Fatal("expected proxy TLS rotation at 7h remaining (<= 8h window)")
	}
	if !strings.Contains(string(rotated.CABundle), strings.TrimSpace(string(first.CABundle))) {
		t.Fatal("expected dual-CA overlap on proxy TLS rotation")
	}

	// Missing BundleConfigMap sets PhasePending (not PhaseApplying) so quota slots aren't leaked.
	_, missingPS := newTestSubmission(t, "pr-nocm")
	missingPS.Finalizers = []string{FinalizerName}
	clNoCM := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).WithObjects(missingPS).Build()
	rNoCM := &PreviewSliceReconciler{Client: clNoCM, Scheme: scheme, KubeClients: kc}
	reqNoCM := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-nocm"}}
	if _, err := rNoCM.Reconcile(ctx, reqNoCM); err != nil {
		t.Fatalf("missing BundleConfigMap reconcile failed: %v", err)
	}
	var gotNoCM platformv1alpha1.PreviewSlice
	if err := clNoCM.Get(ctx, reqNoCM.NamespacedName, &gotNoCM); err != nil {
		t.Fatal(err)
	}
	if gotNoCM.Status.Phase != PhasePending {
		t.Fatalf("expected PhasePending when BundleConfigMap missing, got %q", gotNoCM.Status.Phase)
	}

	// Concurrent tryAdmitSlice with MaxActiveSlices=1 admits strictly 1 of N contenders.
	clRace := fake.NewClientBuilder().WithScheme(scheme).Build()
	rRace := &PreviewSliceReconciler{Client: clRace, Scheme: scheme, MaxActiveSlices: 1}
	const contenders = 8
	results := make(chan bool, contenders)
	for i := 0; i < contenders; i++ {
		name := "pr-r" + string(rune('a'+i))
		go func() {
			ok, _, err := rRace.tryAdmitSlice(ctx, name, false)
			if err != nil {
				t.Errorf("tryAdmitSlice error: %v", err)
			}
			results <- ok
		}()
	}
	admittedCount := 0
	for i := 0; i < contenders; i++ {
		if <-results {
			admittedCount++
		}
	}
	if admittedCount != 1 {
		t.Fatalf("expected strictly 1 admitted slice under MaxActiveSlices=1, got %d", admittedCount)
	}
}

func TestReconcileRejectsUnapprovedProxyImageAndTargetGroupMismatch(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)

	// 1) spec.targetGroup mismatch fails cleanly.
	cmMis, psMis := newTestSubmission(t, "pr-mis")
	psMis.Spec.TargetGroup = "wrong.group.example.io"
	psMis.Finalizers = []string{FinalizerName}
	clMis := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).WithObjects(cmMis, psMis).Build()
	kcMis, _, _ := newFakeKubeClients("pr-mis")
	rMis := &PreviewSliceReconciler{Client: clMis, Scheme: scheme, KubeClients: kcMis}
	reqMis := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-mis"}}
	if _, err := rMis.Reconcile(ctx, reqMis); err != nil {
		t.Fatal(err)
	}
	var gotMis platformv1alpha1.PreviewSlice
	if err := clMis.Get(ctx, reqMis.NamespacedName, &gotMis); err != nil {
		t.Fatal(err)
	}
	if gotMis.Status.Phase != PhaseFailed || !strings.Contains(gotMis.Status.Message, "targetGroup") {
		t.Fatalf("expected targetGroup mismatch failure, got phase=%q msg=%q", gotMis.Status.Phase, gotMis.Status.Message)
	}

	// 2) Unapproved CI spec.apiProxy.image is rejected by guardrail.
	cmImg, psImg := newTestSubmission(t, "pr-badimg")
	psImg.Finalizers = []string{FinalizerName}
	psImg.Spec.Mode = "shard"
	psImg.Spec.TargetGroup = psImg.Spec.BaseGroup
	psImg.Spec.APIProxy = &platformv1alpha1.PreviewSliceAPIProxy{
		Enabled: true,
		Image:   "untrusted.example.com/evil-proxy:latest",
		Port:    16443,
	}
	clImg := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).WithObjects(cmImg, psImg).Build()
	kcImg, _, _ := newFakeKubeClients("pr-badimg")
	rImg := &PreviewSliceReconciler{
		Client:             clImg,
		Scheme:             scheme,
		KubeClients:        kcImg,
		DefaultProxyImage:  "ghcr.io/sh05/kube-apislice:v0.1.0",
		AllowedProxyImages: []string{"ghcr.io/approved/"},
	}
	reqImg := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-badimg"}}
	if _, err := rImg.Reconcile(ctx, reqImg); err != nil {
		t.Fatal(err)
	}
	var gotImg platformv1alpha1.PreviewSlice
	if err := clImg.Get(ctx, reqImg.NamespacedName, &gotImg); err != nil {
		t.Fatal(err)
	}
	if gotImg.Status.Phase != PhaseFailed || !strings.Contains(gotImg.Status.Message, "--allowed-proxy-images") {
		t.Fatalf("expected unapproved proxy image rejection, got phase=%q msg=%q", gotImg.Status.Phase, gotImg.Status.Message)
	}
}

func TestReconcileDeleteFailedNeverAppliedSkipsFallbackRecord(t *testing.T) {
	ctx := context.Background()
	scheme := newTestScheme(t)

	_, ps := newTestSubmission(t, "pr-never")
	ps.Finalizers = []string{FinalizerName}
	ps.Status.Phase = PhaseFailed
	ps.Status.ApplySetID = ""
	ps.Status.SystemNamespace = ""

	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&platformv1alpha1.PreviewSlice{}).WithObjects(ps).Build()
	if err := cl.Delete(ctx, ps); err != nil {
		t.Fatalf("mark PreviewSlice for deletion: %v", err)
	}

	kc, kubeClient, _ := newFakeKubeClients("pr-never")
	cmCreates := 0
	kubeClient.PrependReactor("create", "configmaps", func(action k8stesting.Action) (bool, runtime.Object, error) {
		cmCreates++
		return true, nil, apierrors.NewInternalError(nil)
	})

	r := &PreviewSliceReconciler{
		Client:      cl,
		Scheme:      scheme,
		KubeClients: kc,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: config.PlatformNamespace, Name: "pr-never"}}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("Reconcile delete failed: %v", err)
	}
	if cmCreates != 0 {
		t.Fatalf("expected zero fallback PreviewRecord ConfigMap creates, got %d", cmCreates)
	}
	var got platformv1alpha1.PreviewSlice
	err := cl.Get(ctx, req.NamespacedName, &got)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected PreviewSlice removed once finalizer cleared, got err=%v phase=%q finalizers=%v", err, got.Status.Phase, got.Finalizers)
	}
}

func TestCountLiveCRsMultiGroup(t *testing.T) {
	ctx := context.Background()
	listKinds := map[schema.GroupVersionResource]string{
		{Group: "pr-mg.apps.example.io", Version: "v1alpha1", Resource: "spokeapps"}:   "SpokeAppList",
		{Group: "pr-mg.net.example.io", Version: "v1alpha1", Resource: "spokeroutes"}: "SpokeRouteList",
	}
	dynClient := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds,
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "pr-mg.apps.example.io/v1alpha1", "kind": "SpokeApp", "metadata": map[string]any{"name": "a1", "namespace": "as-pr-mg-team-alpha"}}},
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "pr-mg.net.example.io/v1alpha1", "kind": "SpokeRoute", "metadata": map[string]any{"name": "r1", "namespace": "as-pr-mg-team-alpha"}}},
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "pr-mg.net.example.io/v1alpha1", "kind": "SpokeRoute", "metadata": map[string]any{"name": "r2", "namespace": "as-pr-mg-team-alpha"}}},
	)
	r := &PreviewSliceReconciler{KubeClients: &kube.Clients{Dynamic: dynClient}}
	rec := &state.PreviewRecord{
		PreviewID:   "pr-mg",
		Mode:        config.ModeGroup,
		BaseGroup:   "apps.example.io",
		TargetGroup: "pr-mg.apps.example.io",
		CRDs: []state.CRDRecord{
			{Group: "apps.example.io", TargetGroup: "pr-mg.apps.example.io", Plural: "spokeapps", StorageVersion: "v1alpha1"},
			{Group: "net.example.io", TargetGroup: "pr-mg.net.example.io", Plural: "spokeroutes", StorageVersion: "v1alpha1"},
		},
	}
	if got := r.countLiveCRs(ctx, rec); got != 3 {
		t.Fatalf("expected 3 live CRs across two API groups, got %d", got)
	}
}

func TestFindUnapprovedExtraResourcesAccessLevels(t *testing.T) {
	approved := []config.AllowedResourceRule{
		{APIGroup: "storage.k8s.io", Resources: []string{"storageclasses"}, ReadOnly: true},
		{APIGroup: "batch", Resources: []string{"jobs"}, ReadOnly: false},
	}

	// Read-only approval permits read-only request.
	if got := findUnapprovedExtraResources([]config.AllowedResourceRule{
		{APIGroup: "storage.k8s.io", Resources: []string{"storageclasses"}, ReadOnly: true},
	}, approved); len(got) != 0 {
		t.Fatalf("expected read-only request to pass, got rejected: %v", got)
	}

	// Read-only approval rejects write request.
	if got := findUnapprovedExtraResources([]config.AllowedResourceRule{
		{APIGroup: "storage.k8s.io", Resources: []string{"storageclasses"}, ReadOnly: false},
	}, approved); len(got) != 1 || !strings.Contains(got[0], "storage.k8s.io/storageclasses") {
		t.Fatalf("expected write request to be rejected under read-only approval, got: %v", got)
	}

	// Write approval permits read-only request.
	if got := findUnapprovedExtraResources([]config.AllowedResourceRule{
		{APIGroup: "batch", Resources: []string{"jobs"}, ReadOnly: true},
	}, approved); len(got) != 0 {
		t.Fatalf("expected read-only request under write approval to pass, got rejected: %v", got)
	}
}
