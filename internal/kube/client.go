package kube

import (
	"fmt"
	"os"

	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Clients bundles typed, apiextensions, and dynamic Kubernetes clients.
type Clients struct {
	Config  *rest.Config
	Kube    kubernetes.Interface
	APIExt  apiextensionsclientset.Interface
	Dynamic dynamic.Interface
}

// NewClients loads an explicit kubeconfig/context, or uses in-cluster config when running inside a Pod
// without kubeconfig flags/env, falling back to standard clientcmd loading rules.
func NewClients(kubeconfigPath, contextName string) (*Clients, error) {
	if kubeconfigPath == "" && contextName == "" && os.Getenv("KUBECONFIG") == "" {
		if cfg, err := rest.InClusterConfig(); err == nil {
			return NewClientsFromConfig(cfg)
		}
	}
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfigPath != "" {
		loadingRules.ExplicitPath = kubeconfigPath
	}
	overrides := &clientcmd.ConfigOverrides{}
	if contextName != "" {
		overrides.CurrentContext = contextName
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig (path=%q context=%q): %w", kubeconfigPath, contextName, err)
	}
	return NewClientsFromConfig(cfg)
}

// NewClientsFromConfig constructs Clients from an existing rest.Config.
func NewClientsFromConfig(cfg *rest.Config) (*Clients, error) {
	kubeClient, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create kubernetes client: %w", err)
	}
	apiExtClient, err := apiextensionsclientset.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create apiextensions client: %w", err)
	}
	dynClient, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create dynamic client: %w", err)
	}
	return &Clients{
		Config:  cfg,
		Kube:    kubeClient,
		APIExt:  apiExtClient,
		Dynamic: dynClient,
	}, nil
}
