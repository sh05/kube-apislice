package main

import (
	"flag"
	"os"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	workloadsv1alpha1 "github.com/example/app-operator/api/v1alpha1"
	"github.com/example/app-operator/internal/controller"
	appwebhook "github.com/example/app-operator/internal/webhook"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(workloadsv1alpha1.AddToScheme(scheme))
}

func buildCacheSelector(previewID string) (labels.Selector, error) {
	if previewID != "" {
		return labels.SelectorFromSet(labels.Set{
			controller.LabelPreviewID: previewID,
		}), nil
	}
	sel := labels.NewSelector()
	managedReq, err := labels.NewRequirement(controller.LabelManagedBy, selection.Equals, []string{"app-operator"})
	if err != nil {
		return nil, err
	}
	notPreviewReq, err := labels.NewRequirement(controller.LabelPreviewID, selection.DoesNotExist, nil)
	if err != nil {
		return nil, err
	}
	return sel.Add(*managedReq, *notPreviewReq), nil
}

func buildCRCacheSelector(previewID string, shardMode bool) (labels.Selector, error) {
	if previewID == "" {
		sel := labels.NewSelector()
		notPreviewReq, err := labels.NewRequirement(controller.LabelPreviewID, selection.DoesNotExist, nil)
		if err != nil {
			return nil, err
		}
		return sel.Add(*notPreviewReq), nil
	}
	if shardMode {
		return labels.SelectorFromSet(labels.Set{
			controller.LabelPreviewID: previewID,
		}), nil
	}
	return nil, nil
}

func main() {
	var (
		handlerID              string
		previewID              string
		shardMode              bool
		managedNamespacePrefix string
		metricsBindAddress     string
		healthProbeBindAddr    string
		webhookCertDir         string
		webhookPort            int
	)
	flag.StringVar(&handlerID, "handler-id", "main", "Identifier reported in status and webhook error messages.")
	flag.StringVar(&previewID, "preview-id", "", "If set, scopes managed resource cache and owner labels to this apislice preview.")
	flag.BoolVar(&shardMode, "shard-mode", false, "If true, shares the base CRD and reconciles only CRs labeled with apislice.sh05.dev/preview-id=<preview-id>.")
	flag.StringVar(&managedNamespacePrefix, "managed-namespace-prefix", "", "Prefix prepended to controller-created runtime namespaces.")
	flag.StringVar(&metricsBindAddress, "metrics-bind-address", "0", "Address for metrics endpoint (0 disables).")
	flag.StringVar(&healthProbeBindAddr, "health-probe-bind-address", ":8081", "Address for health and readiness probes.")
	flag.StringVar(&webhookCertDir, "webhook-cert-dir", "/tmp/k8s-webhook-server/serving-certs", "Directory containing webhook TLS cert and key.")
	flag.IntVar(&webhookPort, "webhook-port", 9443, "Port for the webhook server.")
	opts := zap.Options{Development: true}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog := ctrl.Log.WithName("setup")

	sel, err := buildCacheSelector(previewID)
	if err != nil {
		setupLog.Error(err, "unable to build cache selector")
		os.Exit(1)
	}
	crSel, err := buildCRCacheSelector(previewID, shardMode)
	if err != nil {
		setupLog.Error(err, "unable to build CR cache selector")
		os.Exit(1)
	}
	byObj := map[client.Object]cache.ByObject{
		&corev1.Namespace{}:     {Label: sel},
		&appsv1.Deployment{}:    {Label: sel},
		&corev1.Service{}:       {Label: sel},
		&corev1.ResourceQuota{}: {Label: sel},
		&corev1.ConfigMap{}:     {Label: sel},
	}
	if crSel != nil {
		byObj[&workloadsv1alpha1.AppWorkload{}] = cache.ByObject{Label: crSel}
		byObj[&workloadsv1alpha1.AppRoute{}] = cache.ByObject{Label: crSel}
	}

	mgrOpts := ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsBindAddress},
		HealthProbeBindAddress: healthProbeBindAddr,
		Cache:                  cache.Options{ByObject: byObj},
		WebhookServer: webhook.NewServer(webhook.Options{
			Port:    webhookPort,
			CertDir: webhookCertDir,
		}),
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), mgrOpts)
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err := (&controller.AppWorkloadReconciler{
		Client:                 mgr.GetClient(),
		Scheme:                 mgr.GetScheme(),
		HandlerID:              handlerID,
		PreviewID:              previewID,
		ShardMode:              shardMode,
		ManagedNamespacePrefix: managedNamespacePrefix,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "AppWorkload")
		os.Exit(1)
	}

	if err := (&controller.AppRouteReconciler{
		Client:                 mgr.GetClient(),
		Scheme:                 mgr.GetScheme(),
		HandlerID:              handlerID,
		PreviewID:              previewID,
		ShardMode:              shardMode,
		ManagedNamespacePrefix: managedNamespacePrefix,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "AppRoute")
		os.Exit(1)
	}

	if err := appwebhook.SetupWebhookWithManager(mgr, handlerID); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "AppWorkload")
		os.Exit(1)
	}
	if err := appwebhook.SetupAppRouteWebhookWithManager(mgr, handlerID); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "AppRoute")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager",
		"handlerID", handlerID,
		"previewID", previewID,
		"shardMode", shardMode,
		"managedNamespacePrefix", managedNamespacePrefix,
		"group", workloadsv1alpha1.GroupVersion.Group,
	)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
