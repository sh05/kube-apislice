package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	widgetsv1alpha1 "github.com/example/vanilla-operator/api/v1alpha1"
)

func TestWidgetReconcilerCreateUpdateAndNotFound(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := widgetsv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	widget := &widgetsv1alpha1.Widget{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "demo",
			Namespace:  "team-alpha",
			Generation: 1,
		},
		Spec: widgetsv1alpha1.WidgetSpec{
			Message:  "hello",
			Replicas: 2,
		},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&widgetsv1alpha1.Widget{}).
		WithObjects(widget).
		Build()

	r := &WidgetReconciler{
		Client:     cl,
		Scheme:     scheme,
		InstanceID: "pod-1",
	}
	ctx := context.Background()
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "team-alpha", Name: "demo"}}

	// 1. Initial reconcile creates ConfigMap and marks Widget Ready.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("initial reconcile failed: %v", err)
	}
	var cm corev1.ConfigMap
	if err := cl.Get(ctx, types.NamespacedName{Namespace: "team-alpha", Name: "widget-demo"}, &cm); err != nil {
		t.Fatalf("expected managed ConfigMap widget-demo: %v", err)
	}
	if cm.Data["message"] != "hello" || cm.Data["replicas"] != "2" || cm.Data["reconciledBy"] != "pod-1" {
		t.Fatalf("unexpected ConfigMap data: %+v", cm.Data)
	}
	if len(cm.OwnerReferences) != 1 || cm.OwnerReferences[0].Name != "demo" {
		t.Fatalf("expected controller ownerReference to demo, got %+v", cm.OwnerReferences)
	}
	var got widgetsv1alpha1.Widget
	if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != "Ready" || got.Status.ObservedGeneration != 1 || got.Status.ReconciledBy != "pod-1" || got.Status.ConfigMapName != "widget-demo" {
		t.Fatalf("unexpected Widget status: %+v", got.Status)
	}

	// 2. Spec update reconciles ConfigMap and bumps observedGeneration.
	got.Spec.Message = "updated"
	got.Spec.Replicas = 4
	got.Generation = 2
	if err := cl.Update(ctx, &got); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("update reconcile failed: %v", err)
	}
	if err := cl.Get(ctx, types.NamespacedName{Namespace: "team-alpha", Name: "widget-demo"}, &cm); err != nil {
		t.Fatal(err)
	}
	if cm.Data["message"] != "updated" || cm.Data["replicas"] != "4" {
		t.Fatalf("expected updated ConfigMap data, got %+v", cm.Data)
	}
	if err := cl.Get(ctx, req.NamespacedName, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.ObservedGeneration != 2 {
		t.Fatalf("expected observedGeneration=2, got %d", got.Status.ObservedGeneration)
	}

	// 3. Missing Widget returns nil without error.
	if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "team-alpha", Name: "missing"}}); err != nil {
		t.Fatalf("expected nil error on missing Widget, got %v", err)
	}
}
