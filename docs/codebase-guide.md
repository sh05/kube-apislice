# kube-apislice Codebase Guide & Reading Map

English | [日本語](codebase-guide.ja.md)

A practical walkthrough for reviewing the codebase directly in GitHub's web or mobile UI before tagging `v0.1.0`. Every function and path links straight to the corresponding line (`#L...`) in this repository.

> **Why Markdown instead of HTML or an Actions artifact?** GitHub displays raw source for `.html` files in `blob/`, and GitHub Actions artifacts require downloading and unzipping locally. Markdown renders natively with Mermaid diagrams, tables, and clickable source links from anywhere.

---

## Contents

1. [The 30-Second Mental Model & What to Skip First](#1-the-30-second-mental-model--what-to-skip-first)
2. [Concrete Walkthrough: Life of `pr-123` (`apislice apply --id pr-123`)](#2-concrete-walkthrough-life-of-pr-123-apislice-apply---id-pr-123)
3. [3 Execution Modes at a Glance](#3-3-execution-modes-at-a-glance)
4. [Reverse Lookup: "Where Is X Implemented?" (10 Key Questions)](#4-reverse-lookup-where-is-x-implemented-10-key-questions)
5. [Time-Boxed Reading Routes (Read vs Skip)](#5-time-boxed-reading-routes-read-vs-skip)
6. [4 Core Flows in Mermaid](#6-4-core-flows-in-mermaid)
7. [Full Repository & 15 `internal/` Package Map (with Line Counts)](#7-full-repository--15-internal-package-map-with-line-counts)
8. [8-Point Pre-`v0.1.0` Self-Review Checklist](#8-8-point-pre-v010-self-review-checklist)

---

## 1. The 30-Second Mental Model & What to Skip First

From a platform / distributed-systems perspective, `kube-apislice` rests on **3 pillars**:

1. **Vertical Slices**: Instead of cloning an entire cluster per PR, carve out only the API group (`pr-123.<baseGroup>`) and prefixed namespaces (`as-pr-123-*`), wire standard workloads directly to shared staging, and remove everything in 7 ordered stages.
2. **One Shared Engine**: Both [`cmd/apislice/`](../cmd/apislice/main.go) (17 subcommands) and [`cmd/apislice-operator/`](../cmd/apislice-operator/main.go) execute the exact same `config` → `manifest` → `guardrail` → `kube` pipeline — zero duplicated validation logic.
3. **Two-Layer Defense**: Pre-apply static checks in [`guardrail.ValidateBundle`](../internal/guardrail/validate.go#L186) backed by 5 fail-closed API-server ValidatingAdmissionPolicies ([`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml)).

> **Skip on First Pass (boilerplate / generated / fixtures)**
> - Generated code: `api/v1alpha1/zz_generated.deepcopy.go`
> - Formatting & glue: [`cmd/apislice/completion.go`](../cmd/apislice/completion.go), [`internal/report/markdown.go`](../internal/report/markdown.go), [`internal/version/version.go`](../internal/version/version.go)
> - Tests, fixtures, and examples: `*_test.go`, `e2e/fixtures/*`, [`examples/app-operator/`](../examples/app-operator/), [`examples/vanilla-operator/`](../examples/vanilla-operator/)

---

## 2. Concrete Walkthrough: Life of `pr-123` (`apislice apply --id pr-123`)

Keeping this concrete **Before (`main`) → After (`pr-123`)** table in mind makes the entire codebase immediately clear:

| Resource | Before (`main`) | After (`pr-123`, `group` mode) |
| --- | --- | --- |
| API Group | `workloads.example.io` | `pr-123.workloads.example.io` |
| CRD Name | `appworkloads.workloads.example.io` | `appworkloads.pr-123.workloads.example.io` |
| Control Plane NS | `app-system` | `as-pr-123-system` |
| Tenant NS | `team-alpha` / `team-beta` | `as-pr-123-team-alpha` / `as-pr-123-team-beta` |
| Dynamic Runtime NS | `payments-rt` | `as-pr-123-payments-rt` |
| ApplySet Parent State | none | `apislice-system/ConfigMap/apislice-pr-123` |
| Webhook Scope | All (excl. `!preview-id` on staging) | `namespaceSelector: apislice.sh05.dev/preview-id=pr-123` |

When you run `apislice apply --id pr-123`, [`prepareSlice`](../cmd/apislice/main.go#L169) orchestrates **Steps 1–5**, and Step 6 applies the validated bundle to the cluster.

| Step | What Happens | Jump Straight To |
| --- | --- | --- |
| **1. Config & Mode Resolution** | Loads `apislice.yaml`, resolves `auto` → `group` or `shard` from API/CRD diffs, builds `GroupMap`, normalizes TLS/proxy config | [`LoadTargetConfig`](../internal/config/target.go#L735) → [`ResolveSliceConfig`](../internal/config/resolved.go#L59) → [`ResolveMode`](../internal/config/mode.go#L19) |
| **2. API-Group Rewriting** | `go-ast` rewrites Go AST, kubebuilder markers, and Kustomize then runs `controller-gen`; `manifest-only` rewrites rendered YAML objects while preserving webhook paths | [`Rewrite`](../internal/rewrite/rewrite.go#L51) or [`rewriteLoadedArtifacts`](../internal/manifest/rewrite_objects.go#L15) |
| **3. Dual Audits** | `DiffAudit` verifies inverse-normalized byte equality; `ResidualAuditWithOptions` independently checks zero leftover base groups | [`DiffAudit`](../internal/rewrite/audit.go#L68), [`ResidualAuditWithOptions`](../internal/rewrite/audit.go#L203) |
| **4. Bundle Synthesis** | Attaches ApplySet labels, TLS (self-signed or `cert-manager`), PSA `restricted` hardening, `NetworkPolicy`, and optional `apiproxy` sidecar | [`assembleBundle`](../internal/manifest/bundle.go#L197), [`normalizeOperatorDeployment`](../internal/manifest/deployment.go#L316) |
| **5. Static Guardrails** | Enforces RBAC allowlist (`secrets` forbidden, always-forbidden groups, read-only rules), CRD isolation, webhook safety, and PSA `restricted` | [`ValidateBundle`](../internal/guardrail/validate.go#L186) (Workload [`L275`](../internal/guardrail/validate.go#L275) / CRD [`L736`](../internal/guardrail/validate.go#L736) / RBAC [`L822`](../internal/guardrail/validate.go#L822) / Webhook [`L1047`](../internal/guardrail/validate.go#L1047)) |
| **6. Ordered Apply & Teardown** | Applies parent → NS → CRD → RBAC → Workload → Webhook and safely prunes removed members; delete drains CRs & runtime NSs before touching webhooks/CRDs | [`Apply`](../internal/kube/apply.go#L35), [`Delete`](../internal/kube/delete.go#L87) |

---

## 3. 3 Execution Modes at a Glance

Use this table whenever you want to know which code paths run or are skipped in each mode.

| Stage / Behavior | `group` (`go-ast`, default) | `group` (`manifest-only`) | `shard` (+ `apiproxy`) |
| --- | --- | --- | --- |
| **Best For** | PRs changing CRDs, schemas, or webhooks | Separate manifest repo / runtime-injectable operator | Logic-only PRs with zero API/CRD diff |
| **Go AST Rewrite / `controller-gen`** | Runs ([`Rewrite`](../internal/rewrite/rewrite.go#L51)) | **Skipped** | **Skipped** |
| **Object-Level Rewrite** | Uses `controller-gen` output | Runs ([`rewriteLoadedArtifacts`](../internal/manifest/rewrite_objects.go#L15)) | **Skipped** (shared CRDs untouched) |
| **`DiffAudit` (inverse byte check)** | Runs ([`DiffAudit`](../internal/rewrite/audit.go#L68)) | **Skipped** | **Skipped** |
| **`ResidualAudit` (leftover scan)** | Scans source + rendered YAML | Rendered YAML only (`RenderedOnly` + `PreserveWebhookPaths`) | **Skipped** |
| **`docker build` / Image Build** | Runs (`--skip-build` optional) | **Skipped** (pre-built image) | Optional |
| **Owned CRDs** | `<plural>.pr-<id>.<baseGroup>` (multi-group) | `<plural>.pr-<id>.<baseGroup>` (multi-group) | **0** (never deletes shared CRDs) |
| **Webhook `clientConfig.service.path`** | Rewritten to target group | **Preserved** (matches pre-built handler) | Unchanged (isolated by `objectSelector`) |
| **`apiproxy` Native Sidecar** | Off (unless `rewriteNamespaces`) | Off (unless `rewriteNamespaces`) | Injected ([`injectProxySidecar`](../internal/manifest/deployment.go#L51)) |
| **External CR YAML Transform** | `controller-gen` samples / [`transform-cr`](../internal/manifest/transform_cr.go#L38) | [`apislice transform-cr`](../cmd/apislice/cmd_transform.go) (`apiVersion` rewrite) | [`apislice transform-cr`](../cmd/apislice/cmd_transform.go) (label attach) |

---

## 4. Reverse Lookup: "Where Is X Implemented?" (10 Key Questions)

Jump straight to the exact code backing the invariants that matter most.

| # | Question | Implementation (Direct Jump Links) |
| --- | --- | --- |
| **1** | How are zero leftover `baseGroup` references guaranteed? | [`replaceMultiAvoidingTargets`](../internal/rewrite/rewrite.go#L537) → [`DiffAudit`](../internal/rewrite/audit.go#L68) → [`ResidualAuditWithOptions`](../internal/rewrite/audit.go#L203) |
| **2** | Where are `secrets` / dangerous RBAC blocked and `:readonly` enforced? | [`validateRBAC`](../internal/guardrail/validate.go#L822), operator access-level check [`findUnapprovedExtraResources`](../internal/operator/spec.go#L11) |
| **3** | What fences slice controllers away from `main` and peer slices? | [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml): `routing-label-guard` ([`#L4`](../deploy/base/vaps.yaml#L4)), `namespace-fencing` ([`#L58`](../deploy/base/vaps.yaml#L58)), `workload-fencing` ([`#L111`](../deploy/base/vaps.yaml#L111)), `platform-gc-guard` ([`#L152`](../deploy/base/vaps.yaml#L152)), `state-guard` ([`#L215`](../deploy/base/vaps.yaml#L215)) |
| **4** | What stops `delete` / GC from removing `main` CRDs or Namespaces? | [`Delete`](../internal/kube/delete.go#L87), [`verifyOwnedLabels`](../internal/kube/delete.go#L505), VAP [`apislice-platform-gc-guard`](../deploy/base/vaps.yaml#L152) |
| **5** | Where are conversion backends kept alive during `DeleteStalled`? | [`Delete`](../internal/kube/delete.go#L87), [`buildStallDiagnostics`](../internal/kube/delete.go#L429), [`reconcileDelete`](../internal/operator/delete.go#L23) |
| **6** | How do zero-code sharding and fail-closed single-item 404s work? | [`ServeHTTP`](../internal/apiproxy/proxy.go#L273), [`handleItemGet`](../internal/apiproxy/proxy.go#L535), [`authorizeItemMutation`](../internal/apiproxy/proxy.go#L607), [`rewriteNamespaceCreate`](../internal/apiproxy/proxy.go#L424), staging `main` [`InjectMainProxyYAML`](../internal/manifest/inject.go#L36) |
| **7** | How are ClusterRole / CRD / TLS Secret rights kept out of CI? | [`Reconcile`](../internal/operator/reconciler.go#L209), dual-CA rotation [`loadOrGenerateTLSBundle`](../internal/operator/tls.go#L14), scoped Role [`ci-submitter-rbac.yaml`](../deploy/operator/ci-submitter-rbac.yaml) |
| **8** | Why don't overlapping suffixes (`sub.apps.io` vs `apps.io`) corrupt? | [`GroupMap`](../internal/config/target.go#L531), placeholder-masked [`replaceMultiAvoidingTargets`](../internal/rewrite/rewrite.go#L537), [`replaceGroupForm`](../internal/manifest/rewrite_objects.go#L94) |
| **9** | How does `manifest-only` preserve hardcoded webhook paths safely? | [`rewriteLoadedArtifacts`](../internal/manifest/rewrite_objects.go#L15), [`ResidualAuditWithOptions`](../internal/rewrite/audit.go#L203) |
| **10** | Where does offline multi-document CR rewriting (`transform-cr`) live? | [`TransformCRYAML`](../internal/manifest/transform_cr.go#L38), [`cmd/apislice/cmd_transform.go`](../cmd/apislice/cmd_transform.go) |

---

## 5. Time-Boxed Reading Routes (Read vs Skip)

If you only have 15 minutes before cutting `v0.1.0`, **Route A** covers 80% of the design and safety invariants.

| Route | Time | Read These Functions (in order) | Skip for Now |
| --- | --- | --- | --- |
| **A. Core Pipeline (Start Here)** | ~15 min | 1. [`prepareSlice`](../cmd/apislice/main.go#L169) (entry glue)<br>2. [`ResolveSliceConfig`](../internal/config/resolved.go#L59)<br>3. [`Rewrite`](../internal/rewrite/rewrite.go#L51) / [`DiffAudit`](../internal/rewrite/audit.go#L68)<br>4. [`assembleBundle`](../internal/manifest/bundle.go#L197)<br>5. [`ValidateBundle`](../internal/guardrail/validate.go#L186) → [`validateRBAC`](../internal/guardrail/validate.go#L822)<br>6. [`Delete`](../internal/kube/delete.go#L87) | Small getters in `target.go`, YAML marshaling in `bundle.go`, `completion.go` |
| **B. Zero-Code Sharding / `apiproxy`** | ~10 min | 1. [`ServeHTTP`](../internal/apiproxy/proxy.go#L273)<br>2. [`handleItemGet`](../internal/apiproxy/proxy.go#L535) / [`authorizeItemMutation`](../internal/apiproxy/proxy.go#L607)<br>3. [`injectProxySidecar`](../internal/manifest/deployment.go#L51)<br>4. [`InjectMainProxyYAML`](../internal/manifest/inject.go#L36) | `tlsCertReloader`, header-copy helpers |
| **C. Zero-Trust Operator** | ~15 min | 1. [`previewslice_types.go`](../api/v1alpha1/previewslice_types.go)<br>2. [`Reconcile`](../internal/operator/reconciler.go#L209)<br>3. [`findUnapprovedExtraResources`](../internal/operator/spec.go#L11)<br>4. [`loadOrGenerateTLSBundle`](../internal/operator/tls.go#L14)<br>5. [`reconcileDelete`](../internal/operator/delete.go#L23) | `zz_generated.deepcopy.go`, boilerplate gauges in `metrics.go` |
| **D. Security & Release Packaging** | ~10 min | 1. [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml) (5 CEL policies)<br>2. [`deploy/kustomization.yaml`](../deploy/kustomization.yaml)<br>3. [`charts/kube-apislice/values.yaml`](../charts/kube-apislice/values.yaml)<br>4. [`.github/workflows/release.yaml`](../.github/workflows/release.yaml) | `grafana-dashboard.json`, `packaging/` template details |

---

## 6. 4 Core Flows in Mermaid

### Flow 1: `apislice apply` (3 Execution Paths & Dual Audits)

```mermaid
flowchart LR
  IN["Source + apislice.yaml"] --> RES["config.ResolveSliceConfig<br/>(mode / GroupMap / TLS / proxy)"]
  RES -->|"group (go-ast)"| RW["rewrite.Rewrite + controller-gen"]
  RW --> DA["rewrite.DiffAudit"]
  DA --> BB["manifest.BuildBundle"]
  RES -->|"group (manifest-only)"| BB_MO["manifest.BuildBundle<br/>(rewriteLoadedArtifacts, keep webhook path)"]
  RES -->|"shard"| BB_SH["manifest.BuildBundle<br/>(0 CRDs + apiproxy sidecar)"]
  BB --> GR["guardrail.ValidateBundle"]
  BB_MO --> GR
  BB_SH --> GR
  GR -->|"go-ast / manifest-only"| RA["rewrite.ResidualAuditWithOptions"]
  GR -->|"shard"| AP["kube.Apply (ordered apply + prune)"]
  RA --> AP
```

### Flow 2: `apislice delete` (2-Phase / 7-Stage Teardown & `DeleteStalled`)

```mermaid
stateDiagram-v2
  [*] --> Phase1_DeleteCRs: "1. DELETE owned CRs (shard filters preview-id)"
  Phase1_DeleteCRs --> Phase2_WaitDrain: "2. Wait for 0 CRs & 0 runtime NSs"
  Phase2_WaitDrain --> DeleteStalled: "Timeout (conversion backend kept alive)"
  DeleteStalled --> Phase2_WaitDrain: "Operator auto-requeue / GC retry"
  Phase2_WaitDrain --> DeleteWebhooks: "3. Delete Validating / Mutating Webhooks"
  DeleteWebhooks --> DeleteWorkload: "4. Deployment / Service / Secret / RBAC / SA"
  DeleteWorkload --> DeleteCRDs: "5. Delete CRDs (group mode only)"
  DeleteCRDs --> DeleteNamespaces: "6. Delete Tenant NSs + System NS"
  DeleteNamespaces --> DeleteParent: "7. Delete ApplySet parent PreviewRecord"
  DeleteParent --> [*]
```

### Flow 3: Zero-Trust `PreviewSlice` Operator Reconcile

```mermaid
sequenceDiagram
  participant CI as "CI (apislice-ci-submitter)"
  participant API as "Kubernetes API Server"
  participant OP as "apislice-operator"
  participant GR as "guardrail + TLS"
  participant SL as "as-{id}-* slice"

  CI->>API: "Submit BundleConfigMap (gzip) + PreviewSlice CR"
  Note over CI,API: "Role scoped to previewslices & configmaps only"
  API-->>OP: "Watch event (also watches BundleConfigMap)"
  OP->>OP: "Check name == spec.previewID & quotaMu slot"
  OP->>OP: "Check AllowedProxyImages / AllowedExtraResources"
  OP->>GR: "Mint/rotate dual-CA TLS (or ClusterIssuer)"
  OP->>GR: "Re-run guardrail.ValidateBundle in-cluster"
  OP->>SL: "kube.Apply, Wait Ready, emit Events"
  OP->>API: "Update PreviewSlice.status (phase / certExpiresAt)"
```

### Flow 4: `apislice apiproxy` Native Sidecar

```mermaid
flowchart LR
  CTRL["Unmodified Controller Pod<br/>(manager container)"] -->|"HTTPS 127.0.0.1:16443<br/>localhost TLS"| PX["apislice apiproxy<br/>(native sidecar)"]
  PX -->|"list/watch: inject labelSelector<br/>single-item: fail-closed 404<br/>NS create: as-{id}- prefix"| APIS["Kubernetes API Server"]
```

---

## 7. Full Repository & 15 `internal/` Package Map (with Line Counts)

### Entrypoints & CRD Types

| Path | Approx Lines | Responsibility |
| --- | --- | --- |
| [`api/v1alpha1/previewslice_types.go`](../api/v1alpha1/previewslice_types.go) | ~182 | `PreviewSlice` CRD `Spec`/`Status` (`previewID`/`mode`/`baseGroup` CEL immutability, per-CRD `group`, `readOnly`) |
| [`api/v1alpha1/groupversion_info.go`](../api/v1alpha1/groupversion_info.go) | — | GVK registration for `platform.apislice.sh05.dev/v1alpha1` |
| [`cmd/apislice/main.go`](../cmd/apislice/main.go) | ~551 | CLI router, `usage()`, shared `registerSliceFlags`, and `prepareSlice` ([`L169`](../cmd/apislice/main.go#L169)) |
| [`cmd/apislice/cmd_lifecycle.go`](../cmd/apislice/cmd_lifecycle.go) | ~456 | `render` / `diff` / `apply` / `wait` / `delete` (`--emit-cr`, `--from-previewslice`, `PreviewSlice` delegation) |
| [`cmd/apislice/cmd_ops.go`](../cmd/apislice/cmd_ops.go) | ~660 | `status` / `list` / `gc` / `extend` / `logs` / `doctor` / `init` / `version` |
| [`cmd/apislice/cmd_proxy.go`](../cmd/apislice/cmd_proxy.go) | ~107 | `apiproxy` / `inject-proxy` |
| [`cmd/apislice/cmd_transform.go`](../cmd/apislice/cmd_transform.go) | ~130 | `transform-cr` (offline multi-document CR YAML rewriting for `group`/`shard` & namespace prefix/map) |
| [`cmd/apislice/completion.go`](../cmd/apislice/completion.go) | — | `completion` (`bash`, `zsh`, `fish`) |
| [`cmd/apislice-operator/main.go`](../cmd/apislice-operator/main.go) | ~136 | Operator bootstrap (`--allowed-extra-resources`, `--allowed-proxy-images`, `--max-active-slices`, `--leader-elect`) |
| [`cmd/staging-policy-controller/main.go`](../cmd/staging-policy-controller/main.go) | — | Shared staging demo controller (`Service` → `NetworkPolicy`) |

### All 15 `internal/` Packages

| # | Package | Key Files (Approx Lines) | Responsibility |
| --- | --- | --- | --- |
| 1 | `config` | [`target.go`](../internal/config/target.go) (~1244), [`mode.go`](../internal/config/mode.go) (~176), [`resolved.go`](../internal/config/resolved.go) (~188) | `apislice.yaml` loading/validation, `GroupMap`, `RewriteStrategy`, `--mode=auto` detection, canonical `ResolvedSliceConfig` |
| 2 | `rewrite` | [`rewrite.go`](../internal/rewrite/rewrite.go) (~631), [`audit.go`](../internal/rewrite/audit.go) (~531), [`fuzz_test.go`](../internal/rewrite/fuzz_test.go) | Go AST + kubebuilder marker + Kustomize YAML rewriting, `DiffAudit`, and `ResidualAuditWithOptions` |
| 3 | `certs` | [`tls.go`](../internal/certs/tls.go) | ECDSA P-256 webhook/localhost TLS generation, expiry checks, and CA bundle merging |
| 4 | `applyset` | [`applyset.go`](../internal/applyset/applyset.go) | KEP-3659 ApplySet ID hashing, parent annotations, and member removal diff |
| 5 | `manifest` | [`bundle.go`](../internal/manifest/bundle.go) (~757), [`deployment.go`](../internal/manifest/deployment.go) (~613), [`inject.go`](../internal/manifest/inject.go) (~256), [`rewrite_objects.go`](../internal/manifest/rewrite_objects.go) (~130), [`transform_cr.go`](../internal/manifest/transform_cr.go) (~121), [`kustomize.go`](../internal/manifest/kustomize.go), [`webhooks.go`](../internal/manifest/webhooks.go), [`artifacts.go`](../internal/manifest/artifacts.go), [`main_bundle.go`](../internal/manifest/main_bundle.go), [`previewslice.go`](../internal/manifest/previewslice.go) | `Bundle` assembly, Kustomize execution, `manifest-only` object rewriting, `transform-cr`, PSA-restricted Deployment normalization + `apiproxy` injection, webhooks, gzipped `BundleConfigMap`, and `inject-proxy` |
| 6 | `guardrail` | [`validate.go`](../internal/guardrail/validate.go) (~1124) | Shared static validator (always-forbidden groups, `secrets` strictly forbidden, read-only RBAC allowlist, webhook `url` denial, conversion limits, shard invariants, PSA restricted) |
| 7 | `apiproxy` | [`proxy.go`](../internal/apiproxy/proxy.go) (~923) | Loopback HTTPS reverse proxy (multi-group CSV `list/watch` selector injection, single-item fail-closed 404, namespace prefix rewriting, cert reload) |
| 8 | `build` | [`image.go`](../internal/build/image.go) | Docker arch detection, static Linux cross-build, `docker build`, `kind load` |
| 9 | `state` | [`record.go`](../internal/state/record.go) | `PreviewRecord` ConfigMap persistence, `CRDRecord` (`Group` / `TargetGroup`), `VerificationScope`, `StallDiagnostics` |
| 10 | `kube` | [`apply.go`](../internal/kube/apply.go) (~657), [`delete.go`](../internal/kube/delete.go) (~603), [`gc.go`](../internal/kube/gc.go) (~386), [`client.go`](../internal/kube/client.go), [`ops.go`](../internal/kube/ops.go) | Explicit kubeconfig clients, ordered Apply & safe prune, 2-phase / 7-stage Delete, GC & Prometheus metrics |
| 11 | `operator` | [`reconciler.go`](../internal/operator/reconciler.go) (~745), [`spec.go`](../internal/operator/spec.go) (~147), [`tls.go`](../internal/operator/tls.go) (~70), [`delete.go`](../internal/operator/delete.go) (~106), [`metrics.go`](../internal/operator/metrics.go) | `PreviewSliceReconciler`, `quotaMu` admission, access-level RBAC check, dual-CA rotation, `appliedDigest` skip, `DeleteStalled` requeue |
| 12 | `doctor` | [`doctor.go`](../internal/doctor/doctor.go) | `apislice doctor` preflight checks (contract, tools, 5 VAPs, operator, `ClusterIssuer`, skips `controller-gen` requirement in `manifest-only`) |
| 13 | `initcfg` | [`init.go`](../internal/initcfg/init.go) | `apislice init` scaffolding for multi-group `apislice.yaml` from existing Kubebuilder / Operator SDK repos |
| 14 | `report` | [`markdown.go`](../internal/report/markdown.go), [`manifests_test.go`](../internal/report/manifests_test.go) | Markdown reporters (`status`/`diff`/`list`/`gc`) and manifest/workflow/bilingual docs link drift tests |
| 15 | `version` | [`version.go`](../internal/version/version.go) | Build metadata (`Version`, `Commit`, `Date`, `GoVersion`) |

### Deployment, Packaging & E2E Assets

| Path | Role |
| --- | --- |
| [`deploy/base/`](../deploy/base/) | `Namespace/apislice-system`, `SA/apislice-platform`, 5 platform VAPs ([`vaps.yaml`](../deploy/base/vaps.yaml), ~245 lines) |
| [`deploy/kustomization.yaml`](../deploy/kustomization.yaml) | Combined production stack (`base` + `platform` + `operator`; zero duplicates, zero demo resources) |
| [`deploy/operator/`](../deploy/operator/) | `PreviewSlice` CRD, Operator Deployment, low-privilege `ci-submitter-rbac.yaml`, `Dockerfile.operator` |
| [`deploy/platform/`](../deploy/platform/) | GC CronJob (`gc-cronjob.yaml`) and `Dockerfile.apislice` |
| [`deploy/staging/`](../deploy/staging/) | Demo/E2E shared staging assets (excluded from production stack) |
| [`deploy/monitoring/grafana-dashboard.json`](../deploy/monitoring/grafana-dashboard.json) | Ready-to-import Grafana dashboard |
| [`charts/kube-apislice/`](../charts/kube-apislice/) | Production Helm Chart (`values.yaml`, `values.schema.json`, `crds/`, `templates/`) |
| [`examples/app-operator/`](../examples/app-operator/) | Multi-CRD, 2-webhook, Kustomize overlay test target |
| [`examples/vanilla-operator/`](../examples/vanilla-operator/) | Unmodified Kubebuilder-style Operator (`group` & `shard` proofs) |
| [`e2e/e2e_test.go`](../e2e/e2e_test.go) | Isolated `kind` E2E suite Proofs #1–#12 (paired with `e2e/fixtures/pr-*.patch` & `injectable-operator`) |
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

## 8. 8-Point Pre-`v0.1.0` Self-Review Checklist

Focus your final pass on these 8 high-leverage spots:

1. **API Contract & Immutability**: Verify CEL `self == oldSelf` on `previewID`/`mode`/`baseGroup` in [`previewslice_types.go`](../api/v1alpha1/previewslice_types.go) and schema sync with [`schemas/apislice.schema.json`](../schemas/apislice.schema.json) and `charts/kube-apislice/crds/`.
2. **Rewrite, Multi-Group & Dual Audits**: Confirm suffix-overlap safety in [`replaceMultiAvoidingTargets`](../internal/rewrite/rewrite.go#L537) / [`replaceGroupForm`](../internal/manifest/rewrite_objects.go#L94) and zero bypasses across [`DiffAudit`](../internal/rewrite/audit.go#L68) and [`ResidualAuditWithOptions`](../internal/rewrite/audit.go#L203) (all non-path lines audited even when `PreserveWebhookPaths` is true).
3. **Read-Only RBAC & `secrets` Always Forbidden**: Verify [`validateRBAC`](../internal/guardrail/validate.go#L822) and [`findUnapprovedExtraResources`](../internal/operator/spec.go#L11) keep `secrets` / `secrets/*` and always-forbidden groups blocked even with `readOnly: true`, and reject writes under `:readonly` approval.
4. **5 Platform VAPs & Self-Evaluation Exemption**: Check CEL rules and `failurePolicy: Fail` in [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml) alongside RBAC protection notes in [`docs/threat-model.md`](threat-model.md).
5. **Operator Zero-Trust Boundary**: Review `quotaMu`, `AllowedProxyImages`, dual-CA rotation, and skipping fallback delete when never applied across [`Reconcile`](../internal/operator/reconciler.go#L209), [`loadOrGenerateTLSBundle`](../internal/operator/tls.go#L14), and [`reconcileDelete`](../internal/operator/delete.go#L23).
6. **`apiproxy` Fail-Closed Isolation**: Check 404 isolation, gzip size caps, and namespace prefix rewriting across [`handleItemGet`](../internal/apiproxy/proxy.go#L535), [`authorizeItemMutation`](../internal/apiproxy/proxy.go#L607), and [`rewriteNamespaceCreate`](../internal/apiproxy/proxy.go#L424).
7. **7-Stage Teardown & `DeleteStalled`**: Confirm [`Delete`](../internal/kube/delete.go#L87) preserves webhooks/workloads/CRDs until CRs and runtime namespaces reach 0, and never deletes shared CRDs in `shard` mode.
8. **Helm / Kustomize Production Defaults & Release SLSA**: Check [`charts/kube-apislice/values.yaml`](../charts/kube-apislice/values.yaml) and [`deploy/kustomization.yaml`](../deploy/kustomization.yaml) contain zero demo resources or excessive privileges, and inspect [`.github/workflows/release.yaml`](../.github/workflows/release.yaml) (prerelease guard, Trivy gate, multi-arch GHCR, `actions/attest@v4`).

Related guides: [5-Min Onboarding](onboarding.md) / [Threat Model (T1–T13)](threat-model.md) / [Security Policy](../SECURITY.md) / [Contributing](../CONTRIBUTING.md)
