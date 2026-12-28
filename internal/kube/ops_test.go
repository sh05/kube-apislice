package kube

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiextfake "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	dynfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

func TestExtendTTLCLIOnlyAndWithPreviewSlice(t *testing.T) {
	kubeClient := kubefake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}})
	apiExtClient := apiextfake.NewSimpleClientset()
	listKinds := map[schema.GroupVersionResource]string{
		previewSliceGVR: "PreviewSliceList",
	}
	dynClient := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	clients := &Clients{Kube: kubeClient, APIExt: apiExtClient, Dynamic: dynClient}

	if _, err := ExtendTTL(context.Background(), clients, ExtendOptions{PreviewID: "pr-ext", TTL: 0}); err == nil {
		t.Fatal("expected error for non-positive TTL")
	}
	if _, err := ExtendTTL(context.Background(), clients, ExtendOptions{PreviewID: "pr-missing", TTL: time.Hour}); err == nil {
		t.Fatal("expected error for missing PreviewRecord")
	}

	rec := &state.PreviewRecord{
		PreviewID:       "pr-ext",
		Mode:            config.ModeShard,
		BaseGroup:       "workloads.example.io",
		TargetGroup:     "workloads.example.io",
		SystemNamespace: config.SystemNamespace("pr-ext"),
		TTL:             "2h",
		Phase:           state.PhaseReady,
	}
	if err := state.Save(t.Context(), kubeClient, rec); err != nil {
		t.Fatal(err)
	}

	// 1. CLI-only slice (no PreviewSlice CR present).
	res1, err := ExtendTTL(context.Background(), clients, ExtendOptions{PreviewID: "pr-ext", TTL: 6 * time.Hour})
	if err != nil {
		t.Fatalf("ExtendTTL CLI-only failed: %v", err)
	}
	if res1.PreviousTTL != "2h" || res1.TTL != "6h0m0s" || res1.UpdatedPreviewSlice {
		t.Fatalf("unexpected CLI-only extend result: %+v", res1)
	}
	loaded, err := state.Load(t.Context(), kubeClient, "pr-ext")
	if err != nil || loaded.TTL != "6h0m0s" {
		t.Fatalf("expected persisted TTL=6h0m0s, got rec=%+v err=%v", loaded, err)
	}

	// 2. Operator mode slice (PreviewSlice CR exists -> spec.ttl patched).
	psObj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": platformv1alpha1.GroupVersion.String(),
			"kind":       "PreviewSlice",
			"metadata": map[string]any{
				"name":      "pr-ext",
				"namespace": config.PlatformNamespace,
			},
			"spec": map[string]any{
				"previewID": "pr-ext",
				"ttl":       "6h0m0s",
			},
		},
	}
	if _, err := dynClient.Resource(previewSliceGVR).Namespace(config.PlatformNamespace).Create(t.Context(), psObj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	res2, err := ExtendTTL(context.Background(), clients, ExtendOptions{PreviewID: "pr-ext", TTL: 12 * time.Hour})
	if err != nil {
		t.Fatalf("ExtendTTL operator mode failed: %v", err)
	}
	if res2.PreviousTTL != "6h0m0s" || res2.TTL != "12h0m0s" || !res2.UpdatedPreviewSlice {
		t.Fatalf("unexpected operator extend result: %+v", res2)
	}
	patched, err := dynClient.Resource(previewSliceGVR).Namespace(config.PlatformNamespace).Get(t.Context(), "pr-ext", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	gotTTL, _, _ := unstructured.NestedString(patched.Object, "spec", "ttl")
	if gotTTL != "12h0m0s" {
		t.Fatalf("expected PreviewSlice.spec.ttl=12h0m0s, got %q", gotTTL)
	}
}

func TestStreamControllerLogsNoPodsAndCustomDeployment(t *testing.T) {
	kubeClient := kubefake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace}})
	clients := &Clients{Kube: kubeClient}

	rec := &state.PreviewRecord{
		PreviewID:       "pr-logs",
		SystemNamespace: config.SystemNamespace("pr-logs"),
		OwnedResources: state.OwnedResources{
			Deployment: "custom-op",
		},
	}
	if err := state.Save(t.Context(), kubeClient, rec); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := StreamControllerLogs(context.Background(), clients, LogsOptions{PreviewID: "pr-logs", TailLines: 50}, &buf); err == nil || !strings.Contains(err.Error(), "custom-op") {
		t.Fatalf("expected actionable no-pods error naming selector custom-op, got: %v", err)
	}

	if _, err := kubeClient.CoreV1().Pods(rec.SystemNamespace).Create(t.Context(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "custom-op-abc",
			Namespace: rec.SystemNamespace,
			Labels:    map[string]string{"app.kubernetes.io/name": "custom-op"},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	buf.Reset()
	if err := StreamControllerLogs(context.Background(), clients, LogsOptions{PreviewID: "pr-logs", TailLines: 10, Since: 5 * time.Minute}, &buf); err != nil {
		t.Fatalf("StreamControllerLogs failed: %v", err)
	}
	if !strings.Contains(buf.String(), "fake logs") {
		t.Fatalf("expected fake logs stream output, got %q", buf.String())
	}
}
