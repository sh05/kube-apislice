package apiproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/sh05/kube-apislice/internal/config"
)

const (
	defaultListenAddr     = "127.0.0.1:16443"
	defaultUpstreamCAFile = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	maxNamespaceBodyBytes = 2 << 20 // 2 MiB
	maxInspectBodyBytes   = 4 << 20 // 4 MiB
)

// Config configures the Kubernetes API shard/main reverse proxy sidecar.
type Config struct {
	ListenAddr             string
	HealthAddr             string
	Mode                   string
	Group                  string
	PreviewID              string
	ManagedNamespacePrefix string
	RewriteNamespaces      bool
	TLSCertFile            string
	TLSKeyFile             string
	UpstreamURL            string
	UpstreamCAFile         string
}

// Validate checks configuration completeness and invariants.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.ListenAddr) == "" {
		c.ListenAddr = defaultListenAddr
	}
	c.Mode = strings.ToLower(strings.TrimSpace(c.Mode))
	switch c.Mode {
	case "shard":
		if strings.TrimSpace(c.Group) == "" {
			return fmt.Errorf("--group is required in shard mode")
		}
		if err := config.ValidatePreviewID(c.PreviewID); err != nil {
			return fmt.Errorf("--preview-id invalid for shard mode: %w", err)
		}
	case "main":
		if strings.TrimSpace(c.Group) == "" {
			return fmt.Errorf("--group is required in main mode")
		}
	case "group":
		if c.RewriteNamespaces {
			if err := config.ValidatePreviewID(c.PreviewID); err != nil {
				return fmt.Errorf("--preview-id invalid when --rewrite-namespaces is enabled: %w", err)
			}
		}
	default:
		return fmt.Errorf("invalid --mode %q (must be shard, main, or group)", c.Mode)
	}
	if c.RewriteNamespaces && strings.TrimSpace(c.ManagedNamespacePrefix) == "" && c.PreviewID != "" {
		c.ManagedNamespacePrefix = config.NamespacePrefix(c.PreviewID)
	}
	if strings.TrimSpace(c.TLSCertFile) == "" || strings.TrimSpace(c.TLSKeyFile) == "" {
		return fmt.Errorf("--tls-cert and --tls-key are required")
	}
	return nil
}

func resolveUpstream(cfg Config) (*url.URL, string, error) {
	rawURL := strings.TrimSpace(cfg.UpstreamURL)
	if rawURL == "" {
		host := strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST"))
		port := strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_PORT"))
		if host == "" || port == "" {
			return nil, "", fmt.Errorf("upstream URL not set and KUBERNETES_SERVICE_HOST/KUBERNETES_SERVICE_PORT are empty")
		}
		rawURL = "https://" + net.JoinHostPort(host, port)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", fmt.Errorf("parse upstream URL %q: %w", rawURL, err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, "", fmt.Errorf("unsupported upstream URL scheme %q", u.Scheme)
	}
	caFile := strings.TrimSpace(cfg.UpstreamCAFile)
	if caFile == "" && u.Scheme == "https" {
		caFile = defaultUpstreamCAFile
	}
	return u, caFile, nil
}

// NewHandler constructs the HTTP handler implementing label-selector rewriting,
// single-item 404 isolation, streaming watch passthrough, and optional namespace rewriting.
func NewHandler(cfg Config, upstream *url.URL, transport http.RoundTripper) (http.Handler, error) {
	if upstream == nil {
		return nil, fmt.Errorf("upstream URL is required")
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	proxy := &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(upstream)
			pr.Out.Host = upstream.Host
		},
	}

	requiredSelector := ""
	switch cfg.Mode {
	case "shard":
		requiredSelector = fmt.Sprintf("%s=%s", config.LabelPreviewID, cfg.PreviewID)
	case "main":
		requiredSelector = "!" + config.LabelPreviewID
	}

	return &handler{
		cfg:              cfg,
		upstream:         upstream,
		transport:        transport,
		proxy:            proxy,
		requiredSelector: requiredSelector,
	}, nil
}

type handler struct {
	cfg              Config
	upstream         *url.URL
	transport        http.RoundTripper
	proxy            *httputil.ReverseProxy
	requiredSelector string
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cleanPath := path.Clean("/" + r.URL.Path)
	if r.Method == http.MethodGet && cleanPath == "/healthz" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
		return
	}

	if h.cfg.RewriteNamespaces && h.cfg.ManagedNamespacePrefix != "" &&
		r.Method == http.MethodPost && cleanPath == "/api/v1/namespaces" {
		if err := h.rewriteNamespaceCreate(w, r); err != nil {
			return
		}
		h.proxy.ServeHTTP(w, r)
		return
	}

	if h.cfg.Group != "" && (h.cfg.Mode == "shard" || h.cfg.Mode == "main") {
		info := parseTargetGroupPath(cleanPath, h.cfg.Group)
		if info.matched && info.kind != pathDiscovery && r.Method == http.MethodGet {
			q := r.URL.Query()
			if info.kind == pathCollection {
				merged := mergeLabelSelector(q.Get("labelSelector"), h.requiredSelector)
				q.Set("labelSelector", merged)
				r.URL.RawQuery = q.Encode()
				h.proxy.ServeHTTP(w, r)
				return
			}
			if info.kind == pathItem && q.Get("watch") == "" {
				h.handleItemGet(w, r, info)
				return
			}
		}
	}

	h.proxy.ServeHTTP(w, r)
}

type targetPathKind int

const (
	pathDiscovery targetPathKind = iota
	pathCollection
	pathItem
)

type targetPathInfo struct {
	matched   bool
	kind      targetPathKind
	namespace string
	resource  string
	name      string
}

func parseTargetGroupPath(cleanPath, group string) targetPathInfo {
	trimmed := strings.Trim(cleanPath, "/")
	if trimmed == "" {
		return targetPathInfo{}
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 || parts[0] != "apis" || parts[1] != group {
		return targetPathInfo{}
	}
	if len(parts) <= 3 {
		return targetPathInfo{matched: true, kind: pathDiscovery}
	}
	if parts[3] == "namespaces" {
		switch {
		case len(parts) == 6:
			return targetPathInfo{matched: true, kind: pathCollection, namespace: parts[4], resource: parts[5]}
		case len(parts) >= 7:
			return targetPathInfo{matched: true, kind: pathItem, namespace: parts[4], resource: parts[5], name: parts[6]}
		default:
			return targetPathInfo{matched: true, kind: pathDiscovery}
		}
	}
	if len(parts) == 4 {
		return targetPathInfo{matched: true, kind: pathCollection, resource: parts[3]}
	}
	return targetPathInfo{matched: true, kind: pathItem, resource: parts[3], name: parts[4]}
}

func mergeLabelSelector(existing, required string) string {
	required = strings.TrimSpace(required)
	if required == "" {
		return existing
	}
	existing = strings.TrimSpace(existing)
	if existing == "" {
		return required
	}
	for _, part := range strings.Split(existing, ",") {
		if strings.TrimSpace(part) == required {
			return existing
		}
	}
	return existing + "," + required
}

func (h *handler) rewriteNamespaceCreate(w http.ResponseWriter, r *http.Request) error {
	if r.Body == nil {
		return nil
	}
	defer func() { _ = r.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxNamespaceBodyBytes+1))
	if err != nil {
		writeStatusJSON(w, http.StatusBadRequest, "BadRequest", fmt.Sprintf("failed reading request body: %v", err))
		return err
	}
	if len(raw) > maxNamespaceBodyBytes {
		err := fmt.Errorf("request body exceeds %d bytes", maxNamespaceBodyBytes)
		writeStatusJSON(w, http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", err.Error())
		return err
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		// Pass through non-JSON bodies untouched so kube-apiserver produces the canonical error.
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.ContentLength = int64(len(raw))
		r.Header.Set("Content-Length", strconv.Itoa(len(raw)))
		return nil
	}
	meta, _ := obj["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		obj["metadata"] = meta
	}
	if name, ok := meta["name"].(string); ok && name != "" && !strings.HasPrefix(name, h.cfg.ManagedNamespacePrefix) {
		meta["name"] = h.cfg.ManagedNamespacePrefix + name
	}
	labels, _ := meta["labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
		meta["labels"] = labels
	}
	labels[config.LabelPreviewID] = h.cfg.PreviewID
	labels[config.LabelCreatedBy] = config.CreatedByPreviewController

	rewritten, err := json.Marshal(obj)
	if err != nil {
		writeStatusJSON(w, http.StatusInternalServerError, "InternalError", fmt.Sprintf("failed encoding rewritten namespace: %v", err))
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(rewritten))
	r.ContentLength = int64(len(rewritten))
	r.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
	return nil
}

func (h *handler) handleItemGet(w http.ResponseWriter, r *http.Request, info targetPathInfo) {
	if h.cfg.Mode == "shard" && h.cfg.ManagedNamespacePrefix != "" &&
		info.namespace != "" && !strings.HasPrefix(info.namespace, h.cfg.ManagedNamespacePrefix) {
		writeNotFound(w, info)
		return
	}

	outURL := *r.URL
	outURL.Scheme = h.upstream.Scheme
	outURL.Host = h.upstream.Host
	outURL.Path = singleJoiningSlash(h.upstream.Path, r.URL.Path)
	outReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, outURL.String(), nil)
	if err != nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", fmt.Sprintf("build upstream request: %v", err))
		return
	}
	copyRequestHeaders(outReq.Header, r.Header)

	resp, err := h.transport.RoundTrip(outReq)
	if err != nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", fmt.Sprintf("upstream request failed: %v", err))
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		copyResponseHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxInspectBodyBytes+1))
	if err != nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", fmt.Sprintf("read upstream response: %v", err))
		return
	}
	if len(body) > maxInspectBodyBytes {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", "upstream item response exceeded inspection size limit")
		return
	}

	var partial struct {
		Metadata *struct {
			Namespace string            `json:"namespace"`
			Labels    map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(body, &partial); err == nil && partial.Metadata != nil {
		previewLabel := partial.Metadata.Labels[config.LabelPreviewID]
		switch h.cfg.Mode {
		case "shard":
			if previewLabel != h.cfg.PreviewID {
				writeNotFound(w, info)
				return
			}
			if h.cfg.ManagedNamespacePrefix != "" &&
				partial.Metadata.Namespace != "" &&
				!strings.HasPrefix(partial.Metadata.Namespace, h.cfg.ManagedNamespacePrefix) {
				writeNotFound(w, info)
				return
			}
		case "main":
			if previewLabel != "" {
				writeNotFound(w, info)
				return
			}
		}
	}

	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func singleJoiningSlash(a, b string) string {
	aslash := strings.HasSuffix(a, "/")
	bslash := strings.HasPrefix(b, "/")
	switch {
	case aslash && bslash:
		return a + b[1:]
	case !aslash && !bslash:
		return a + "/" + b
	default:
		return a + b
	}
}

func copyRequestHeaders(dst, src http.Header) {
	for k, vv := range src {
		switch strings.ToLower(k) {
		case "connection", "proxy-connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade", "host":
			continue
		}
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

func copyResponseHeaders(dst, src http.Header) {
	for k, vv := range src {
		switch strings.ToLower(k) {
		case "connection", "proxy-connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade", "content-length":
			continue
		}
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

func writeNotFound(w http.ResponseWriter, info targetPathInfo) {
	msg := fmt.Sprintf("%s %q not found", info.resource, info.name)
	writeStatusJSON(w, http.StatusNotFound, "NotFound", msg)
}

func writeStatusJSON(w http.ResponseWriter, code int, reason, msg string) {
	payload := struct {
		Kind       string            `json:"kind"`
		APIVersion string            `json:"apiVersion"`
		Metadata   map[string]string `json:"metadata"`
		Status     string            `json:"status"`
		Message    string            `json:"message"`
		Reason     string            `json:"reason"`
		Code       int               `json:"code"`
	}{
		Kind:       "Status",
		APIVersion: "v1",
		Metadata:   map[string]string{},
		Status:     "Failure",
		Message:    msg,
		Reason:     reason,
		Code:       code,
	}
	b, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

// Run starts the TLS reverse proxy listener (and optional HTTP /healthz listener)
// and blocks until ctx is canceled or a server fails.
func Run(ctx context.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	upstream, caFile, err := resolveUpstream(cfg)
	if err != nil {
		return err
	}

	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
	if caFile != "" {
		caPEM, err := os.ReadFile(caFile)
		if err != nil {
			return fmt.Errorf("read upstream CA %s: %w", caFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return fmt.Errorf("failed parsing upstream CA PEM from %s", caFile)
		}
		tlsCfg.RootCAs = pool
	}

	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		TLSClientConfig:       tlsCfg,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 0, // Must stay 0 for long-lived Kubernetes WATCH streams.
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          100,
	}

	h, err := NewHandler(cfg, upstream, transport)
	if err != nil {
		return err
	}

	srvCert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		return fmt.Errorf("load server TLS keypair: %w", err)
	}
	rawLn, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddr, err)
	}
	tlsLn := tls.NewListener(rawLn, &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{srvCert},
	})

	apiSrv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       0,
		WriteTimeout:      0,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		if err := apiSrv.Serve(tlsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("apiproxy TLS server: %w", err)
		}
	}()

	// Start the plain HTTP /healthz listener ONLY after the TLS API listener is bound
	// so kubelet startupProbe never reports ready before loopback traffic is accepted.
	var healthSrv *http.Server
	if strings.TrimSpace(cfg.HealthAddr) != "" {
		healthLn, err := net.Listen("tcp", cfg.HealthAddr)
		if err != nil {
			_ = apiSrv.Close()
			return fmt.Errorf("listen health on %s: %w", cfg.HealthAddr, err)
		}
		healthMux := http.NewServeMux()
		healthMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok\n")
		})
		healthSrv = &http.Server{
			Handler:           healthMux,
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			if err := healthSrv.Serve(healthLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("apiproxy health server: %w", err)
			}
		}()
	}

	select {
	case <-ctx.Done():
	case err := <-errCh:
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if healthSrv != nil {
			_ = healthSrv.Shutdown(shutdownCtx)
		}
		_ = apiSrv.Shutdown(shutdownCtx)
		return err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if healthSrv != nil {
		_ = healthSrv.Shutdown(shutdownCtx)
	}
	return apiSrv.Shutdown(shutdownCtx)
}
