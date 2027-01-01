# kube-apislice

[![CI](https://github.com/sh05/kube-apislice/actions/workflows/ci.yaml/badge.svg)](https://github.com/sh05/kube-apislice/actions/workflows/ci.yaml)
[![Security](https://github.com/sh05/kube-apislice/actions/workflows/security.yaml/badge.svg)](https://github.com/sh05/kube-apislice/actions/workflows/security.yaml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/sh05/kube-apislice/badge)](https://scorecard.dev/viewer/?uri=github.com/sh05/kube-apislice)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)

[Website](https://apislice.sh05.dev) | [English](README.md) | [日本語](README.ja.md)

> **Carve out isolated API-group slices on a shared multi-tenant Kubernetes cluster for PR previews.**

`kube-apislice` (CLI: **`apislice`**) lets platform teams run concurrent end-to-end previews for **Kubernetes Controller / Operator PRs that change CRDs** on a shared multi-tenant staging cluster — without spinning up a full cluster per PR.

- **Preserves real multi-tenant boundaries**: Keeps a separate **System Namespace** (`as-<id>-system`) and multiple **Tenant Namespaces** (`as-<id>-<tenant>`).
- **Handles controller-created runtime namespaces**: Operators that dynamically create `Namespace` (+ `ResourceQuota` / `Deployment` / `Service`) resources per CR run safely inside prefix-fenced `ValidatingAdmissionPolicy` (VAP) guardrails.
- **Connects directly to un-duplicated shared staging components**: Standard workloads pass through real shared staging VAPs and controllers (e.g. `staging-policy-controller`), while `status` / `wait` explicitly report `verifiedAgainstStaging` and `outOfScope`.
- **KEP-3659 ApplySet lifecycle & ordered two-phase teardown**: Supports automatic pruning, multi-CRD Kustomize overlays, `--mode=auto|group|shard`, multi-version conversion webhooks, GC CronJob, and an optional in-cluster **`PreviewSlice` Operator**.

For a 5-minute setup guide on your own Kubebuilder / Operator SDK repo, see [**docs/onboarding.md**](docs/onboarding.md) ([日本語](docs/onboarding.ja.md)).
For a codebase walkthrough and pre-`v0.1.0` reading map with Mermaid diagrams, see [**docs/codebase-guide.md**](docs/codebase-guide.md) ([日本語](docs/codebase-guide.ja.md)).

---

## Why API-Group Slicing (Not Version Separation)?

On Kubernetes API Server, adding a PR-only API **version** (`hoge/pr-v123`) does **not** isolate reconciliation: the API server converts between versions over the same etcd key space, so `main` and PR controllers fight over the same CRs and CRD `spec.versions`.

| Aspect | Version Separation (`hoge/pr-v123`) | API-Group Slicing (`pr-123.hoge/v1`) |
| --- | --- | --- |
| CRD / etcd space | Shared single CRD & etcd key space | Independent CRD & etcd key space |
| Visibility from `main` | PR CRs are visible and reconciled by `main` | Completely invisible (distinct GVK) |
| CRD update conflicts | Concurrent PRs overwrite `spec.versions` | Zero conflicts across concurrent PRs |
| Teardown safety | Easy to corrupt shared schema/stored versions | Clean removal after CRs & runtime namespaces drain |

When a PR has **no API/CRD diff**, `--mode=auto` selects the lighter **`shard`** mode: zero Go/CRD rewriting, shared base CRDs, and label-based isolation (`apislice.sh05.dev/preview-id`).

---

## Architecture

```mermaid
flowchart LR
  subgraph Platform["apislice CLI / apislice-operator"]
    direction TB
    RW["Rewrite (Go AST + markers)<br/>+ controller-gen"]
    DA["DiffAudit<br/>(inverse-normalize)"]
    GR["Guardrails<br/>(RBAC / Webhook / CRD / NS)"]
    RA["ResidualAudit<br/>(independent scan)"]
    LC["Lifecycle & ApplySet<br/>(apply / wait / prune / delete / gc)"]
    RW --> DA --> GR --> RA --> LC
  end

  subgraph Cluster["Shared Multi-Tenant Cluster (kind for E2E)"]
    subgraph Shared["Un-duplicated Shared Staging"]
      VAP["Staging VAP<br/>(staging-deployment-policy)"]
      SPC["staging-policy-controller<br/>(Service -> NetworkPolicy)"]
      FENCE["5 Platform VAPs<br/>(routing-label / namespace / workload / gc-guard / state-guard)"]
    end

    Main["main (workloads.example.io)<br/>app-system -> team-alpha, team-beta"]
    PRA["PR-A (pr-a.workloads.example.io)<br/>as-pr-a-system -> as-pr-a-team-alpha/beta"]
    PRShard["PR-SHARD (shared CRD, shard mode)<br/>as-pr-shard-system -> as-pr-shard-team-alpha/beta"]
  end

  Platform -->|"KEP-3659 ApplySet"| PRA
  Platform -->|"KEP-3659 ApplySet"| PRShard
  Main -->|"standard Deployment / Service"| Shared
  PRA -->|"standard Deployment / Service"| Shared
  PRShard -->|"standard Deployment / Service"| Shared
```

---

## Quick Start

### Install Platform Manifests (Helm Chart or Kustomize)

```bash
# Helm Chart from GHCR OCI (createNamespace defaults to false; pass --create-namespace on first install)
helm upgrade --install kube-apislice oci://ghcr.io/sh05/kube-apislice/charts/kube-apislice \
  --version 0.1.0 --namespace apislice-system --create-namespace \
  --set operator.allowedProxyImages[0]=ghcr.io/sh05/kube-apislice:

# Or install from local chart checkout:
helm upgrade --install kube-apislice ./charts/kube-apislice \
  --namespace apislice-system --create-namespace

# Or Kustomize bundles (remote or local):
# Combined production stack (base Namespace/SA/5 VAPs + GC CronJob + Operator + CI submitter RBAC; zero duplicates, zero demo resources)
kubectl apply -k github.com/sh05/kube-apislice/deploy?ref=v0.1.0

# Or individual bundles (each includes ../base idempotently):
kubectl apply -k github.com/sh05/kube-apislice/deploy/base?ref=v0.1.0
kubectl apply -k github.com/sh05/kube-apislice/deploy/platform?ref=v0.1.0
kubectl apply -k github.com/sh05/kube-apislice/deploy/operator?ref=v0.1.0

# Staging demo environment (includes ../base + demo namespaces + staging-policy-controller)
kubectl apply -k github.com/sh05/kube-apislice/deploy/staging?ref=v0.1.0
```

### Local Development & Verification

```bash
make tidy          # runs go mod tidy across all 3 Go modules (decoupled from make test)
make lint          # go vet + golangci-lint v2.15.0 (all 3 modules + e2e -tags=e2e)
make test          # go test -race across api/internal/cmd + examples/{app,vanilla}-operator
make build         # builds bin/apislice & bin/apislice-operator with -ldflags version metadata
make vulncheck     # runs govulncheck across all 3 Go modules
make e2e           # runs Proof #1-#12 on an isolated kind cluster (.tmp/kind-kubeconfig.yaml)
make kind-down     # removes the temporary kind cluster and kubeconfig
```

> `make e2e` **never** touches `~/.kube/config` or your current kubectl context.

---

## CLI Reference

| Subcommand | Purpose | Key Flags |
| --- | --- | --- |
| `apislice render` | Offline mode resolution, API-group rewrite (`go-ast` or `manifest-only`), dual audits, guardrail check, and manifest emission (`--source` defaults to `.`) | `--id`, `--out`, `--source`, `--manifest-source`, `--rewrite-strategy=go-ast\|manifest-only`, `--platform-namespace`, `--mode=auto\|group\|shard`, `--api-proxy`, `--proxy-image`, `--proxy-port`, `--proxy-rewrite-namespaces`, `--base-source`, `--base-ref`, `--ttl`, `--cert-ttl`, `--cert-issuer`, `--enforce-psa-restricted`, `--network-policy`, `--emit-cr` |
| `apislice diff` | Offline dry-run plan (auto-cleans temp dir) showing mode, group(s), TLS mode, API proxy, security posture, substitutions, and ApplySet members | `--id`, `--source`, `--manifest-source`, `--rewrite-strategy`, `--platform-namespace`, `--mode`, `--api-proxy`, `--proxy-image`, `--proxy-port`, `--proxy-rewrite-namespaces`, `--base-source`, `--base-ref`, `--ttl`, `--cert-ttl`, `--cert-issuer`, `--enforce-psa-restricted`, `--network-policy`, `--json`, `--markdown` |
| `apislice apply` | Resolve mode, build/load image (skipped for `manifest-only`), apply ApplySet bundle, and prune removed members | `--id`, `--source`, `--manifest-source`, `--rewrite-strategy`, `--platform-namespace`, `--mode`, `--api-proxy`, `--proxy-image`, `--proxy-port`, `--proxy-rewrite-namespaces`, `--base-source`, `--base-ref`, `--ttl`, `--cert-ttl`, `--cert-issuer`, `--enforce-psa-restricted`, `--network-policy`, `--image`, `--tenant-namespaces`, `--kind-cluster`, `--skip-build`, `--kubeconfig`, `--context` |
| `apislice wait` | Verify CRDs Established, full rollout, ready EndpointSlice, and tenant `DryRun=All` probes (or poll `PreviewSlice.status.phase` with `--from-previewslice`) | `--id`, `--platform-namespace`, `--from-previewslice`, `--timeout`, `--json`, `--kubeconfig`, `--context` |
| `apislice status` | Inspect mode, ApplySetID, namespaces, CR counts per CRD, cert expiry, API proxy, controller pods, scope, recent Events, and stall diagnostics | `--id`, `--platform-namespace`, `--from-previewslice`, `--events`, `--json`, `--markdown`, `--kubeconfig`, `--context` |
| `apislice list` | List all managed slices under the platform namespace (`apislice-system` by default) | `--platform-namespace`, `--json`, `--markdown`, `--kubeconfig`, `--context` |
| `apislice delete` | Ordered 2-phase / 7-stage teardown (keeps conversion backends alive on `DeleteStalled`; preserves shared CRDs in `shard` mode) | `--id`, `--platform-namespace`, `--timeout`, `--keep-record`, `--direct`, `--json`, `--kubeconfig`, `--context` |
| `apislice gc` | Reclaim expired or `DeleteStalled` slices (incl. expired orphan `Failed`/`Pending` `PreviewSlice` CRs) with atomic `0644` Prometheus metrics & webhook alerts | `--platform-namespace`, `--ttl`, `--stalled-ttl`, `--include-stalled`, `--dry-run`, `--fail-on-stalled`, `--metrics-file`, `--webhook-url`, `--json`, `--markdown` |
| `apislice extend` | Extend a slice's TTL (succeeds for low-privilege CI submitters via `PreviewSlice.spec.ttl` even if `PreviewRecord` update is `Forbidden`) | `--id`, `--platform-namespace`, `--ttl`, `--json`, `--kubeconfig`, `--context` |
| `apislice logs` | Stream logs from a slice's controller pod(s) in `as-<id>-system` (supports `manager`, `apislice-apiproxy`, or `all`) | `--id`, `--platform-namespace`, `--container`, `--tail`, `--since`, `--previous`, `--follow`, `--kubeconfig`, `--context` |
| `apislice doctor` | Preflight diagnostic for `apislice.yaml`, local tools, and (with `--kubeconfig`) platform VAPs, operator, & `cert-manager` `ClusterIssuer` health | `--source`, `--platform-namespace`, `--controller-gen`, `--cert-issuer`, `--kubeconfig`, `--context`, `--json`, `--markdown` |
| `apislice init` | Scaffold `apislice.yaml` by inspecting `config/crd/bases`, Kustomize dirs, and Go API-group references | `--source`, `--out` (`-` for stdout), `--name`, `--force` |
| `apislice apiproxy` | Loopback Kubernetes API reverse proxy native sidecar injecting label selectors (`shard`/`main`), streaming `watch=true`, returning 404 on cross-shard item `GET`, and optional namespace prefixing | `--listen`, `--health-addr`, `--mode=shard\|main\|group`, `--group`, `--preview-id`, `--managed-namespace-prefix`, `--rewrite-namespaces`, `--tls-cert`, `--tls-key` |
| `apislice inject-proxy` | Offline staging manifest transformer injecting `apiproxy --mode=main`, localhost TLS Secret/CA ConfigMap, and webhook `objectSelector` exclusions without touching production manifests | `--input`, `--output`, `--namespace`, `--group`, `--proxy-image`, `--proxy-port`, `--cert-ttl` |
| `apislice transform-cr` | Offline multi-document CR YAML rewriter (`group` apiVersion rewrite or `shard` `preview-id` label attach) with optional namespace prefixing/remapping | `--id`, `--mode`, `--source`, `--group`, `--input`, `--output`, `--prefix-namespaces`, `--namespace-map` |
| `apislice completion` | Generate shell completion script for `bash`, `zsh`, or `fish` | `<bash\|zsh\|fish>` |
| `apislice version` | Print build version, commit, date, and Go runtime (`-v` / `--version`; operator supports `-version` and `-leader-elect`) | `--json` |

---

## Security Model (Defense in Depth)

1. **Strict pre-apply guardrails ([`internal/guardrail/validate.go`](internal/guardrail/validate.go))**:
   - Enforces namespace prefix fencing (`as-<id>-*`), ApplySet labels, webhook rules (`failurePolicy: Fail`, `timeoutSeconds` in `1..10`, `sideEffects: None`, `matchPolicy: Exact`, `namespaceSelector`), conversion webhook constraints, shard-mode protections, and Pod Security Admission `restricted` hardening on the slice `ServiceAccount`, `Service`, and `Deployment` (forbidding `hostNetwork`/`hostPID`/`hostIPC`/`shareProcessNamespace`, `initContainers`, `ephemeralContainers`, `hostPath`, arbitrary `Secret` mounts, `privileged`, and requiring `capabilities.drop: ["ALL"]`).
   - Strict RBAC allowlist (`extraAllowedResources` permits declared non-forbidden resources; `readOnly: true` / operator `:readonly` restricts verbs to `get`/`list`/`watch` and unlocks read-only-eligible cluster resources `storage.k8s.io`, `scheduling.k8s.io`, `node.k8s.io`, `apiextensions.k8s.io`, and core `nodes`/`persistentvolumes`, but can **never** unlock always-forbidden groups, `baseGroup` in group mode, `secrets`, or `*`).
2. **5 Platform `ValidatingAdmissionPolicy` rules ([`deploy/base/vaps.yaml`](deploy/base/vaps.yaml))**:
   - `apislice-routing-label-guard` — prevents spoofing `apislice.sh05.dev/preview-id` (supports custom operator SA names via `as-*-system:*`).
   - `apislice-namespace-fencing` — restricts slice controller namespace mutations to its own `as-<id>-*` prefix.
   - `apislice-workload-fencing` — restricts slice controller namespaced mutations (including subresources via `resources: ["*/*"]`) to its own `as-<id>-*` namespaces and allows only root `events`/`leases` inside its system namespace.
   - `apislice-platform-gc-guard` — restricts `apislice-platform` DELETEs to resources labeled `apislice.sh05.dev/preview-id` + `managed-by=apislice` (or `created-by=preview-controller`).
   - `apislice-state-guard` — protects `apislice-*` `PreviewRecord` ConfigMaps in the platform namespace from confused-deputy tampering (allowing `apislice-bundle-*` submissions only).
3. **Zero-trust `apislice-operator` ([`cmd/apislice-operator`](cmd/apislice-operator))**:
   - CI submits only a `BundleConfigMap` + `PreviewSlice` CR (no TLS Secrets) using a namespace-scoped Role (`previewslices` and `configmaps` in the platform namespace only).
   - The operator watches `BundleConfigMap` updates for instant reconciliation, re-validates guardrails and `--allowed-proxy-images` (Helm `operator.allowedProxyImages`) in-cluster before creating any resource, enforces optional `--max-active-slices` concurrency quotas (`Pending` + `QuotaExceeded`), skips redundant steady-state writes via `appliedDigest`, emits `events.k8s.io/v1` Events (`Applied`, `Ready`, `GuardrailRejected`, `QuotaExceeded`, `ApplyError`, `DeleteStalled`, `TTLExpired`, `Deleted`), mints/rotates both webhook and proxy TLS certificates with dual-CA overlap (or delegates to a `cert-manager` `ClusterIssuer` via `spec.certIssuerRef` / `--cert-issuer`), enforces TTL expiration, automatically requeues `DeleteStalled` teardowns, and exposes Prometheus metrics on `:8080/metrics` (`apislice_operator_reconcile_total`, `apislice_operator_guardrail_rejections_total`, `apislice_operator_quota_rejections_total`, `apislice_operator_active_slices`, `apislice_operator_slice_phase`, `apislice_operator_cert_expiry_timestamp_seconds`).
   - `apislice gc` automatically delegates `PreviewSlice`-managed slices to `PreviewSlice` CR deletion (and reclaims expired orphan `Failed`/`Pending` CRs), and Helm Chart ships `values.schema.json`, `NOTES.txt`, optional `PodDisruptionBudget` (`minAvailable` / `maxUnavailable`), and optional `NetworkPolicy`.

For the full trust-boundary analysis and 13-scenario attack matrix (including the Kubernetes VAP self-evaluation exemption), see [**docs/threat-model.md**](docs/threat-model.md) ([日本語](docs/threat-model.ja.md)).

> **Non-goal**: API-group slicing on a shared cluster is **not** a security sandbox for untrusted PR code. Use separate ephemeral clusters for untrusted workloads.

---

## CI, Releases & Supply-Chain Security

- **CI ([`.github/workflows/ci.yaml`](.github/workflows/ci.yaml))**: Least-privilege `permissions: {}`, checksum-verified `kustomize` install (no `curl | bash`), `go vet`, `golangci-lint` v2, `make test` (`-race`), `make build`, and isolated `kind` E2E.
- **Reusable PR Preview Workflow ([`.github/workflows/apislice-preview.yaml`](.github/workflows/apislice-preview.yaml))**: `workflow_call` supporting external callers (`apislice-version` checksum-verified download or local in-repo build), `apply` / `delete`, optional `use-operator`, `cert-issuer`, `enforce-psa-restricted`, `network-policy`, `include-events`, isolated kubeconfig, `$GITHUB_STEP_SUMMARY`, and sticky PR comment upsert.
- **Security Scanning ([`.github/workflows/security.yaml`](.github/workflows/security.yaml))**: `govulncheck` (all 3 Go modules), Trivy (`vuln,secret,misconfig` with tightly scoped [`.trivyignore.yaml`](.trivyignore.yaml) for VAP-fenced platform RBAC), CodeQL (`go`, `actions`), and OpenSSF Scorecard.
- **Releases ([`.github/workflows/release.yaml`](.github/workflows/release.yaml) + [`.github/release.yml`](.github/release.yml))**: Static `-trimpath` binaries (`linux/{amd64,arm64}` and `darwin/{amd64,arm64}`), `checksums.txt`, pre-push Trivy image scan, multi-arch GHCR images (`linux/amd64,linux/arm64`) with SBOM/provenance, auto-generated release notes, and SLSA attestations (`actions/attest@v4`).
- **Renovate ([`.github/renovate.json`](.github/renovate.json))**: Groups `k8s.io/*` + `controller-runtime`, runs `gomodTidy`, sets `minimumReleaseAge: "3 days"` with immediate `osvVulnerabilityAlerts`, and tracks `controller-gen` in `Makefile` + `KUSTOMIZE_VERSION` in `ci.yaml`.

---

## Verified E2E Suite (`make e2e` — Proofs #1–#12)

1. **Multi-CRD + Kustomize overlay + ApplySet prune + RBAC & 5 VAPs**
2. **Concurrent `AppWorkload` + `AppRoute` CRs & 22-case schema/webhook matrix**
3. **Un-duplicated shared staging `staging-policy-controller` & `PolicyBlocked` reporting**
4. **Two-phase teardown, `DeleteStalled` diagnostics, full cleanup & zero impact on `main`**
5. **`--mode=auto` label sharding mode (shared CRD, `main` isolation, clean shard deletion)**
6. **Multi-version CRD (`v1alpha1` ↔ `v1beta1`) conversion webhook & backend survival during `DeleteStalled`**
7. **`status --markdown`, `list`, `apislice gc`, Prometheus `--metrics-file`, and in-cluster GC CronJob**
8. **`PreviewSlice` CRD & `apislice-operator` (Helm Chart `upgrade --install`, `apislice doctor`, low-privilege CI submitter, zero-trust `secrets` & `apislice-state-guard` rejection, live `/metrics` proxy verification, and `DeleteStalled` automatic requeue)**
9. **Helm Chart live API-server Server-Side Apply dry-run validation (OpenAPI schemas & VAP CEL expressions)**
10. **Zero-production-code-change [`examples/vanilla-operator/`](examples/vanilla-operator/) in BOTH `--mode=group` (zero sidecar overhead) AND `--mode=shard` (via `apislice apiproxy` native sidecar + `apislice inject-proxy` on staging `main`)**
11. **`PreviewSlice` + `apiProxy` + `NetworkPolicy` + `apislice logs --container=apislice-apiproxy` + `apislice status --from-previewslice --events --markdown`**
12. **`rewriteStrategy: manifest-only` multi-API-group (`apps.spoke.example.io` + `net.spoke.example.io`) + decoupled `--manifest-source` + preserved hardcoded webhook path + `apislice transform-cr` + read-only `extraAllowedResources` (`storage.k8s.io:storageclasses:readonly`)**

---

## Key Files & Community

- [`website/`](website/) & [`.github/workflows/pages.yaml`](.github/workflows/pages.yaml) — Zero-dependency bilingual product website deployed to GitHub Pages (`https://apislice.sh05.dev/`)
- [`schemas/apislice.schema.json`](schemas/apislice.schema.json) — JSON Schema (Draft 2020-12) for `apislice.yaml`
- [`docs/onboarding.md`](docs/onboarding.md) / [`docs/onboarding.ja.md`](docs/onboarding.ja.md) — 5-minute onboarding guide (EN / JA)
- [`docs/threat-model.md`](docs/threat-model.md) / [`docs/threat-model.ja.md`](docs/threat-model.ja.md) — Enterprise threat model & defense-in-depth matrix (EN / JA)
- [`packaging/krew/apislice.yaml`](packaging/krew/apislice.yaml) — Krew (`kubectl apislice`) plugin manifest template (populated automatically in releases as `apislice.krew.yaml`)
- [`packaging/homebrew/apislice.rb`](packaging/homebrew/apislice.rb) — Homebrew Formula template with shell completions (populated automatically in releases as `apislice.rb`)
- [`deploy/monitoring/grafana-dashboard.json`](deploy/monitoring/grafana-dashboard.json) — Ready-to-import Grafana dashboard (pair with Helm `operator.prometheusRule.enabled=true`)
- [`README.ja.md`](README.ja.md) — Full Japanese documentation
- [`SECURITY.md`](SECURITY.md) / [`SECURITY.ja.md`](SECURITY.ja.md) — Private Vulnerability Reporting & release verification (EN / JA)
- [`CONTRIBUTING.md`](CONTRIBUTING.md) / [`CONTRIBUTING.ja.md`](CONTRIBUTING.ja.md) — Contribution guidelines (EN / JA)
- [`CODE_OF_CONDUCT.md`](CODE_OF_CONDUCT.md) / [`CODE_OF_CONDUCT.ja.md`](CODE_OF_CONDUCT.ja.md) — Contributor Covenant v2.1 (EN / JA)
- [`LICENSE`](LICENSE) — Apache-2.0
