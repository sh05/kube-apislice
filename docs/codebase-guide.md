# kube-apislice Codebase Guide & Reading Map

English | [日本語](codebase-guide.ja.md)

A practical walkthrough for reviewing the codebase directly in GitHub's web or mobile UI before cutting `v0.1.0`. Every path links straight to the corresponding file in this repository.

> **Why Markdown instead of HTML or an Actions artifact?** GitHub displays raw source for `.html` files in `blob/`, and GitHub Actions artifacts require downloading and unzipping locally. Markdown renders natively with Mermaid diagrams, tables, and clickable links from anywhere.

---

## 1. The 30-Second Overview

The repository contains **3 Go modules** and **3 binaries**:

- **Go Modules**
  1. `.` (root): `api/`, `internal/`, `cmd/`, `e2e/`
  2. [`examples/app-operator/`](../examples/app-operator/) — multi-CRD (`AppWorkload` / `AppRoute`), 2 webhooks, and Kustomize overlay test target
  3. [`examples/vanilla-operator/`](../examples/vanilla-operator/) — **zero-production-code-change** standard operator (`Widget` CRD, no webhooks) for `apiproxy` sharding proofs
- **Binaries ([`cmd/`](../cmd/))**
  - [`cmd/apislice/`](../cmd/apislice/main.go) — developer/CI CLI (17 subcommands; `apiproxy` also serves as the native sidecar binary)
  - [`cmd/apislice-operator/`](../cmd/apislice-operator/main.go) — in-cluster zero-trust `PreviewSlice` Operator
  - [`cmd/staging-policy-controller/`](../cmd/staging-policy-controller/main.go) — minimal shared staging demo controller (`Service` -> `NetworkPolicy`)

```mermaid
flowchart TD
  subgraph Entry["Entrypoints (cmd/)"]
    CLI["cmd/apislice<br/>17 subcommands + apiproxy"]
    OP["cmd/apislice-operator<br/>PreviewSlice Reconciler"]
    SPC["cmd/staging-policy-controller<br/>Shared staging demo"]
  end

  subgraph Core["Shared Pipeline (internal/)"]
    CFG["config<br/>target / mode / resolved"]
    RW["rewrite<br/>AST rewrite / DiffAudit / ResidualAudit"]
    MAN["manifest + certs + applyset<br/>Bundle / TLS / ApplySet"]
    GR["guardrail<br/>Static security validation"]
    KUBE["kube + state<br/>Apply / Wait / Delete / GC"]
    PROXY["apiproxy<br/>localhost HTTPS proxy"]
    OPPKG["operator<br/>Zero-trust checks / CA rotation / Quota"]
  end

  API["api/v1alpha1<br/>PreviewSlice CRD types"]
  DEPLOY["deploy/ + charts/kube-apislice/<br/>5 VAPs / RBAC / Helm / Kustomize"]

  CLI --> CFG
  CLI --> RW
  CLI --> MAN
  CLI --> GR
  CLI --> KUBE
  CLI --> PROXY
  OP --> OPPKG
  OPPKG --> API
  OPPKG --> CFG
  OPPKG --> MAN
  OPPKG --> GR
  OPPKG --> KUBE
  KUBE --> DEPLOY
```

---

## 2. Recommended Reading Routes

If you only have 15 minutes before tagging `v0.1.0`, **Route A** covers the core design and safety invariants.

| Route | Time | Reading Order | What You Learn |
|---|---|---|---|
| **A. Core Pipeline (Start Here)** | ~15 min | 1. [`internal/config/target.go`](../internal/config/target.go) / [`resolved.go`](../internal/config/resolved.go)<br>2. [`cmd/apislice/main.go`](../cmd/apislice/main.go) (`prepareSlice`)<br>3. [`internal/rewrite/rewrite.go`](../internal/rewrite/rewrite.go) / [`audit.go`](../internal/rewrite/audit.go)<br>4. [`internal/manifest/bundle.go`](../internal/manifest/bundle.go)<br>5. [`internal/guardrail/validate.go`](../internal/guardrail/validate.go)<br>6. [`internal/kube/apply.go`](../internal/kube/apply.go) / [`delete.go`](../internal/kube/delete.go) | Canonical config shared by CLI & Operator, AST rewrite + dual audits, ApplySet lifecycle, and 7-stage teardown |
| **B. Zero-Code Sharding / `apiproxy`** | ~10 min | 1. [`internal/apiproxy/proxy.go`](../internal/apiproxy/proxy.go)<br>2. [`internal/manifest/deployment.go`](../internal/manifest/deployment.go) / [`inject.go`](../internal/manifest/inject.go)<br>3. [`cmd/apislice/cmd_proxy.go`](../cmd/apislice/cmd_proxy.go)<br>4. [`examples/vanilla-operator/`](../examples/vanilla-operator/) | How `preview-id` label isolation works with zero Go code edits and how `inject-proxy` wraps staging `main` |
| **C. Zero-Trust `PreviewSlice` Operator** | ~15 min | 1. [`api/v1alpha1/previewslice_types.go`](../api/v1alpha1/previewslice_types.go)<br>2. [`cmd/apislice-operator/main.go`](../cmd/apislice-operator/main.go)<br>3. [`internal/operator/reconciler.go`](../internal/operator/reconciler.go)<br>4. [`internal/operator/spec.go`](../internal/operator/spec.go) / [`tls.go`](../internal/operator/tls.go) / [`delete.go`](../internal/operator/delete.go) / [`metrics.go`](../internal/operator/metrics.go) | Keeping ClusterRole/CRD/TLS Secret privileges out of CI, in-cluster re-validation, CA rotation, and quotas |
| **D. Pre-`v0.1.0` Security & Packaging** | ~15 min | 1. [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml)<br>2. [`deploy/kustomization.yaml`](../deploy/kustomization.yaml)<br>3. [`charts/kube-apislice/values.yaml`](../charts/kube-apislice/values.yaml) / [`templates/`](../charts/kube-apislice/templates/)<br>4. [`.github/workflows/release.yaml`](../.github/workflows/release.yaml)<br>5. [`scripts/render_release_packages.py`](../scripts/render_release_packages.py) | 5 platform VAP CEL boundaries, production Helm/Kustomize defaults, release assets, and SLSA attestations |

---

## 3. Four Core Flows in Mermaid

### Flow 1: `apislice apply` (`--mode=auto` Branching & Dual Audits)

```mermaid
flowchart LR
  IN["Source + apislice.yaml<br/>+ --id / --mode"] --> RES["config.ResolveSliceConfig<br/>(mode / group / TLS / proxy)"]
  RES -->|"group"| RW["rewrite.Rewrite<br/>(Go AST + markers + controller-gen)"]
  RW --> DA["rewrite.DiffAudit<br/>(inverse-normalized byte check)"]
  DA --> BB["manifest.BuildBundle<br/>(ApplySet labels + TLS)"]
  RES -->|"shard"| BB2["manifest.BuildBundle<br/>(no CRDs + apiproxy sidecar)"]
  BB --> GR["guardrail.ValidateBundle<br/>(RBAC / Webhook / CRD / PSA)"]
  BB2 --> GR
  GR -->|"group"| RA["rewrite.ResidualAudit<br/>(zero baseGroup leftovers)"]
  GR -->|"shard"| AP["kube.Apply<br/>(ordered apply + safe prune)"]
  RA --> AP
```

### Flow 2: `apislice delete` (2-Phase / 7-Stage Teardown & `DeleteStalled`)

```mermaid
stateDiagram-v2
  [*] --> Phase1_DeleteCRs: 1. DELETE owned CRs (shard filters preview-id)
  Phase1_DeleteCRs --> Phase2_WaitDrain: 2. Wait for 0 CRs & 0 runtime NSs
  Phase2_WaitDrain --> DeleteStalled: Timeout (conversion backend kept alive)
  DeleteStalled --> Phase2_WaitDrain: Operator requeue / GC retry
  Phase2_WaitDrain --> DeleteWebhooks: 3. Delete Validating / Mutating Webhooks
  DeleteWebhooks --> DeleteWorkload: 4. Deployment / Service / Secret / RBAC / SA
  DeleteWorkload --> DeleteCRDs: 5. Delete CRDs (group mode only)
  DeleteCRDs --> DeleteNamespaces: 6. Delete Tenant NSs + System NS
  DeleteNamespaces --> DeleteParent: 7. Delete ApplySet parent PreviewRecord
  DeleteParent --> [*]
```

### Flow 3: Zero-Trust `PreviewSlice` Operator Reconcile

```mermaid
sequenceDiagram
  participant CI as CI (apislice-ci-submitter)
  participant API as Kubernetes API Server
  participant OP as apislice-operator
  participant GR as guardrail + TLS
  participant SL as as-{id}-* slice

  CI->>API: Submit BundleConfigMap (gzip) + PreviewSlice CR
  Note over CI,API: Role scoped to previewslices & configmaps only
  API-->>OP: Watch event (also watches BundleConfigMap)
  OP->>OP: Check name == spec.previewID & quotaMu slot
  OP->>OP: Check AllowedProxyImages / AllowedExtraResources
  OP->>GR: Mint/rotate dual-CA TLS (or ClusterIssuer)
  OP->>GR: Re-run guardrail.ValidateBundle in-cluster
  OP->>SL: kube.Apply, Wait Ready, emit Events
  OP->>API: Update PreviewSlice.status (phase / certExpiresAt)
```

### Flow 4: `apislice apiproxy` Native Sidecar

```mermaid
flowchart LR
  CTRL["Unmodified Controller Pod<br/>(manager container)"] -->|"HTTPS 127.0.0.1:16443<br/>localhost TLS"| PX["apislice apiproxy<br/>(native sidecar)"]
  PX -->|"list/watch: inject labelSelector<br/>single-item: fail-closed 404<br/>NS create: as-{id}- prefix"| APIS["Kubernetes API Server"]
```

---

## 4. Full Repository & 15 `internal/` Package Map

### Entrypoints & CRD Types

| Path | Responsibility |
|---|---|
| [`api/v1alpha1/previewslice_types.go`](../api/v1alpha1/previewslice_types.go) | `PreviewSlice` CRD `Spec`/`Status` (`previewID`/`mode`/`baseGroup` CEL immutability) |
| [`api/v1alpha1/groupversion_info.go`](../api/v1alpha1/groupversion_info.go) | GVK registration for `platform.apislice.sh05.dev/v1alpha1` |
| [`cmd/apislice/main.go`](../cmd/apislice/main.go) | CLI router, `usage()`, shared `registerSliceFlags`, and `prepareSlice` |
| [`cmd/apislice/cmd_lifecycle.go`](../cmd/apislice/cmd_lifecycle.go) | `render` / `diff` / `apply` / `wait` / `delete` (`--emit-cr`, `--from-previewslice`, `PreviewSlice` delegation) |
| [`cmd/apislice/cmd_ops.go`](../cmd/apislice/cmd_ops.go) | `status` / `list` / `gc` / `extend` / `logs` / `doctor` / `init` / `version` |
| [`cmd/apislice/cmd_proxy.go`](../cmd/apislice/cmd_proxy.go) | `apiproxy` / `inject-proxy` |
| [`cmd/apislice/cmd_transform.go`](../cmd/apislice/cmd_transform.go) | `transform-cr` (offline multi-document CR YAML rewriting for `group`/`shard` & namespace prefix/map) |
| [`cmd/apislice/completion.go`](../cmd/apislice/completion.go) | `completion` (`bash`, `zsh`, `fish`) |
| [`cmd/apislice-operator/main.go`](../cmd/apislice-operator/main.go) | Operator manager bootstrap (`--allowed-proxy-images`, `--max-active-slices`, `--leader-elect`) |
| [`cmd/staging-policy-controller/main.go`](../cmd/staging-policy-controller/main.go) | Shared staging demo controller |

### All 15 `internal/` Packages

| # | Package | Key Files | Responsibility |
|---|---|---|---|
| 1 | `config` | [`target.go`](../internal/config/target.go), [`mode.go`](../internal/config/mode.go), [`resolved.go`](../internal/config/resolved.go) | `apislice.yaml` loading/validation, `--mode=auto` detection, canonical `ResolvedSliceConfig` |
| 2 | `rewrite` | [`rewrite.go`](../internal/rewrite/rewrite.go), [`audit.go`](../internal/rewrite/audit.go), [`fuzz_test.go`](../internal/rewrite/fuzz_test.go) | Go AST + kubebuilder marker + Kustomize YAML rewriting, `DiffAudit`, and `ResidualAudit` |
| 3 | `certs` | [`tls.go`](../internal/certs/tls.go) | ECDSA P-256 webhook/localhost TLS generation, expiry checks, and CA bundle merging |
| 4 | `applyset` | [`applyset.go`](../internal/applyset/applyset.go) | KEP-3659 ApplySet ID hashing, parent annotations, and member removal diff |
| 5 | `manifest` | [`bundle.go`](../internal/manifest/bundle.go), [`kustomize.go`](../internal/manifest/kustomize.go), [`deployment.go`](../internal/manifest/deployment.go), [`webhooks.go`](../internal/manifest/webhooks.go), [`artifacts.go`](../internal/manifest/artifacts.go), [`main_bundle.go`](../internal/manifest/main_bundle.go), [`inject.go`](../internal/manifest/inject.go), [`previewslice.go`](../internal/manifest/previewslice.go), [`rewrite_objects.go`](../internal/manifest/rewrite_objects.go), [`transform_cr.go`](../internal/manifest/transform_cr.go) | `Bundle` assembly, Kustomize execution, `manifest-only` object rewriting, `transform-cr` offline CR rewriting, PSA-restricted Deployment normalization + `apiproxy` injection, webhooks, gzipped `BundleConfigMap`, and `inject-proxy` |
| 6 | `guardrail` | [`validate.go`](../internal/guardrail/validate.go) | Shared static validator (forbidden RBAC groups/`secrets`/`*`, webhook `url` denial, conversion limits, shard invariants, PSA restricted) |
| 7 | `apiproxy` | [`proxy.go`](../internal/apiproxy/proxy.go) | Loopback HTTPS reverse proxy (`list/watch` selector injection, single-item fail-closed 404, dynamic/direct Namespace prefix rewriting, cert reload) |
| 8 | `build` | [`image.go`](../internal/build/image.go) | Docker arch detection, static Linux cross-build, `docker build`, `kind load` |
| 9 | `state` | [`record.go`](../internal/state/record.go) | `PreviewRecord` ConfigMap persistence, `CRDRecord`, `VerificationScope`, `StallDiagnostics` |
| 10 | `kube` | [`client.go`](../internal/kube/client.go), [`apply.go`](../internal/kube/apply.go), [`delete.go`](../internal/kube/delete.go), [`gc.go`](../internal/kube/gc.go), [`ops.go`](../internal/kube/ops.go) | Explicit kubeconfig clients, ordered Apply & safe prune, 2-phase / 7-stage Delete, GC & Prometheus metrics |
| 11 | `operator` | [`reconciler.go`](../internal/operator/reconciler.go), [`spec.go`](../internal/operator/spec.go), [`tls.go`](../internal/operator/tls.go), [`delete.go`](../internal/operator/delete.go), [`metrics.go`](../internal/operator/metrics.go) | `PreviewSliceReconciler`, `quotaMu` admission, dual-CA rotation, `appliedDigest` skip, `DeleteStalled` requeue, Prometheus metrics |
| 12 | `doctor` | [`doctor.go`](../internal/doctor/doctor.go) | `apislice doctor` preflight checks (contract, tools, 5 VAPs, operator, `cert-manager` `ClusterIssuer`) |
| 13 | `initcfg` | [`init.go`](../internal/initcfg/init.go) | `apislice init` scaffolding from existing Kubebuilder / Operator SDK repos |
| 14 | `report` | [`markdown.go`](../internal/report/markdown.go), [`manifests_test.go`](../internal/report/manifests_test.go) | Markdown reporters (`status`/`diff`/`list`/`gc`) and manifest/workflow/bilingual docs drift tests |
| 15 | `version` | [`version.go`](../internal/version/version.go) | Build metadata (`Version`, `Commit`, `Date`, `GoVersion`) |

### Deployment, Packaging & E2E Assets

| Path | Role |
|---|---|
| [`deploy/base/`](../deploy/base/) | `Namespace/apislice-system`, `SA/apislice-platform`, 5 platform VAPs ([`vaps.yaml`](../deploy/base/vaps.yaml)) |
| [`deploy/kustomization.yaml`](../deploy/kustomization.yaml) | Combined production stack (`base` + `platform` + `operator`; zero duplicates, zero demo resources) |
| [`deploy/operator/`](../deploy/operator/) | `PreviewSlice` CRD, Operator Deployment, low-privilege `ci-submitter-rbac.yaml`, `Dockerfile.operator` |
| [`deploy/platform/`](../deploy/platform/) | GC CronJob (`gc-cronjob.yaml`) and `Dockerfile.apislice` |
| [`deploy/staging/`](../deploy/staging/) | Demo/E2E shared staging assets (excluded from production stack) |
| [`deploy/monitoring/grafana-dashboard.json`](../deploy/monitoring/grafana-dashboard.json) | Ready-to-import Grafana dashboard |
| [`charts/kube-apislice/`](../charts/kube-apislice/) | Production Helm Chart (`values.yaml`, `values.schema.json`, `templates/`) |
| [`examples/app-operator/`](../examples/app-operator/) | Multi-CRD, 2-webhook, Kustomize overlay test target |
| [`examples/vanilla-operator/`](../examples/vanilla-operator/) | Unmodified Kubebuilder-style Operator (`group` & `shard` proofs) |
| [`e2e/e2e_test.go`](../e2e/e2e_test.go) | Isolated `kind` E2E suite Proofs #1–#12 (paired with `e2e/fixtures/pr-*.patch`) |
| [`schemas/apislice.schema.json`](../schemas/apislice.schema.json) | Draft 2020-12 JSON Schema for `apislice.yaml` |
| [`packaging/`](../packaging/) & [`scripts/render_release_packages.py`](../scripts/render_release_packages.py) | Krew / Homebrew templates and release checksum renderer |
| [`.github/workflows/`](../.github/workflows/) | `ci.yaml`, `security.yaml`, `release.yaml`, `apislice-preview.yaml` |

### E2E Proof #1–#12 Index ([`e2e/e2e_test.go`](../e2e/e2e_test.go))

- **#1–#4**: Multi-CRD + Kustomize + ApplySet prune + 5 VAPs + 22-case matrix + shared `staging-policy-controller` + 2-phase teardown & `DeleteStalled` ([`pr-a.patch`](../e2e/fixtures/pr-a.patch), [`pr-b.patch`](../e2e/fixtures/pr-b.patch))
- **#5**: `--mode=auto` label sharding & shared CRD protection ([`pr-shard.patch`](../e2e/fixtures/pr-shard.patch))
- **#6**: `v1alpha1` ↔ `v1beta1` conversion webhook wiring & backend survival during `DeleteStalled` ([`pr-conv.patch`](../e2e/fixtures/pr-conv.patch))
- **#7**: `status --markdown`, `list`, `apislice gc`, `--metrics-file`, and GC CronJob
- **#8**: Helm Chart install, low-privilege CI submitter, `PreviewSlice` Operator, zero-trust rejections, `/metrics`, and `DeleteStalled` requeue
- **#9**: Helm Chart live API-server Server-Side Apply dry-run validation
- **#10**: Zero-code-change [`examples/vanilla-operator/`](../examples/vanilla-operator/) in both `group` and `shard` modes
- **#11**: `PreviewSlice` + `apiProxy` + `NetworkPolicy` + `logs --container=apislice-apiproxy` + `status --from-previewslice --events --markdown`
- **#12**: `rewriteStrategy: manifest-only` multi-API-group (`apps.spoke.example.io` + `net.spoke.example.io`) + `--manifest-source` + preserved webhook path + `apislice transform-cr` + read-only `extraAllowedResources` (`storage.k8s.io:storageclasses:readonly`)

---

## 5. 8-Point Pre-`v0.1.0` Self-Review Checklist

Focus your review on these 8 high-leverage spots:

1. **API Contract & Immutability**: Verify CEL `self == oldSelf` on `previewID`/`mode`/`baseGroup` in [`api/v1alpha1/previewslice_types.go`](../api/v1alpha1/previewslice_types.go) and DNS-1123 limits in [`schemas/apislice.schema.json`](../schemas/apislice.schema.json).
2. **Rewrite & Dual Audits**: Confirm no bypass exists across [`internal/rewrite/rewrite.go`](../internal/rewrite/rewrite.go) and [`internal/rewrite/audit.go`](../internal/rewrite/audit.go) (`DiffAudit` inverse byte match + `ResidualAudit` zero leftovers).
3. **5 Platform VAPs & Self-Evaluation Exemption**: Check CEL rules and `failurePolicy: Fail` in [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml) alongside RBAC protection notes in [`docs/threat-model.md`](threat-model.md).
4. **Operator Zero-Trust Boundary**: Review `quotaMu`, `AllowedProxyImages`, dual-CA rotation, and skipping fallback delete when never applied across [`internal/operator/reconciler.go`](../internal/operator/reconciler.go), [`tls.go`](../internal/operator/tls.go), and [`delete.go`](../internal/operator/delete.go).
5. **`apiproxy` Fail-Closed Isolation**: Check single-item GET/HEAD/PUT/PATCH/DELETE 404 isolation, gzip size caps, and direct `/api/v1/namespaces/<ns>` prefix rewriting in [`internal/apiproxy/proxy.go`](../internal/apiproxy/proxy.go).
6. **7-Stage Teardown & `DeleteStalled`**: Confirm [`internal/kube/delete.go`](../internal/kube/delete.go) preserves webhooks/workloads/CRDs until CRs and runtime namespaces reach 0, and never deletes shared CRDs in `shard` mode.
7. **Helm & Kustomize Production Defaults**: Check [`charts/kube-apislice/values.yaml`](../charts/kube-apislice/values.yaml) and [`deploy/kustomization.yaml`](../deploy/kustomization.yaml) contain zero demo resources or excessive privileges.
8. **Release Workflow & SLSA**: Inspect [`.github/workflows/release.yaml`](../.github/workflows/release.yaml) (prerelease guard, Trivy image gate, multi-arch GHCR, `actions/attest@v4`) and [`scripts/render_release_packages.py`](../scripts/render_release_packages.py).

Related guides: [5-Min Onboarding](onboarding.md) / [Threat Model (T1–T13)](threat-model.md) / [Security Policy](../SECURITY.md) / [Contributing](../CONTRIBUTING.md)
