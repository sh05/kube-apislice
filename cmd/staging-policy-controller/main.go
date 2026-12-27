package main

import (
	"context"
	"flag"
	"os"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

const (
	labelWorkloadNamespace = "staging.example.io/workload-namespace"
	labelExpose            = "staging.example.io/expose"
	labelManagedBy         = "staging.example.io/managed-by"
	annotNetpolReconciled  = "staging.example.io/netpol-reconciled"
	annotReconciledBy      = "staging.example.io/reconciled-by"
	controllerName         = "staging-policy-controller"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
}

type servicePolicyReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

func (r *servicePolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var svc corev1.Service
	if err := r.Get(ctx, req.NamespacedName, &svc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !svc.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if svc.Labels[labelExpose] != "true" {
		return ctrl.Result{}, nil
	}

	var ns corev1.Namespace
	if err := r.Get(ctx, types.NamespacedName{Name: svc.Namespace}, &ns); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if ns.Labels[labelWorkloadNamespace] != "true" {
		return ctrl.Result{}, nil
	}

	np := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "staging-netpol-" + svc.Name,
			Namespace: svc.Namespace,
		},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, np, func() error {
		if np.Labels == nil {
			np.Labels = map[string]string{}
		}
		np.Labels[labelManagedBy] = controllerName
		np.Labels["app.kubernetes.io/name"] = svc.Name

		var ports []networkingv1.NetworkPolicyPort
		for _, p := range svc.Spec.Ports {
			proto := p.Protocol
			if proto == "" {
				proto = corev1.ProtocolTCP
			}
			tp := p.TargetPort
			if tp.IntVal == 0 && tp.StrVal == "" {
				tp = intstr.FromInt32(p.Port)
			}
			ports = append(ports, networkingv1.NetworkPolicyPort{
				Protocol: &proto,
				Port:     &tp,
			})
		}

		np.Spec = networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{
				MatchLabels: svc.Spec.Selector,
			},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{
				{
					Ports: ports,
				},
			},
		}
		return controllerutil.SetControllerReference(&svc, np, r.Scheme)
	})
	if err != nil {
		return ctrl.Result{}, err
	}

	if svc.Annotations[annotNetpolReconciled] != "true" || svc.Annotations[annotReconciledBy] != controllerName {
		base := svc.DeepCopy()
		if svc.Annotations == nil {
			svc.Annotations = map[string]string{}
		}
		svc.Annotations[annotNetpolReconciled] = "true"
		svc.Annotations[annotReconciledBy] = controllerName
		if err := r.Patch(ctx, &svc, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
		logger.Info("reconciled shared staging NetworkPolicy", "service", req.NamespacedName, "networkPolicy", np.Name)
	}
	return ctrl.Result{}, nil
}

func main() {
	var (
		metricsBindAddress  string
		healthProbeBindAddr string
	)
	flag.StringVar(&metricsBindAddress, "metrics-bind-address", "0", "Address for metrics endpoint (0 disables).")
	flag.StringVar(&healthProbeBindAddr, "health-probe-bind-address", ":8081", "Address for health and readiness probes.")
	opts := zap.Options{Development: true}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog := ctrl.Log.WithName("setup")

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsBindAddress},
		HealthProbeBindAddress: healthProbeBindAddr,
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err := ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Service{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Complete(&servicePolicyReconciler{
			Client: mgr.GetClient(),
			Scheme: mgr.GetScheme(),
		}); err != nil {
		setupLog.Error(err, "unable to create controller")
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

	setupLog.Info("starting staging-policy-controller")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
