package apiproxy

import (
	"bufio"
	"bytes"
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
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		},
	}
	resp, err := client.Get("https://" + apiAddr + "/apis/widgets.example.io/v1alpha1/widgets")
	if err != nil {
		cancel()
		t.Fatalf("TLS GET via apiproxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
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
