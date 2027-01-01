# Onboarding an Existing Operator to `kube-apislice`

English | [日本語](onboarding.ja.md)

This guide walks through enabling isolated PR preview slices for an existing Kubebuilder / Operator SDK project in about 5 minutes.

---

## 1. Prerequisites

- Go `1.27` (or `GOTOOLCHAIN=auto` to pull the patched toolchain automatically)
- `kustomize` v5+ (or `kubectl kustomize`)
- `controller-gen` v0.23+ (required for `--mode=group` API rewriting)
- Shared multi-tenant Kubernetes cluster (`>= 1.30` for `ValidatingAdmissionPolicy` v1 GA) with the 5 platform `ValidatingAdmissionPolicy` rules installed (`apislice-routing-label-guard`, `apislice-namespace-fencing`, `apislice-workload-fencing`, `apislice-platform-gc-guard`, and `apislice-state-guard` from [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml)):

```bash
# Install via Helm Chart (createNamespace defaults to false; pass --create-namespace on first install)
helm upgrade --install kube-apislice oci://ghcr.io/sh05/kube-apislice/charts/kube-apislice \
  --version 0.1.0 --namespace apislice-system --create-namespace \
  --set operator.allowedProxyImages[0]=ghcr.io/sh05/kube-apislice:

# Or install the combined production Kustomize stack (zero staging demo resources, zero duplicate objects)
kubectl apply -k github.com/sh05/kube-apislice/deploy?ref=v0.1.0
```

> **Tip**: Never test against production clusters. Always pass explicit `--kubeconfig` and `--context` flags. If installing into a custom namespace, pass `--platform-namespace <ns>` (or set `APISLICE_NAMESPACE`).

---

## 2. Generate `apislice.yaml` with `apislice init` (Zero-Production-Code-Change Default)

`apislice init --source .` inspects `config/crd/bases`, `config/rbac/role.yaml`, `config/manager/manager.yaml`, `config/samples`, and Go files referencing your API group to scaffold `apislice.yaml` with JSON Schema validation comments. It defaults to `defaultMode: group`, so unmodified Kubebuilder / Operator SDK operators (including webhook-less CEL-only operators) work without any production Go code changes.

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
    # group: net.example.io  # Optional: override baseGroup for multi-API-group operators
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
# Read-only-eligible cluster groups/resources (storage.k8s.io, scheduling.k8s.io, node.k8s.io,
# apiextensions.k8s.io, core nodes/persistentvolumes) require readOnly: true (get/list/watch only).
# In PreviewSlice Operator mode, mirror approvals via --allowed-extra-resources=<group>:<resource>[:readonly].
# Never overrides always-forbidden groups, baseGroup in group mode, secrets, or '*'.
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

When a PR has **no API/CRD diff**, you can run against the shared base CRD using label sharding. Choose **Option A (`apiProxy` native sidecar)** for zero production Go code changes.

### Option A: Zero-Production-Code-Change (`apislice apiproxy` Native Sidecar)

Set `apiProxy.enabled: true` in `apislice.yaml` (see [`examples/vanilla-operator/`](../examples/vanilla-operator/)):

```yaml
apiProxy:
  enabled: true
  # image: ghcr.io/sh05/kube-apislice:v0.1.0
  # port: 16443
  # rewriteNamespaces: false
```

On the **staging `main`** Deployment only (leaving production manifests and Go code untouched), run `apislice inject-proxy` to add the `apislice-apiproxy --mode=main` sidecar and webhook `objectSelector` exclusions:

```bash
apislice inject-proxy \
  --input config/manager/manager.yaml \
  --namespace my-operator-system \
  --group widgets.example.io \
  --proxy-image ghcr.io/sh05/kube-apislice:v0.1.0 \
  --output staging/manager-with-proxy.yaml
```

In `--mode=group` (without `rewriteNamespaces`), no sidecar is injected (zero overhead). In `--mode=shard`, `apislice` injects the PSA-`restricted` native sidecar on `127.0.0.1:16443` with a slice-local localhost CA/TLS Secret so standard `client-go` / `controller-runtime` watches and reconciles only matching shard CRs. When using `apislice-operator`, custom `spec.apiProxy.image` values must match `--allowed-proxy-images` (Helm `operator.allowedProxyImages`) or the operator's `--proxy-image`.

### Option B: In-Code Guard with Staging Kill-Switch

If you prefer running without a sidecar, gate an opt-in kill-switch behind `APISLICE_SHARDING_ENABLED=true` in the staging overlay only and apply a staging-only `objectSelector` patch to `main`'s webhook:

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

### Option C: Manifest-Only Mode (Multi-Repo / Hub-Spoke / Pre-Built Injectable Operators)

When manifests live in a separate GitOps/manifest repository or your operator binary reads `APISLICE_TARGET_GROUPS` at runtime (no Go AST rewrite or `controller-gen` needed), set `rewriteStrategy: manifest-only` in `apislice.yaml` and pass `--manifest-source`:

```yaml
apiVersion: apislice.sh05.dev/v1alpha1
kind: SliceConfig
name: spoke-operator
defaultMode: group
rewriteStrategy: manifest-only
# manifestSource: ../manifests-repo  # Optional default relative to apislice.yaml
baseGroup: apps.spoke.example.io
crds:
  - kind: SpokeApp
    plural: spokeapps
    versions: [v1alpha1]
  - group: net.spoke.example.io
    kind: SpokeRoute
    plural: spokeroutes
    versions: [v1alpha1]
```

```bash
# Deploy using pre-built image (apislice skips Go AST rewrite, controller-gen, and docker build)
apislice apply --id pr-123 \
  --source ./contract \
  --manifest-source ./manifests-repo \
  --image ghcr.io/org/spoke-operator:pr-123 \
  --kubeconfig /path/to/staging-kubeconfig.yaml --context staging-ctx

# Rewrite multi-document CR YAML offline (group apiVersion rewrite or shard label attach)
apislice transform-cr --id pr-123 --source ./contract --prefix-namespaces --input raw-crs.yaml --output slice-crs.yaml
```

In `manifest-only` mode, `apislice` rewrites CRDs, ClusterRole rules, webhook `name`/`rules[*].apiGroups`, and sample CRs while **preserving webhook `clientConfig.service.path`** (so pre-built handlers keep matching), and `ResidualAuditWithOptions` still enforces zero leftover base groups on all other lines.

---

## 4. Validate Prerequisites with `apislice doctor`

`apislice` commands default `--source` to `.` (the current directory). Run `apislice doctor` offline or against your staging cluster before applying:

```bash
# Offline check (contract + local tools)
apislice doctor

# Full check including cluster connectivity, 5 platform VAPs, and optional cert-manager ClusterIssuer
apislice doctor \
  --platform-namespace apislice-system \
  --cert-issuer ClusterIssuer/staging-ca \
  --kubeconfig /path/to/staging-kubeconfig.yaml \
  --context staging-ctx

# Offline dry-run plan before applying
apislice diff --id pr-123 --mode auto --base-ref origin/main --markdown
```

Expected result: `apislice doctor: OK` (missing `apislice-operator` is reported as `WARN` in CLI-only mode).

---

## 5. Wire Up CI (Direct CLI or Zero-Privilege Operator Mode)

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
      platform-namespace: apislice-system
      image: ghcr.io/org/my-operator:pr-${{ github.event.number }}
      # Defaults to `group` so unmodified operators work cleanly.
      # For group mode in CI, set skip-build: false and push-image: true so the image is built from rewritten API group source.
      mode: group
      skip-build: false
      push-image: true
      base-ref: origin/main
      ttl: 24h
      # Optional: pin release binary, submit PreviewSlice CR (uses `apislice wait/status --from-previewslice`), enable apiProxy / cert-manager / PSA / NetworkPolicy
      # apislice-version: v0.1.0
      # use-operator: true
      # api-proxy: true
      # proxy-image: ghcr.io/sh05/kube-apislice:v0.1.0
      # proxy-port: "16443"
      # proxy-rewrite-namespaces: false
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
      platform-namespace: apislice-system
    secrets:
      KUBECONFIG_B64: ${{ secrets.STAGING_KUBECONFIG_B64 }}
```

### Option B: GitOps / Platform Operator Mode (`PreviewSlice` CRD)

Install the platform stack once as cluster admin (via Helm Chart or Kustomize):

```bash
# Helm Chart via GHCR OCI (supports operator.leaderElect=true, operator.allowedProxyImages, and operator.serviceMonitor.enabled=true)
helm upgrade --install kube-apislice oci://ghcr.io/sh05/kube-apislice/charts/kube-apislice \
  --version 0.1.0 --namespace apislice-system --create-namespace

# Or combined production Kustomize stack (base + GC CronJob + Operator + CI submitter RBAC)
kubectl apply -k github.com/sh05/kube-apislice/deploy?ref=v0.1.0

# Or install individual bundles (both include ../base idempotently)
kubectl apply -k github.com/sh05/kube-apislice/deploy/operator?ref=v0.1.0
kubectl apply -k github.com/sh05/kube-apislice/deploy/platform?ref=v0.1.0
```

Submit slices from CI using the low-privilege ServiceAccount (`apislice-ci-submitter`, scoped solely to `previewslices` and `configmaps` in the platform namespace):

```bash
apislice render --id pr-123 --mode auto \
  --platform-namespace apislice-system \
  --image ghcr.io/org/my-operator:pr-123 \
  --emit-cr --out .tmp/op-render
kubectl -n apislice-system apply --server-side --force-conflicts -f .tmp/op-render/previewslice.yaml
apislice wait --id pr-123 --from-previewslice --platform-namespace apislice-system
apislice status --id pr-123 --from-previewslice --events --markdown
```

The operator re-validates guardrails in-cluster before creating any resources, mints and rotates TLS secrets internally (or delegates issuance/CA injection to a `cert-manager` `ClusterIssuer` when `--cert-issuer` / `spec.certIssuerRef` is set), enforces TTL expiration, and automatically retries `DeleteStalled` teardown until all CRs and runtime namespaces are gone.

For threat boundaries and production hardening guidance, see [`docs/threat-model.md`](threat-model.md). CLI distribution templates are provided under [`packaging/krew/apislice.yaml`](../packaging/krew/apislice.yaml) and [`packaging/homebrew/apislice.rb`](../packaging/homebrew/apislice.rb).

---

## 6. Day-2 Operations Checklist

- **Extend & Inspect Slices**: Use `apislice extend --id pr-123 --ttl 48h` to renew an active slice's TTL (works for low-privilege CI submitters too by syncing `PreviewSlice.spec.ttl` even if `PreviewRecord` ConfigMap updates return `Forbidden`), `apislice status --id pr-123 --events` (or `--from-previewslice --events`) to inspect recent `events.k8s.io/v1` Events, and `apislice logs --id pr-123 --container manager` (or `--container apislice-apiproxy` / `--container all`) to inspect pod logs.
- **Slice Hardening & Blast-Radius Control**: Enable `--enforce-psa-restricted` and `--network-policy` (or `security` in `apislice.yaml`) to attach Pod Security Admission `restricted` labels and synthesize `apislice-system-isolation` `NetworkPolicy` inside `as-<id>-system`. Set `--max-active-slices` (Helm `operator.maxActiveSlices`) and `--allowed-proxy-images` (Helm `operator.allowedProxyImages`) to bound concurrency and proxy image sources.
- **Garbage collection**: `deploy/platform/gc-cronjob.yaml` reclaims expired or `DeleteStalled` slices (including expired orphan `Failed`/`Pending` `PreviewSlice` CRs without a `PreviewRecord` ConfigMap), delegates `PreviewSlice`-managed slices to CR deletion, and supports `--metrics-file` (written with mode `0644` for Prometheus textfile collectors) and `--webhook-url` alerts.
- **Helm Chart Hardening**: `charts/kube-apislice` includes `values.schema.json`, `NOTES.txt`, optional `operator.podDisruptionBudget` (`replicas >= 2` for `minAvailable: 1`, or set `maxUnavailable`), and optional `operator.networkPolicy`.
- **Metrics, Events & Alerts**: `apislice-operator` watches `BundleConfigMap` updates for instant reconciliation, emits `events.k8s.io/v1` Events (`Applied`, `Ready`, `GuardrailRejected`, `QuotaExceeded`, `ApplyError`, `DeleteStalled`, `TTLExpired`, `Deleted`), skips redundant steady-state writes via `appliedDigest`, and exposes Prometheus metrics on `:8080/metrics` (`apislice_operator_reconcile_total`, `apislice_operator_guardrail_rejections_total`, `apislice_operator_quota_rejections_total`, `apislice_operator_active_slices`, `apislice_operator_slice_phase`, `apislice_operator_cert_expiry_timestamp_seconds`). Enable `operator.prometheusRule.enabled=true` in the Helm chart for ready-made alerts and import [`deploy/monitoring/grafana-dashboard.json`](../deploy/monitoring/grafana-dashboard.json) into Grafana.
- **Dry-run rendering**: Run `apislice render --id pr-test --out .tmp/render` locally to inspect rewritten API groups, audit reports (`diff-audit.json`, `residual-audit.json`), and generated manifests before touching any cluster.
