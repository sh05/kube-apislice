//go:build ignore

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func resolveGroups() (appsGroup, netGroup string, err error) {
	raw := strings.TrimSpace(os.Getenv("APISLICE_TARGET_GROUPS"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("APISLICE_TARGET_GROUP"))
	}
	if raw == "" {
		return "", "", fmt.Errorf("APISLICE_TARGET_GROUPS (or APISLICE_TARGET_GROUP) must be set")
	}
	for _, entry := range strings.Split(raw, ",") {
		g := strings.TrimSpace(entry)
		if g == "" {
			continue
		}
		if g == "apps.spoke.example.io" || strings.HasSuffix(g, ".apps.spoke.example.io") {
			appsGroup = g
		}
		if g == "net.spoke.example.io" || strings.HasSuffix(g, ".net.spoke.example.io") {
			netGroup = g
		}
	}
	if appsGroup == "" || netGroup == "" {
		return "", "", fmt.Errorf("expected both apps.spoke.example.io and net.spoke.example.io groups in %q", raw)
	}
	return appsGroup, netGroup, nil
}

func reconcileOnce(ctx context.Context, kubeClient *kubernetes.Clientset, dynClient dynamic.Interface, gvr schema.GroupVersionResource, kindLower string) {
	list, err := dynClient.Resource(gvr).Namespace(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		log.Printf("list %s.%s: %v", gvr.Resource, gvr.Group, err)
		return
	}
	for _, item := range list.Items {
		ns := item.GetNamespace()
		name := item.GetName()
		if ns == "" || name == "" {
			continue
		}
		cmName := kindLower + "-" + name
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      cmName,
				Namespace: ns,
			},
			Data: map[string]string{
				"reconciledGroup": gvr.Group,
			},
		}
		if existing, getErr := kubeClient.CoreV1().ConfigMaps(ns).Get(ctx, cmName, metav1.GetOptions{}); apierrors.IsNotFound(getErr) {
			if _, crErr := kubeClient.CoreV1().ConfigMaps(ns).Create(ctx, cm, metav1.CreateOptions{}); crErr != nil {
				log.Printf("create ConfigMap %s/%s: %v", ns, cmName, crErr)
				continue
			}
		} else if getErr == nil && existing.Data["reconciledGroup"] != gvr.Group {
			existing.Data = map[string]string{"reconciledGroup": gvr.Group}
			if _, upErr := kubeClient.CoreV1().ConfigMaps(ns).Update(ctx, existing, metav1.UpdateOptions{}); upErr != nil {
				log.Printf("update ConfigMap %s/%s: %v", ns, cmName, upErr)
				continue
			}
		}

		curPhase, _, _ := unstructured.NestedString(item.Object, "status", "phase")
		curGroup, _, _ := unstructured.NestedString(item.Object, "status", "reconciledGroup")
		if curPhase == "Ready" && curGroup == gvr.Group {
			continue
		}
		patch, _ := json.Marshal(map[string]any{
			"status": map[string]any{
				"phase":           "Ready",
				"reconciledGroup": gvr.Group,
			},
		})
		if _, pErr := dynClient.Resource(gvr).Namespace(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}, "status"); pErr != nil {
			log.Printf("patch status %s %s/%s: %v", gvr.Resource, ns, name, pErr)
		}
	}
}

func validateSpokeApp(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var review admissionv1.AdmissionReview
	if err := json.Unmarshal(body, &review); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	resp := &admissionv1.AdmissionResponse{
		UID:     review.Request.UID,
		Allowed: true,
	}
	var obj struct {
		Spec struct {
			Message string `json:"message"`
		} `json:"spec"`
	}
	if len(review.Request.Object.Raw) > 0 {
		if err := json.Unmarshal(review.Request.Object.Raw, &obj); err == nil && obj.Spec.Message == "deny-me" {
			resp.Allowed = false
			resp.Result = &metav1.Status{
				Code:    http.StatusForbidden,
				Message: "denied by injectable-operator webhook",
			}
		}
	}
	out := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "admission.k8s.io/v1",
			Kind:       "AdmissionReview",
		},
		Response: resp,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func main() {
	appsGroup, netGroup, err := resolveGroups()
	if err != nil {
		log.Fatalf("resolve target groups: %v", err)
	}
	log.Printf("starting injectable-operator (appsGroup=%s netGroup=%s)", appsGroup, netGroup)

	cfg, err := rest.InClusterConfig()
	if err != nil {
		log.Fatalf("in-cluster config: %v", err)
	}
	kubeClient, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		log.Fatalf("kube client: %v", err)
	}
	dynClient, err := dynamic.NewForConfig(cfg)
	if err != nil {
		log.Fatalf("dynamic client: %v", err)
	}

	healthMux := http.NewServeMux()
	healthMux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	healthMux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	healthSrv := &http.Server{
		Addr:              ":8081",
		Handler:           healthMux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if srvErr := healthSrv.ListenAndServe(); srvErr != nil && srvErr != http.ErrServerClosed {
			log.Fatalf("health server: %v", srvErr)
		}
	}()

	whMux := http.NewServeMux()
	whMux.HandleFunc("/validate-apps-spoke-example-io-v1alpha1-spokeapp", validateSpokeApp)
	whSrv := &http.Server{
		Addr:              ":9443",
		Handler:           whMux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if srvErr := whSrv.ListenAndServeTLS(
			"/tmp/k8s-webhook-server/serving-certs/tls.crt",
			"/tmp/k8s-webhook-server/serving-certs/tls.key",
		); srvErr != nil && srvErr != http.ErrServerClosed {
			log.Fatalf("webhook server: %v", srvErr)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	appsGVR := schema.GroupVersionResource{Group: appsGroup, Version: "v1alpha1", Resource: "spokeapps"}
	netGVR := schema.GroupVersionResource{Group: netGroup, Version: "v1alpha1", Resource: "spokeroutes"}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		reconcileOnce(ctx, kubeClient, dynClient, appsGVR, "spokeapp")
		reconcileOnce(ctx, kubeClient, dynClient, netGVR, "spokeroute")
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = healthSrv.Shutdown(shutdownCtx)
			_ = whSrv.Shutdown(shutdownCtx)
			return
		case <-ticker.C:
		}
	}
}
