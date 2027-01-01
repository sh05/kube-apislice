package apiproxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
)

func TestShardListWatchAndDiscovery(t *testing.T) {
	type capturedReq struct {
		path string
		rawQ string
		auth string
	}
	var got capturedReq
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = capturedReq{
			path: r.URL.Path,
			rawQ: r.URL.RawQuery,
			auth: r.Header.Get("Authorization"),
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"items":[]}`)
	}))
	defer upstream.Close()

	u, _ := url.Parse(upstream.URL)
	h, err := NewHandler(Config{
		Mode:                   "shard",
		Group:                  "widgets.example.io",
		PreviewID:              "pr-42",
		ManagedNamespacePrefix: "as-pr-42-",
	}, u, upstream.Client().Transport)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	proxySrv := httptest.NewServer(h)
	defer proxySrv.Close()

	tests := []struct {
		name     string
		reqPath  string
		wantSel  string
		wantAuth string
	}{
		{
			name:     "namespaced list empty selector",
			reqPath:  "/apis/widgets.example.io/v1alpha1/namespaces/as-pr-42-team-alpha/widgets",
			wantSel:  config.LabelPreviewID + "=pr-42",
			wantAuth: "Bearer tok-1",
		},
		{
			name:     "cluster list merges existing selector",
			reqPath:  "/apis/widgets.example.io/v1alpha1/widgets?labelSelector=app%3Ddemo&watch=true",
			wantSel:  "app=demo," + config.LabelPreviewID + "=pr-42",
			wantAuth: "Bearer tok-2",
		},
		{
			name:    "discovery group passes through",
			reqPath: "/apis/widgets.example.io",
			wantSel: "",
		},
		{
			name:    "discovery version passes through",
			reqPath: "/apis/widgets.example.io/v1alpha1",
			wantSel: "",
		},
		{
			name:    "non-target core API passes through",
			reqPath: "/api/v1/configmaps",
			wantSel: "",
		},
		{
			name:    "different API group passes through",
			reqPath: "/apis/apps/v1/deployments",
			wantSel: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+tc.reqPath, nil)
			if tc.wantAuth != "" {
				req.Header.Set("Authorization", tc.wantAuth)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.reqPath, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d want=200", resp.StatusCode)
			}
			q, _ := url.ParseQuery(got.rawQ)
			if q.Get("labelSelector") != tc.wantSel {
				t.Fatalf("labelSelector=%q want=%q (rawQ=%q)", q.Get("labelSelector"), tc.wantSel, got.rawQ)
			}
			if tc.wantAuth != "" && got.auth != tc.wantAuth {
				t.Fatalf("Authorization=%q want=%q", got.auth, tc.wantAuth)
			}
		})
	}
}

func TestMainListSelector(t *testing.T) {
	var gotQ string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQ = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	h, err := NewHandler(Config{
		Mode:  "main",
		Group: "widgets.example.io",
	}, u, upstream.Client().Transport)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	proxySrv := httptest.NewServer(h)
	defer proxySrv.Close()

	resp, err := http.Get(proxySrv.URL + "/apis/widgets.example.io/v1alpha1/widgets?labelSelector=env%3Dstaging")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	_ = resp.Body.Close()
	q, _ := url.ParseQuery(gotQ)
	want := "env=staging,!" + config.LabelPreviewID
	if q.Get("labelSelector") != want {
		t.Fatalf("labelSelector=%q want=%q", q.Get("labelSelector"), want)
	}
}

func TestStreamingWatchFlushesWithoutBuffering(t *testing.T) {
	releaseSecond := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Error("expected upstream ResponseWriter to support Flushing")
			return
		}
		_, _ = io.WriteString(w, "{\"type\":\"ADDED\",\"object\":{\"metadata\":{\"name\":\"w1\"}}}\n")
		fl.Flush()
		<-releaseSecond
		_, _ = io.WriteString(w, "{\"type\":\"MODIFIED\",\"object\":{\"metadata\":{\"name\":\"w1\"}}}\n")
		fl.Flush()
	}))
	defer upstream.Close()

	u, _ := url.Parse(upstream.URL)
	h, err := NewHandler(Config{
		Mode:      "shard",
		Group:     "widgets.example.io",
		PreviewID: "pr-w",
	}, u, upstream.Client().Transport)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	proxySrv := httptest.NewServer(h)
	defer proxySrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, proxySrv.URL+"/apis/widgets.example.io/v1alpha1/widgets?watch=true", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("watch GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	br := bufio.NewReader(resp.Body)
	line1, err := br.ReadString('\n')
	if err != nil {
		close(releaseSecond)
		t.Fatalf("read first watch line before stream close: %v", err)
	}
	if !strings.Contains(line1, `"ADDED"`) {
		close(releaseSecond)
		t.Fatalf("unexpected first watch line: %q", line1)
	}
	close(releaseSecond)
	line2, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read second watch line: %v", err)
	}
	if !strings.Contains(line2, `"MODIFIED"`) {
		t.Fatalf("unexpected second watch line: %q", line2)
	}
}

func TestSingleItemGetIsolation(t *testing.T) {
	items := map[string]string{
		"/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/mine": `{"metadata":{"name":"mine","namespace":"as-pr-a-team-alpha","labels":{"apislice.sh05.dev/preview-id":"pr-a"}}}`,
		"/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/other": `{"metadata":{"name":"other","namespace":"as-pr-a-team-alpha","labels":{"apislice.sh05.dev/preview-id":"pr-b"}}}`,
		"/apis/widgets.example.io/v1alpha1/namespaces/team-alpha/widgets/main-obj": `{"metadata":{"name":"main-obj","namespace":"team-alpha"}}`,
		"/apis/widgets.example.io/v1alpha1/namespaces/team-alpha/widgets/labeled-in-main": `{"metadata":{"name":"labeled-in-main","namespace":"team-alpha","labels":{"apislice.sh05.dev/preview-id":"pr-a"}}}`,
	}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := items[r.URL.Path]
		if !ok {
			writeStatusJSON(w, http.StatusNotFound, "NotFound", "missing")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)

	shardH, _ := NewHandler(Config{
		Mode:                   "shard",
		Group:                  "widgets.example.io",
		PreviewID:              "pr-a",
		ManagedNamespacePrefix: "as-pr-a-",
	}, u, upstream.Client().Transport)
	shardSrv := httptest.NewServer(shardH)
	defer shardSrv.Close()

	mainH, _ := NewHandler(Config{
		Mode:  "main",
		Group: "widgets.example.io",
	}, u, upstream.Client().Transport)
	mainSrv := httptest.NewServer(mainH)
	defer mainSrv.Close()

	cases := []struct {
		name     string
		url      string
		wantCode int
	}{
		{"shard own item allowed", shardSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/mine", 200},
		{"shard cross-preview item returns 404", shardSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/other", 404},
		{"shard foreign namespace returns 404", shardSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/team-alpha/widgets/main-obj", 404},
		{"main unlabeled item allowed", mainSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/team-alpha/widgets/main-obj", 200},
		{"main preview-labeled item returns 404", mainSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/team-alpha/widgets/labeled-in-main", 404},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := http.Get(tc.url)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.url, err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.wantCode {
				t.Fatalf("status=%d want=%d body=%s", resp.StatusCode, tc.wantCode, body)
			}
			if tc.wantCode == 404 && !strings.Contains(string(body), `"reason":"NotFound"`) {
				t.Fatalf("expected Kubernetes Status NotFound JSON, got %s", body)
			}
		})
	}
}

func TestRewriteNamespacesOnCreate(t *testing.T) {
	var gotBody map[string]any
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.WriteHeader(http.StatusCreated)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)

	h, err := NewHandler(Config{
		Mode:                   "group",
		PreviewID:              "pr-ns",
		ManagedNamespacePrefix: "as-pr-ns-",
		RewriteNamespaces:      true,
	}, u, upstream.Client().Transport)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	payload := `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"rt-alpha","labels":{"custom":"v"}}}`
	resp, err := http.Post(srv.URL+"/api/v1/namespaces", "application/json", bytes.NewBufferString(payload))
	if err != nil {
		t.Fatalf("POST namespace: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status=%d want=201", resp.StatusCode)
	}
	meta := gotBody["metadata"].(map[string]any)
	if meta["name"] != "as-pr-ns-rt-alpha" {
		t.Fatalf("name=%v want=as-pr-ns-rt-alpha", meta["name"])
	}
	labels := meta["labels"].(map[string]any)
	if labels[config.LabelPreviewID] != "pr-ns" || labels[config.LabelCreatedBy] != config.CreatedByPreviewController || labels["custom"] != "v" {
		t.Fatalf("unexpected labels: %v", labels)
	}
}

func TestRunEndToEndTLSAndHealthz(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"q":"`+r.URL.RawQuery+`"}`)
	}))
	defer upstream.Close()

	dir := t.TempDir()
	upCA := filepath.Join(dir, "upstream-ca.crt")
	if err := os.WriteFile(upCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: upstream.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	proxyTLS, err := certs.GenerateLocalhostTLSWithTTL("as-pr-run-system", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, proxyTLS.ServerCert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, proxyTLS.ServerKey, 0o600); err != nil {
		t.Fatal(err)
	}

	ln1, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	apiAddr := ln1.Addr().String()
	_ = ln1.Close()

	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	healthAddr := ln2.Addr().String()
	_ = ln2.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{
			ListenAddr:     apiAddr,
			HealthAddr:     healthAddr,
			Mode:           "shard",
			Group:          "widgets.example.io",
			PreviewID:      "pr-run",
			TLSCertFile:    certFile,
			TLSKeyFile:     keyFile,
			UpstreamURL:    upstream.URL,
			UpstreamCAFile: upCA,
		})
	}()

	// Wait for /healthz, which starts strictly after the TLS listener is bound.
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get("http://" + healthAddr + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("timed out waiting for /healthz on %s", healthAddr)
		}
		time.Sleep(25 * time.Millisecond)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(proxyTLS.CABundle) {
		cancel()
		t.Fatal("failed parsing proxy CA")
	}
	client := &http.Client{
		Transport: &http.Transport{
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		},
	}
	resp, err := client.Get("https://" + apiAddr + "/apis/widgets.example.io/v1alpha1/widgets")
	if err != nil {
		cancel()
		t.Fatalf("TLS GET via apiproxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.ProtoMajor != 2 {
		cancel()
		t.Fatalf("expected HTTP/2 negotiated via ALPN, got proto=%s", resp.Proto)
	}
	if !strings.Contains(string(body), "apislice.sh05.dev%2Fpreview-id%3Dpr-run") {
		cancel()
		t.Fatalf("expected rewritten labelSelector in upstream query, got %s", body)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error on graceful shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for graceful shutdown")
	}
}

func TestTLSCertReloaderReloadsUpdatedFiles(t *testing.T) {
	dir := t.TempDir()
	b1, err := certs.GenerateLocalhostTLSWithTTL("as-rel-system", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := certs.GenerateLocalhostTLSWithTTL("as-rel-system", 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, b1.ServerCert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, b1.ServerKey, 0o600); err != nil {
		t.Fatal(err)
	}
	reloader, err := newTLSCertReloader(certFile, keyFile)
	if err != nil {
		t.Fatalf("newTLSCertReloader: %v", err)
	}
	got1, err := reloader.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certFile, b2.ServerCert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, b2.ServerKey, 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(certFile, future, future); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(keyFile, future, future); err != nil {
		t.Fatal(err)
	}
	reloader.mu.Lock()
	reloader.lastCheck = time.Now().Add(-10 * time.Second)
	reloader.mu.Unlock()
	got2, err := reloader.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got1.Certificate[0], got2.Certificate[0]) {
		t.Fatal("expected tlsCertReloader to reload updated cert/key files")
	}
}

func TestSingleItemSecurityHardening(t *testing.T) {
	items := map[string]string{
		"/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/mine":  `{"metadata":{"name":"mine","namespace":"as-pr-a-team-alpha","labels":{"apislice.sh05.dev/preview-id":"pr-a"}}}`,
		"/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/other": `{"metadata":{"name":"other","namespace":"as-pr-a-team-alpha","labels":{"apislice.sh05.dev/preview-id":"pr-b"}}}`,
		"/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/bad":   `not-json`,
		"/apis/widgets.example.io/v1alpha1/namespaces/team-alpha/widgets/main-obj":      `{"metadata":{"name":"main-obj","namespace":"team-alpha"}}`,
		"/apis/widgets.example.io/v1alpha1/namespaces/team-alpha/widgets/labeled":       `{"metadata":{"name":"labeled","namespace":"team-alpha","labels":{"apislice.sh05.dev/preview-id":"pr-a"}}}`,
		"/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/table": `{"kind":"Table","metadata":{},"rows":[]}`,
	}
	var lastQuery string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastQuery = r.URL.RawQuery
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/watch/") {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		body, ok := items[r.URL.Path]
		if !ok {
			writeStatusJSON(w, http.StatusNotFound, "NotFound", "missing")
			return
		}
		if (r.URL.Path == "/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/other" ||
			r.URL.Path == "/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/mine") && r.URL.Query().Get("forceGzip") == "1" {
			var buf bytes.Buffer
			zw := gzip.NewWriter(&buf)
			_, _ = zw.Write([]byte(body))
			_ = zw.Close()
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(buf.Bytes())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)

	shardH, _ := NewHandler(Config{
		Mode:                   "shard",
		Group:                  "widgets.example.io",
		PreviewID:              "pr-a",
		ManagedNamespacePrefix: "as-pr-a-",
	}, u, upstream.Client().Transport)
	shardSrv := httptest.NewServer(shardH)
	defer shardSrv.Close()

	mainH, _ := NewHandler(Config{
		Mode:  "main",
		Group: "widgets.example.io",
	}, u, upstream.Client().Transport)
	mainSrv := httptest.NewServer(mainH)
	defer mainSrv.Close()

	// 1) Gzipped foreign item must NOT fail open, and gzipped own item returns valid decompressed JSON without Content-Encoding.
	req, _ := http.NewRequest(http.MethodGet, shardSrv.URL+"/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/other?forceGzip=1", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on gzipped foreign item, got %d", resp.StatusCode)
	}
	ownGzipReq, _ := http.NewRequest(http.MethodGet, shardSrv.URL+"/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/mine?forceGzip=1", nil)
	ownGzipReq.Header.Set("Accept-Encoding", "gzip")
	ownResp, err := http.DefaultClient.Do(ownGzipReq)
	if err != nil {
		t.Fatal(err)
	}
	ownBody, _ := io.ReadAll(ownResp.Body)
	_ = ownResp.Body.Close()
	if ownResp.StatusCode != http.StatusOK || ownResp.Header.Get("Content-Encoding") != "" || !strings.Contains(string(ownBody), `"name":"mine"`) {
		t.Fatalf("expected 200 decompressed JSON on gzipped own item, got status=%d encoding=%q body=%q", ownResp.StatusCode, ownResp.Header.Get("Content-Encoding"), string(ownBody))
	}

	// 2) ?watch=false must still go through item isolation (404).
	resp, err = http.Get(shardSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/other?watch=false")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on ?watch=false foreign item, got %d", resp.StatusCode)
	}

	// 3) as=Table Accept header rejected (406), and upstream Table / invalid JSON fail closed (502).
	tableReq, _ := http.NewRequest(http.MethodGet, shardSrv.URL+"/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/mine", nil)
	tableReq.Header.Set("Accept", "application/json;as=Table;g=meta.k8s.io;v=v1")
	resp, err = http.DefaultClient.Do(tableReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotAcceptable {
		t.Fatalf("expected 406 on as=Table Accept, got %d", resp.StatusCode)
	}
	for _, p := range []string{"bad", "table"} {
		resp, err = http.Get(shardSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/" + p)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected 502 fail-closed for %s, got %d", p, resp.StatusCode)
		}
	}

	// 4) HEAD foreign item returns 404; own item returns 200.
	headForeign, _ := http.NewRequest(http.MethodHead, shardSrv.URL+"/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/other", nil)
	resp, err = http.DefaultClient.Do(headForeign)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on HEAD foreign item, got %d", resp.StatusCode)
	}

	// 5) Legacy /watch/ path receives labelSelector injection.
	resp, err = http.Get(shardSrv.URL + "/apis/widgets.example.io/v1alpha1/watch/widgets")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	q, _ := url.ParseQuery(lastQuery)
	if q.Get("labelSelector") != config.LabelPreviewID+"=pr-a" {
		t.Fatalf("expected labelSelector on legacy /watch/, got %q", lastQuery)
	}

	// 6) Mutating verbs (PATCH/DELETE/PUT) on foreign/subresource items are blocked (404).
	for _, tc := range []struct {
		method string
		url    string
		want   int
	}{
		{http.MethodPatch, mainSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/team-alpha/widgets/labeled/status", http.StatusNotFound},
		{http.MethodDelete, shardSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/other", http.StatusNotFound},
		{http.MethodPut, shardSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/other", http.StatusNotFound},
		{http.MethodPatch, shardSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/as-pr-a-team-alpha/widgets/mine/status", http.StatusOK},
		{http.MethodPatch, mainSrv.URL + "/apis/widgets.example.io/v1alpha1/namespaces/team-alpha/widgets/main-obj/status", http.StatusOK},
	} {
		req, _ := http.NewRequest(tc.method, tc.url, strings.NewReader(`{}`))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("%s %s status=%d want=%d", tc.method, tc.url, resp.StatusCode, tc.want)
		}
	}
}

func TestNamespacePathRewriteAndGenerateName(t *testing.T) {
	var seenPaths []string
	var seenBody string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces" {
			b, _ := io.ReadAll(r.Body)
			seenBody = string(b)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, seenBody)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/as-pr-a-restart-ns" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"metadata":{"name":"as-pr-a-restart-ns","labels":{"apislice.sh05.dev/preview-id":"pr-a","apislice.sh05.dev/created-by":"preview-controller"}}}`)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/payments-rt" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"metadata":{"name":"payments-rt"}}`)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/as-pr-a-payments-rt") {
			writeStatusJSON(w, http.StatusNotFound, "NotFound", "namespaces \"as-pr-a-payments-rt\" not found")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)

	h, err := NewHandler(Config{
		Mode:                   "shard",
		Group:                  "widgets.example.io",
		PreviewID:              "pr-a",
		ManagedNamespacePrefix: "as-pr-a-",
		RewriteNamespaces:      true,
	}, u, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	// 1) POST with generateName gets prefixed cleanly.
	resp, err := http.Post(srv.URL+"/api/v1/namespaces", "application/json", strings.NewReader(`{"metadata":{"generateName":"tenant-"}}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if !strings.Contains(seenBody, `"generateName":"as-pr-a-tenant-"`) {
		t.Fatalf("expected prefixed generateName, got %s", seenBody)
	}

	// 2) Upstream probe on cache miss rewrites path after proxy restart.
	resp, err = http.Get(srv.URL + "/api/v1/namespaces/restart-ns/configmaps/foo")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	foundRewritten := false
	for _, p := range seenPaths {
		if p == "GET /api/v1/namespaces/as-pr-a-restart-ns/configmaps/foo" {
			foundRewritten = true
		}
	}
	if !foundRewritten {
		t.Fatalf("expected rewritten namespace path in upstream requests, got %v", seenPaths)
	}

	// 3) System namespace kube-system is never rewritten.
	seenPaths = nil
	resp, err = http.Get(srv.URL + "/api/v1/namespaces/kube-system/configmaps/bar")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(seenPaths) != 1 || seenPaths[0] != "GET /api/v1/namespaces/kube-system/configmaps/bar" {
		t.Fatalf("expected kube-system untouched, got %v", seenPaths)
	}

	// 4) Direct Namespace GET / status always rewrites to as-<id>-<ns> even if main already created <ns>.
	seenPaths = nil
	resp, err = http.Get(srv.URL + "/api/v1/namespaces/payments-rt")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || len(seenPaths) != 1 || seenPaths[0] != "GET /api/v1/namespaces/as-pr-a-payments-rt" {
		t.Fatalf("expected direct Namespace GET rewritten to as-pr-a-payments-rt returning 404, got status=%d paths=%v", resp.StatusCode, seenPaths)
	}

	seenPaths = nil
	resp, err = http.Get(srv.URL + "/api/v1/namespaces/payments-rt/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || len(seenPaths) != 1 || seenPaths[0] != "GET /api/v1/namespaces/as-pr-a-payments-rt/status" {
		t.Fatalf("expected direct Namespace /status GET rewritten to as-pr-a-payments-rt/status returning 404, got status=%d paths=%v", resp.StatusCode, seenPaths)
	}

	// 5) Protected system namespace direct GET stays untouched.
	seenPaths = nil
	resp, err = http.Get(srv.URL + "/api/v1/namespaces/default")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(seenPaths) != 1 || seenPaths[0] != "GET /api/v1/namespaces/default" {
		t.Fatalf("expected default namespace untouched, got %v", seenPaths)
	}
}

func TestMultiGroupCSVFiltering(t *testing.T) {
	var gotQ string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQ = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[]}`)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)

	cfg := Config{
		Mode:        "shard",
		Group:       "apps.example.io, net.example.io",
		PreviewID:   "pr-mg",
		TLSCertFile: "cert",
		TLSKeyFile:  "key",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected CSV --group to validate: %v", err)
	}
	h, err := NewHandler(cfg, u, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	for _, tc := range []struct {
		path    string
		wantSel string
	}{
		{"/apis/apps.example.io/v1alpha1/items", config.LabelPreviewID + "=pr-mg"},
		{"/apis/net.example.io/v1alpha1/routes", config.LabelPreviewID + "=pr-mg"},
		{"/apis/other.example.io/v1alpha1/things", ""},
	} {
		gotQ = ""
		resp, err := http.Get(srv.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		_ = resp.Body.Close()
		q, _ := url.ParseQuery(gotQ)
		if q.Get("labelSelector") != tc.wantSel {
			t.Fatalf("%s labelSelector=%q want=%q", tc.path, q.Get("labelSelector"), tc.wantSel)
		}
	}
}
