package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/sh05/kube-apislice/internal/apiproxy"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/manifest"
)

func validateProxyPortFlag(port int) (int32, error) {
	if port != 0 && (port < 1024 || port > 65534) {
		return 0, fmt.Errorf("invalid --proxy-port %d (must be within 1024..65534)", port)
	}
	return int32(port), nil
}


func cmdAPIProxy(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("apiproxy", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:16443", "Loopback HTTPS listen address")
	healthAddr := fs.String("health-addr", "", "Optional plain HTTP /healthz listen address (e.g. :16444)")
	mode := fs.String("mode", "shard", "Proxy mode: shard, main, or group")
	group := fs.String("group", "", "Target API group (required in shard and main modes)")
	previewID := fs.String("preview-id", "", "Preview slice ID (required in shard mode or with --rewrite-namespaces)")
	managedPrefix := fs.String("managed-namespace-prefix", "", "Managed namespace prefix (defaults to as-<preview-id>- when --rewrite-namespaces is enabled)")
	rewriteNS := fs.Bool("rewrite-namespaces", false, "Prefix POST /api/v1/namespaces names and attach routing labels")
	tlsCert := fs.String("tls-cert", "", "Path to server TLS certificate PEM")
	tlsKey := fs.String("tls-key", "", "Path to server TLS private key PEM")
	upstream := fs.String("upstream", "", "Optional upstream API server URL (defaults to KUBERNETES_SERVICE_HOST/PORT)")
	upstreamCA := fs.String("upstream-ca", "", "Optional upstream CA bundle PEM path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	return apiproxy.Run(sigCtx, apiproxy.Config{
		ListenAddr:             *listen,
		HealthAddr:             *healthAddr,
		Mode:                   *mode,
		Group:                  *group,
		PreviewID:              *previewID,
		ManagedNamespacePrefix: *managedPrefix,
		RewriteNamespaces:      *rewriteNS,
		TLSCertFile:            *tlsCert,
		TLSKeyFile:             *tlsKey,
		UpstreamURL:            *upstream,
		UpstreamCAFile:         *upstreamCA,
	})
}

func cmdInjectProxy(args []string) error {
	fs := flag.NewFlagSet("inject-proxy", flag.ContinueOnError)
	input := fs.String("input", "", "Input YAML manifest path (use - for stdin)")
	output := fs.String("output", "", "Output YAML manifest path (defaults to stdout)")
	namespace := fs.String("namespace", "", "Target namespace for Secret/ConfigMap and Deployments")
	group := fs.String("group", "", "Base API group to filter in main mode (required)")
	proxyImage := fs.String("proxy-image", config.DefaultProxyImage, "Container image providing `apislice apiproxy`")
	proxyPort := fs.Int("proxy-port", int(config.DefaultProxyPort), "Loopback HTTPS port for apiproxy")
	certTTL := fs.Duration("cert-ttl", 0, "Optional localhost TLS certificate TTL (defaults to 8760h / 365d)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*input) == "" {
		return fmt.Errorf("--input is required (use - for stdin)")
	}
	if strings.TrimSpace(*group) == "" {
		return fmt.Errorf("--group is required")
	}
	var raw []byte
	var err error
	if *input == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(*input)
	}
	if err != nil {
		return fmt.Errorf("read input: %w", err)
	}
	validatedProxyPort, err := validateProxyPortFlag(*proxyPort)
	if err != nil {
		return err
	}
	out, err := manifest.InjectMainProxyYAML(raw, manifest.MainProxyInjectOptions{
		Namespace:  *namespace,
		Group:      *group,
		ProxyImage: *proxyImage,
		ProxyPort:  validatedProxyPort,
		CertTTL:    *certTTL,
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(*output) == "" || *output == "-" {
		fmt.Print(string(out))
		return nil
	}
	return os.WriteFile(*output, out, 0o600)
}

