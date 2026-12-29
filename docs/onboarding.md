# Onboarding an Existing Operator to `kube-apislice`

This guide walks through enabling isolated PR preview slices for an existing Kubebuilder / Operator SDK project in about 5 minutes.

> **日本語サマリー**: 既存の Kubebuilder / Operator SDK プロジェクトへ `apislice.yaml`・Kustomize overlay・label sharding ガード・`apislice doctor`・GitHub Actions 再利用ワークフロー（または `PreviewSlice` Operator モード）を最小手順で導入するためのガイドです。

---

## 1. Prerequisites

- Go `1.27` (or `GOTOOLCHAIN=auto` to pull the patched toolchain automatically)
- `kustomize` v5+ (or `kubectl kustomize`)
- `controller-gen` v0.23+ (required for `--mode=group` API rewriting)
- Shared multi-tenant Kubernetes cluster (`>= 1.30` for `ValidatingAdmissionPolicy` v1 GA) with the 5 platform `ValidatingAdmissionPolicy` rules installed (`apislice-routing-label-guard`, `apislice-namespace-fencing`, `apislice-workload-fencing`, `apislice-platform-gc-guard`, and `apislice-state-guard`):

```bash
helm upgrade --install kube-apislice oci://ghcr.io/sh05/kube-apislice/charts/kube-apislice \
  --version 0.1.0 --namespace apislice-system --create-namespace
```

> **Tip**: Never test against production clusters. Always pass explicit `--kubeconfig` and `--context` flags.

---

## 2. Generate `apislice.yaml` with `apislice init` (Zero-Production-Code-Change Default)

> **日本語**: `apislice init --source .` を実行すると、`config/crd/bases`・`config/rbac/role.yaml`・`config/manager/manager.yaml`・`config/samples`・API Group を参照する Go ファイルを自動検出して JSON Schema コメント付きの `apislice.yaml` を生成します。デフォルトは `defaultMode: group` のため、**プロダクション Go コードへの変更ゼロ**で導入できます（Webhook なし / CEL のみの operator にも対応）。

```bash
# Preview generated contract on stdout, or write ./apislice.yaml directly
apislice init --source . --out -
apislice init --source .
```

Example generated contract:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/sh05/kube-apislice/main/schemas/apislice.schema.json
apiVersion: apislice.sh05.dev/v1alpha1
kind: SliceConfig
name: my-operator
defaultMode: group
baseGroup: widgets.example.io

crds:
  - kind: Widget
    plural: widgets
    versions:
      - v1alpha1
    storageVersion: v1alpha1
    probeSpec:
      replicas: 1
      image: example.local/demo-app:v1

# Optional: customize object names, ports, args, or extra labels inside as-<id>-*
# By default, apislice injects APISLICE_* environment variables and never forces custom CLI flags.
operator:
  serviceAccountName: my-operator
  deploymentName: my-operator
  webhookServiceName: my-operator-webhook
  webhookTLSSecretName: my-operator-webhook-tls
  # webhookCertDir: /tmp/k8s-webhook-server/serving-certs
  # webhookPort: 9443
  # healthPort: 8081
  # args: []
  # extraNamespaceLabels: {}
  # extraPodLabels: {}

# Optional: extra non-forbidden RBAC resources needed by your controller
# (never overrides forbidden groups, baseGroup in group mode, secrets, or '*')
extraAllowedResources: []

kustomize:
  overlay: config/apislice
  crdBasesDir: config/crd/bases
  rbacFile: config/rbac/role.yaml
  webhookFile: config/webhook/manifests.yaml
  samplesDir: config/samples

goReferenceFiles:
  - api/v1alpha1/groupversion_info.go
  - internal/webhook/widget_webhook.go

manifestDirs:
  - config/crd/bases
  - config/rbac
  - config/webhook
  - config/samples

apiDiffPaths:
  - api/
  - config/crd/
```

For multi-version CRDs with conversion webhooks, list all versions, set `storageVersion` to the hub version, set `conversion: true`, and optionally define `versionProbeSpecs` per API version.

---

## 3. Optional: Label Sharding (`--mode=shard` / `--mode=auto`)

> **日本語**: CRD に差分がない PR を共有 CRD のまま最軽量に動かす場合、次の 2 通りから選べます。**プロダクション Go コードを 1 行も変更したくない場合は Option A（`apiProxy` ネイティブサイドカー）** を推奨します。

### Option A: Zero-Production-Code-Change (`apislice apiproxy` Native Sidecar)

Set `apiProxy.enabled: true` in `apislice.yaml` (see [`examples/vanilla-operator/`](../examples/vanilla-operator/)):

```yaml
apiProxy:
  enabled: true
  # image: ghcr.io/sh05/kube-apislice:latest
  # port: 16443
  # rewriteNamespaces: false
```

On the **staging `main`** Deployment only (leaving production manifests and Go code untouched), run `apislice inject-proxy` to add the `apislice-apiproxy --mode=main` sidecar and webhook `objectSelector` exclusions:

```bash
apislice inject-proxy \
  --input config/manager/manager.yaml \
  --namespace my-operator-system \
  --group widgets.example.io \
  --proxy-image ghcr.io/sh05/kube-apislice:latest \
  --output staging/manager-with-proxy.yaml
```

In `--mode=group` (without `rewriteNamespaces`), no sidecar is injected (zero overhead). In `--mode=shard`, `apislice` injects the PSA-`restricted` native sidecar on `127.0.0.1:16443` with a slice-local localhost CA/TLS Secret so standard `client-go` / `controller-runtime` watches and reconciles only matching shard CRs.

### Option B: In-Code Guard with Staging Kill-Switch

> **日本語**: サイドカーなしで動かす場合のみ、オプトインで `APISLICE_SHARDING_ENABLED=true` の **kill-switch** を staging overlay のみで有効化し、`main` の Webhook にも staging 限定の `objectSelector` パッチを当ててください。

1. **Reconciler guard with kill-switch** (disabled by default in production; zero overhead when `APISLICE_SHARDING_ENABLED != "true"`):

```go
func ShouldReconcileCR(previewID string, shardMode bool, managedNamespacePrefix, crNamespace string, crLabels map[string]string) bool {
	if previewID == "" {
		if crLabels != nil && crLabels["apislice.sh05.dev/preview-id"] != "" {
			return false
		}
		if strings.HasPrefix(crNamespace, "as-") {
			return false
		}
		return true
	}
	if shardMode {
		if crLabels == nil || crLabels["apislice.sh05.dev/preview-id"] != previewID {
			return false
		}
		if managedNamespacePrefix != "" && !strings.HasPrefix(crNamespace, managedNamespacePrefix) {
			return false
		}
		return true
	}
	return true
}
```

2. **Staging-only `main` webhook `objectSelector` patch** (do not apply to production):

```yaml
spec:
  webhooks:
    - name: vwidget.widgets.example.io
      objectSelector:
        matchExpressions:
          - key: apislice.sh05.dev/preview-id
            operator: DoesNotExist
```

3. **Controller-runtime `Predicate` + Cache selector**: filter out `apislice.sh05.dev/preview-id` objects on `main` only when `os.Getenv("APISLICE_SHARDING_ENABLED") == "true"`.

See [`examples/app-operator/internal/controller/shard.go`](../examples/app-operator/internal/controller/shard.go) for the complete reference implementation and unit tests.

---

## 4. Validate Prerequisites with `apislice doctor`

> **日本語**: いきなりクラスタに適用する前に、`apislice doctor`（オフライン／クラスタ指定両対応）で設定とツール・VAP 導入状況を確認します。

```bash
# Offline check (contract + local tools)
apislice doctor --source .

# Full check including cluster connectivity, 5 platform VAPs, and optional cert-manager issuer
apislice doctor --source . \
  --cert-issuer ClusterIssuer/staging-ca \
  --kubeconfig /path/to/staging-kubeconfig.yaml \
  --context staging-ctx

# Offline dry-run plan before applying
apislice diff --id pr-123 --source . --mode auto --base-ref origin/main --markdown
```

Expected result: `apislice doctor: OK` (missing `apislice-operator` is reported as `WARN` in CLI-only mode).

---

## 5. Wire Up CI (Direct CLI or Zero-Privilege Operator Mode)

> **日本語**: 通常の CI 連携は再利用可能ワークフロー `.github/workflows/apislice-preview.yaml` を使います。CI にクラスタ管理権限を渡したくない場合は、`PreviewSlice` Operator モード（`deploy/operator` + `render --emit-cr`）を利用してください。

### Option A: Reusable GitHub Actions Workflow

```yaml
jobs:
  preview-up:
    if: github.event.action != 'closed'
    uses: sh05/kube-apislice/.github/workflows/apislice-preview.yaml@main
    with:
      action: apply
      preview-id: pr-${{ github.event.number }}
      source-dir: .
      image: ghcr.io/org/my-operator:pr-${{ github.event.number }}
      # Defaults to `group` so unmodified operators work cleanly.
      # For group mode in CI, set skip-build: false and push-image: true so the image is built from rewritten API group source!
      mode: group
      skip-build: false
      push-image: true
      base-ref: origin/main
      ttl: 24h
      # Optional: pin release binary, submit PreviewSlice CR (automatically uses --from-previewslice for status), enable cert-manager / PSA / NetworkPolicy
      # apislice-version: v0.1.0
      # use-operator: true
      # cert-issuer: ClusterIssuer/staging-ca
      # enforce-psa-restricted: true
      # network-policy: true
      # include-events: true
    secrets:
      KUBECONFIG_B64: ${{ secrets.STAGING_KUBECONFIG_B64 }}

  preview-down:
    if: github.event.action == 'closed'
    uses: sh05/kube-apislice/.github/workflows/apislice-preview.yaml@main
    with:
      action: delete
      preview-id: pr-${{ github.event.number }}
    secrets:
      KUBECONFIG_B64: ${{ secrets.STAGING_KUBECONFIG_B64 }}
```

### Option B: GitOps / Platform Operator Mode (`PreviewSlice` CRD)

Install the operator once as platform admin (via Helm Chart or Kustomize):

```bash
# Helm Chart via GHCR OCI (supports operator.leaderElect=true and operator.serviceMonitor.enabled=true)
helm upgrade --install kube-apislice oci://ghcr.io/sh05/kube-apislice/charts/kube-apislice \
  --version 0.1.0 --namespace apislice-system --create-namespace

# Or local chart checkout / Kustomize bundles
helm upgrade --install kube-apislice ./charts/kube-apislice \
  --namespace apislice-system --create-namespace
kubectl apply -k github.com/sh05/kube-apislice/deploy/operator?ref=v0.1.0
kubectl apply -k github.com/sh05/kube-apislice/deploy/platform?ref=v0.1.0
```

Submit slices from CI using a low-privilege ServiceAccount (`apislice-ci-submitter`, scoped solely to `previewslices` and `configmaps` in `apislice-system`):

```bash
apislice render --id pr-123 --mode auto --source . --emit-cr --out .tmp/op-render
kubectl -n apislice-system apply --server-side --force-conflicts -f .tmp/op-render/previewslice.yaml
```

The operator re-validates guardrails in-cluster before creating any resources, mints and rotates TLS secrets internally (or delegates issuance/CA injection to `cert-manager` when `--cert-issuer` / `spec.certIssuerRef` is set), enforces TTL expiration, and automatically retries `DeleteStalled` teardown until all CRs and runtime namespaces are gone.

For threat boundaries and production hardening guidance, see [`docs/threat-model.md`](threat-model.md). CLI distribution templates are provided under [`packaging/krew/apislice.yaml`](../packaging/krew/apislice.yaml) and [`packaging/homebrew/apislice.rb`](../packaging/homebrew/apislice.rb).

---

## 6. Day-2 Operations Checklist

- **Extend & Inspect Slices**: Use `apislice extend --id pr-123 --ttl 48h` to renew an active slice's TTL (automatically syncing `PreviewSlice.spec.ttl` when Operator mode is active), `apislice status --id pr-123 --events` to inspect recent `events.k8s.io/v1` Events, and `apislice logs --id pr-123 --tail 100 --follow` to inspect slice controller logs (respects custom `operator.deploymentName`).
- **Slice Hardening & Blast-Radius Control**: Enable `--enforce-psa-restricted` and `--network-policy` (or `security` in `apislice.yaml`) to attach Pod Security Admission `restricted` labels and synthesize `apislice-system-isolation` `NetworkPolicy` inside `as-<id>-system`. Set `--max-active-slices` (Helm `operator.maxActiveSlices`) to bound concurrent slices on shared clusters.
- **Garbage collection**: `deploy/platform/gc-cronjob.yaml` reclaims expired or `DeleteStalled` slices on schedule, delegates `PreviewSlice`-managed slices to CR deletion (preventing GC/Operator split-brain), and supports `--metrics-file` (Prometheus textfile collector) and `--webhook-url` alerts.
- **Helm Chart Hardening**: `charts/kube-apislice` includes `values.schema.json`, `NOTES.txt`, optional `operator.podDisruptionBudget`, and optional `operator.networkPolicy`.
- **Metrics, Events & Alerts**: `apislice-operator` watches `BundleConfigMap` updates for instant reconciliation, emits `events.k8s.io/v1` Events (`Applied`, `Ready`, `GuardrailRejected`, `QuotaExceeded`, `ApplyError`, `DeleteStalled`, `TTLExpired`, `Deleted`), skips redundant steady-state writes via `appliedDigest`, and exposes Prometheus metrics on `:8080/metrics` (`apislice_operator_reconcile_total`, `apislice_operator_guardrail_rejections_total`, `apislice_operator_quota_rejections_total`, `apislice_operator_active_slices`, `apislice_operator_slice_phase`, `apislice_operator_cert_expiry_timestamp_seconds`). Enable `operator.prometheusRule.enabled=true` in the Helm chart for ready-made alerts and import [`deploy/monitoring/grafana-dashboard.json`](../deploy/monitoring/grafana-dashboard.json) into Grafana.
- **Dry-run rendering**: Run `apislice render --id pr-test --source . --out .tmp/render` locally to inspect rewritten API groups, audit reports (`diff-audit.json`, `residual-audit.json`), and generated manifests before touching any cluster.
