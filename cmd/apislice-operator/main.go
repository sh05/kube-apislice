package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/operator"
	"github.com/sh05/kube-apislice/internal/version"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(platformv1alpha1.AddToScheme(scheme))
	utilruntime.Must(corev1.AddToScheme(scheme))
}

func main() {
	var (
		metricsBindAddr         string
		healthProbeBindAddr     string
		namespaceFlag           string
		deleteTimeout           time.Duration
		maxActiveSlices         int
		maxConcurrentReconciles int
		allowedExtraResources   string
		allowedProxyImages      string
		proxyImage              string
		leaderElect             bool
		showVersion             bool
	)
	flag.StringVar(&metricsBindAddr, "metrics-bind-address", "0", "Address for Prometheus metrics (0 disables).")
	flag.StringVar(&healthProbeBindAddr, "health-probe-bind-address", ":8081", "Address for health/readiness probes.")
	flag.StringVar(&namespaceFlag, "namespace", config.PlatformNamespace, "Control-plane namespace for PreviewSlice CRs and PreviewRecord state.")
	flag.DurationVar(&deleteTimeout, "delete-timeout", 10*time.Second, "Per-reconcile teardown wait before reporting DeleteStalled and requeuing.")
	flag.IntVar(&maxActiveSlices, "max-active-slices", 0, "Maximum concurrent active PreviewSlices (0 means unlimited).")
	flag.IntVar(&maxConcurrentReconciles, "max-concurrent-reconciles", 4, "Maximum concurrent PreviewSlice reconciles.")
	flag.StringVar(&allowedExtraResources, "allowed-extra-resources", "", "Comma-separated platform-approved extra RBAC resources (<group>:<resource>[:readonly], e.g. batch:jobs,storage.k8s.io:storageclasses:readonly).")
	flag.StringVar(&allowedProxyImages, "allowed-proxy-images", "", "Comma-separated allowed container image prefixes for CI spec.apiProxy.image overrides.")
	flag.StringVar(&proxyImage, "proxy-image", os.Getenv("APISLICE_PROXY_IMAGE"), "Default container image providing `apislice apiproxy` sidecar.")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Enable leader election for multi-replica operator deployments.")
	flag.BoolVar(&showVersion, "version", false, "Print build version metadata and exit.")
	opts := zap.Options{Development: true}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	if showVersion {
		fmt.Printf("apislice-operator %s\n", version.String())
		return
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog := ctrl.Log.WithName("setup")

	if namespaceFlag != "" {
		config.PlatformNamespace = namespaceFlag
	}
	approvedExtras, err := config.ParseAllowedExtraResourcesFlag(allowedExtraResources)
	if err != nil {
		setupLog.Error(err, "invalid --allowed-extra-resources")
		os.Exit(1)
	}

	cfg := ctrl.GetConfigOrDie()
	kubeClients, err := kube.NewClientsFromConfig(cfg)
	if err != nil {
		setupLog.Error(err, "unable to initialize kube clients")
		os.Exit(1)
	}

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                  scheme,
		Metrics:                 metricsserver.Options{BindAddress: metricsBindAddr},
		HealthProbeBindAddress:  healthProbeBindAddr,
		LeaderElection:          leaderElect,
		LeaderElectionID:        "apislice-operator.platform.apislice.sh05.dev",
		LeaderElectionNamespace: config.PlatformNamespace,
		Cache: cache.Options{
			DefaultNamespaces: map[string]cache.Config{
				config.PlatformNamespace: {},
			},
		},
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err := (&operator.PreviewSliceReconciler{
		Client:                  mgr.GetClient(),
		Scheme:                  mgr.GetScheme(),
		KubeClients:             kubeClients,
		DeleteTimeout:           deleteTimeout,
		MaxActiveSlices:         maxActiveSlices,
		MaxConcurrentReconciles: maxConcurrentReconciles,
		AllowedExtraResources:   approvedExtras,
		AllowedProxyImages:      config.ParseAllowedProxyImagesFlag(allowedProxyImages),
		DefaultProxyImage:       proxyImage,
		PlatformNamespace:       config.ResolvePlatformNamespace(namespaceFlag),
		Recorder:                mgr.GetEventRecorder("apislice-operator"),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "PreviewSlice")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up healthz")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up readyz")
		os.Exit(1)
	}

	setupLog.Info("starting apislice-operator", "watchNamespace", config.PlatformNamespace, "deleteTimeout", deleteTimeout)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running apislice-operator")
		os.Exit(1)
	}
}
