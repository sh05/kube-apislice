package apiproxy

import (
	"bytes"
	"compress/gzip"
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
	"sync"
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

func parseProxyGroups(raw string) map[string]bool {
	out := map[string]bool{}
	for _, entry := range strings.Split(raw, ",") {
		g := strings.TrimSpace(entry)
		if g != "" {
			out[g] = true
		}
	}
	return out
}

// Validate checks configuration completeness and invariants.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.ListenAddr) == "" {
		c.ListenAddr = defaultListenAddr
	}
	c.Mode = strings.ToLower(strings.TrimSpace(c.Mode))
	switch c.Mode {
	case "shard":
		if len(parseProxyGroups(c.Group)) == 0 {
			return fmt.Errorf("--group is required in shard mode")
		}
		if err := config.ValidatePreviewID(c.PreviewID); err != nil {
			return fmt.Errorf("--preview-id invalid for shard mode: %w", err)
		}
	case "main":
		if len(parseProxyGroups(c.Group)) == 0 {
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
		groups:           parseProxyGroups(cfg.Group),
		upstream:         upstream,
		transport:        transport,
		proxy:            proxy,
		requiredSelector: requiredSelector,
	}, nil
}

type handler struct {
	cfg              Config
	groups           map[string]bool
	upstream         *url.URL
	transport        http.RoundTripper
	proxy            *httputil.ReverseProxy
	requiredSelector string
	nsMu             sync.RWMutex
	rewrittenNS      map[string]string
}

var protectedSystemNamespaces = map[string]bool{
	"default":          true,
	"kube-system":      true,
	"kube-public":      true,
	"kube-node-lease":  true,
	"apislice-system":  true,
}

func (h *handler) recordRewrittenNS(logical, prefixed string) {
	if logical == "" || prefixed == "" || logical == prefixed {
		return
	}
	h.nsMu.Lock()
	if h.rewrittenNS == nil {
		h.rewrittenNS = map[string]string{}
	}
	h.rewrittenNS[logical] = prefixed
	h.nsMu.Unlock()
}

func (h *handler) lookupRewrittenNS(ns string) (string, bool) {
	h.nsMu.RLock()
	prefixed, ok := h.rewrittenNS[ns]
	h.nsMu.RUnlock()
	return prefixed, ok
}

func extractNamespaceFromPath(cleanPath string) (ns string, idx int, parts []string, ok bool) {
	trimmed := strings.Trim(cleanPath, "/")
	if trimmed == "" {
		return "", 0, nil, false
	}
	parts = strings.Split(trimmed, "/")
	// /api/v1/namespaces/<ns>[/...]
	if len(parts) >= 4 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "namespaces" {
		return parts[3], 3, parts, true
	}
	// /apis/<group>/<version>/namespaces/<ns>[/...]
	if len(parts) >= 5 && parts[0] == "apis" && parts[3] == "namespaces" {
		return parts[4], 4, parts, true
	}
	return "", 0, nil, false
}

func (h *handler) rewriteNamespacePathIfNeeded(ctx context.Context, r *http.Request, cleanPath string) string {
	if !h.cfg.RewriteNamespaces || h.cfg.ManagedNamespacePrefix == "" {
		return cleanPath
	}
	ns, idx, parts, ok := extractNamespaceFromPath(cleanPath)
	if !ok || ns == "" || strings.HasPrefix(ns, h.cfg.ManagedNamespacePrefix) || protectedSystemNamespaces[ns] {
		return cleanPath
	}
	// Always rewrite direct Namespace requests (GET/PUT/PATCH/DELETE on the Namespace object itself
	// and its status/finalize subresources) so Get-or-Create never collides with main's identically named namespace.
	isDirectNamespaceReq := parts[0] == "api" && parts[1] == "v1" && parts[2] == "namespaces" &&
		(len(parts) == 4 || (len(parts) == 5 && (parts[4] == "status" || parts[4] == "finalize")))
	if isDirectNamespaceReq {
		parts[idx] = h.cfg.ManagedNamespacePrefix + ns
		return "/" + strings.Join(parts, "/")
	}
	target, known := h.lookupRewrittenNS(ns)
	if !known {
		// Probe upstream to handle proxy restarts or pre-existing slice-created namespaces transparently.
		candidate := h.cfg.ManagedNamespacePrefix + ns
		checkURL := url.URL{
			Scheme: h.upstream.Scheme,
			Host:   h.upstream.Host,
			Path:   singleJoiningSlash(h.upstream.Path, "/api/v1/namespaces/"+candidate),
		}
		probeReq, err := http.NewRequestWithContext(ctx, http.MethodGet, checkURL.String(), nil)
		if err == nil {
			copyRequestHeaders(probeReq.Header, r.Header)
			probeReq.Header.Del("Accept-Encoding")
			probeReq.Header.Del("Content-Type")
			probeReq.Header.Del("Content-Length")
			probeReq.Header.Set("Accept", "application/json")
			if resp, rerr := h.transport.RoundTrip(probeReq); rerr == nil {
				func() {
					defer func() { _ = resp.Body.Close() }()
					if resp.StatusCode != http.StatusOK {
						return
					}
					body, berr := readInspectBody(resp)
					if berr != nil {
						return
					}
					var partial struct {
						Metadata *itemMetadata `json:"metadata"`
					}
					if json.Unmarshal(body, &partial) == nil && partial.Metadata != nil &&
						partial.Metadata.Labels[config.LabelPreviewID] == h.cfg.PreviewID {
						target = candidate
						known = true
						h.recordRewrittenNS(ns, candidate)
					}
				}()
			}
		}
	}
	if !known {
		return cleanPath
	}
	parts[idx] = target
	return "/" + strings.Join(parts, "/")
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cleanPath := path.Clean("/" + r.URL.Path)
	r.URL.Path = cleanPath
	r.URL.RawPath = ""
	if r.Method == http.MethodGet && cleanPath == "/healthz" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
		return
	}

	if h.cfg.RewriteNamespaces && h.cfg.ManagedNamespacePrefix != "" {
		if r.Method == http.MethodPost && cleanPath == "/api/v1/namespaces" {
			if err := h.rewriteNamespaceCreate(w, r); err != nil {
				return
			}
			h.proxy.ServeHTTP(w, r)
			return
		}
		if rewritten := h.rewriteNamespacePathIfNeeded(r.Context(), r, cleanPath); rewritten != cleanPath {
			cleanPath = rewritten
			r.URL.Path = cleanPath
			r.URL.RawPath = ""
		}
	}

	if len(h.groups) > 0 && (h.cfg.Mode == "shard" || h.cfg.Mode == "main") {
		info := parseTargetGroupPath(cleanPath, h.groups)
		if info.matched && info.kind != pathDiscovery {
			q := r.URL.Query()
			watchVal := strings.ToLower(strings.TrimSpace(q.Get("watch")))
			isWatch := watchVal == "true" || watchVal == "1"
			switch r.Method {
			case http.MethodGet:
				if info.kind == pathCollection || isWatch {
					if h.cfg.Mode == "shard" && h.cfg.ManagedNamespacePrefix != "" &&
						info.namespace != "" && !strings.HasPrefix(info.namespace, h.cfg.ManagedNamespacePrefix) {
						writeNotFound(w, info)
						return
					}
					merged := mergeLabelSelector(q.Get("labelSelector"), h.requiredSelector)
					q.Set("labelSelector", merged)
					r.URL.RawQuery = q.Encode()
					h.proxy.ServeHTTP(w, r)
					return
				}
				h.handleItemGet(w, r, info, false)
				return
			case http.MethodHead:
				if info.kind == pathItem {
					h.handleItemGet(w, r, info, true)
					return
				}
			case http.MethodPut, http.MethodPatch, http.MethodDelete:
				if info.kind == pathItem {
					if !h.authorizeItemMutation(w, r, info) {
						return
					}
				}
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
	itemPath  string
}

func parseTargetGroupPath(cleanPath string, groups map[string]bool) targetPathInfo {
	trimmed := strings.Trim(cleanPath, "/")
	if trimmed == "" {
		return targetPathInfo{}
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 || parts[0] != "apis" || !groups[parts[1]] {
		return targetPathInfo{}
	}
	if len(parts) <= 3 {
		return targetPathInfo{matched: true, kind: pathDiscovery}
	}
	// Legacy watch endpoints: /apis/<group>/<version>/watch/...
	if parts[3] == "watch" {
		if len(parts) >= 7 && parts[4] == "namespaces" {
			return targetPathInfo{matched: true, kind: pathCollection, namespace: parts[5], resource: parts[6]}
		}
		if len(parts) >= 5 {
			return targetPathInfo{matched: true, kind: pathCollection, resource: parts[4]}
		}
		return targetPathInfo{matched: true, kind: pathCollection}
	}
	if parts[3] == "namespaces" {
		switch {
		case len(parts) == 6:
			return targetPathInfo{matched: true, kind: pathCollection, namespace: parts[4], resource: parts[5]}
		case len(parts) >= 7:
			return targetPathInfo{
				matched:   true,
				kind:      pathItem,
				namespace: parts[4],
				resource:  parts[5],
				name:      parts[6],
				itemPath:  "/" + strings.Join(parts[:7], "/"),
			}
		default:
			return targetPathInfo{matched: true, kind: pathDiscovery}
		}
	}
	if len(parts) == 4 {
		return targetPathInfo{matched: true, kind: pathCollection, resource: parts[3]}
	}
	return targetPathInfo{
		matched:  true,
		kind:     pathItem,
		resource: parts[3],
		name:     parts[4],
		itemPath: "/" + strings.Join(parts[:5], "/"),
	}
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
		prefixed := h.cfg.ManagedNamespacePrefix + name
		meta["name"] = prefixed
		h.recordRewrittenNS(name, prefixed)
	} else if genName, ok := meta["generateName"].(string); ok && genName != "" && !strings.HasPrefix(genName, h.cfg.ManagedNamespacePrefix) {
		meta["generateName"] = h.cfg.ManagedNamespacePrefix + genName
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
	r.TransferEncoding = nil
	r.ContentLength = int64(len(rewritten))
	r.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
	return nil
}

type itemMetadata struct {
	Namespace string            `json:"namespace"`
	Labels    map[string]string `json:"labels"`
}

func acceptAllowsJSON(accept string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(accept))
	if strings.Contains(trimmed, "as=table") {
		return false
	}
	if trimmed == "" {
		return true
	}
	return strings.Contains(trimmed, "application/json") || strings.Contains(trimmed, "*/*")
}

func readInspectBody(resp *http.Response) ([]byte, error) {
	reader := io.Reader(resp.Body)
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("open gzip upstream response: %w", err)
		}
		defer func() { _ = zr.Close() }()
		reader = zr
	}
	body, err := io.ReadAll(io.LimitReader(reader, maxInspectBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read upstream response: %w", err)
	}
	if len(body) > maxInspectBodyBytes {
		return nil, fmt.Errorf("upstream item response exceeded inspection size limit")
	}
	return body, nil
}

func (h *handler) itemVisible(meta *itemMetadata) bool {
	previewLabel := meta.Labels[config.LabelPreviewID]
	switch h.cfg.Mode {
	case "shard":
		if previewLabel != h.cfg.PreviewID {
			return false
		}
		if h.cfg.ManagedNamespacePrefix != "" &&
			meta.Namespace != "" &&
			!strings.HasPrefix(meta.Namespace, h.cfg.ManagedNamespacePrefix) {
			return false
		}
		return true
	case "main":
		return previewLabel == ""
	default:
		return true
	}
}

func (h *handler) handleItemGet(w http.ResponseWriter, r *http.Request, info targetPathInfo, headOnly bool) {
	if h.cfg.Mode == "shard" && h.cfg.ManagedNamespacePrefix != "" &&
		info.namespace != "" && !strings.HasPrefix(info.namespace, h.cfg.ManagedNamespacePrefix) {
		writeNotFound(w, info)
		return
	}
	if !acceptAllowsJSON(r.Header.Get("Accept")) {
		writeStatusJSON(w, http.StatusNotAcceptable, "NotAcceptable", "apiproxy requires JSON item responses for shard isolation")
		return
	}

	outURL := *r.URL
	outURL.Scheme = h.upstream.Scheme
	outURL.Host = h.upstream.Host
	outURL.Path = singleJoiningSlash(h.upstream.Path, r.URL.Path)
	outURL.RawPath = ""
	outReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, outURL.String(), nil)
	if err != nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", fmt.Sprintf("build upstream request: %v", err))
		return
	}
	copyRequestHeaders(outReq.Header, r.Header)
	outReq.Header.Del("Accept-Encoding")
	outReq.Header.Set("Accept", "application/json")

	resp, err := h.transport.RoundTrip(outReq)
	if err != nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", fmt.Sprintf("upstream request failed: %v", err))
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		copyResponseHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		if !headOnly {
			_, _ = io.Copy(w, resp.Body)
		}
		return
	}

	body, err := readInspectBody(resp)
	if err != nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", err.Error())
		return
	}

	var partial struct {
		Kind     string        `json:"kind"`
		Metadata *itemMetadata `json:"metadata"`
	}
	if err := json.Unmarshal(body, &partial); err != nil || partial.Kind == "Table" || partial.Metadata == nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", "failed to inspect upstream item metadata for shard isolation")
		return
	}
	if !h.itemVisible(partial.Metadata) {
		writeNotFound(w, info)
		return
	}

	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Encoding")
	if headOnly {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(resp.StatusCode)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func (h *handler) authorizeItemMutation(w http.ResponseWriter, r *http.Request, info targetPathInfo) bool {
	if h.cfg.Mode == "shard" && h.cfg.ManagedNamespacePrefix != "" &&
		info.namespace != "" && !strings.HasPrefix(info.namespace, h.cfg.ManagedNamespacePrefix) {
		writeNotFound(w, info)
		return false
	}
	checkURL := url.URL{
		Scheme: h.upstream.Scheme,
		Host:   h.upstream.Host,
		Path:   singleJoiningSlash(h.upstream.Path, info.itemPath),
	}
	outReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, checkURL.String(), nil)
	if err != nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", fmt.Sprintf("build preflight request: %v", err))
		return false
	}
	copyRequestHeaders(outReq.Header, r.Header)
	outReq.Header.Del("Accept-Encoding")
	outReq.Header.Del("Content-Type")
	outReq.Header.Del("Content-Length")
	outReq.Header.Set("Accept", "application/json")

	resp, err := h.transport.RoundTrip(outReq)
	if err != nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", fmt.Sprintf("preflight upstream request failed: %v", err))
		return false
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		if r.Method == http.MethodPut {
			return true
		}
		writeNotFound(w, info)
		return false
	}
	if resp.StatusCode != http.StatusOK {
		copyResponseHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return false
	}

	body, err := readInspectBody(resp)
	if err != nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", err.Error())
		return false
	}
	var partial struct {
		Kind     string        `json:"kind"`
		Metadata *itemMetadata `json:"metadata"`
	}
	if err := json.Unmarshal(body, &partial); err != nil || partial.Kind == "Table" || partial.Metadata == nil {
		writeStatusJSON(w, http.StatusBadGateway, "ServiceUnavailable", "failed to inspect upstream item metadata for mutation isolation")
		return false
	}
	if !h.itemVisible(partial.Metadata) {
		writeNotFound(w, info)
		return false
	}
	return true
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

type tlsCertReloader struct {
	certFile  string
	keyFile   string
	mu        sync.RWMutex
	cert      *tls.Certificate
	certMtime time.Time
	keyMtime  time.Time
	lastCheck time.Time
}

func newTLSCertReloader(certFile, keyFile string) (*tlsCertReloader, error) {
	r := &tlsCertReloader{certFile: certFile, keyFile: keyFile}
	if err := r.reload(time.Now()); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *tlsCertReloader) reload(now time.Time) error {
	certInfo, err := os.Stat(r.certFile)
	if err != nil {
		return fmt.Errorf("stat server TLS cert: %w", err)
	}
	keyInfo, err := os.Stat(r.keyFile)
	if err != nil {
		return fmt.Errorf("stat server TLS key: %w", err)
	}
	srvCert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return fmt.Errorf("load server TLS keypair: %w", err)
	}
	r.mu.Lock()
	r.cert = &srvCert
	r.certMtime = certInfo.ModTime()
	r.keyMtime = keyInfo.ModTime()
	r.lastCheck = now
	r.mu.Unlock()
	return nil
}

func (r *tlsCertReloader) GetCertificate(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	now := time.Now()
	r.mu.RLock()
	cur := r.cert
	lastCheck := r.lastCheck
	certMtime := r.certMtime
	keyMtime := r.keyMtime
	r.mu.RUnlock()

	if now.Sub(lastCheck) >= 5*time.Second {
		certInfo, cerr := os.Stat(r.certFile)
		keyInfo, kerr := os.Stat(r.keyFile)
		if cerr == nil && kerr == nil {
			if !certInfo.ModTime().Equal(certMtime) || !keyInfo.ModTime().Equal(keyMtime) {
				if err := r.reload(now); err == nil {
					r.mu.RLock()
					cur = r.cert
					r.mu.RUnlock()
				}
			} else {
				r.mu.Lock()
				r.lastCheck = now
				r.mu.Unlock()
			}
		}
	}
	return cur, nil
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

	reloader, err := newTLSCertReloader(cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		return err
	}
	rawLn, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddr, err)
	}
	fmt.Fprintf(os.Stderr, "apiproxy listening on %s (mode=%s group=%s previewID=%s rewriteNamespaces=%v)\n",
		rawLn.Addr().String(), cfg.Mode, cfg.Group, cfg.PreviewID, cfg.RewriteNamespaces)

	apiSrv := &http.Server{
		Handler: h,
		TLSConfig: &tls.Config{
			MinVersion:     tls.VersionTLS12,
			NextProtos:     []string{"h2", "http/1.1"},
			GetCertificate: reloader.GetCertificate,
		},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       0,
		WriteTimeout:      0,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		if err := apiSrv.ServeTLS(rawLn, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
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
