# `kube-apislice` Threat Model

> **日本語サマリー**: 本ドキュメントは、`kube-apislice` を共有マルチテナント Kubernetes ステージングクラスタ上で運用する際の **Trust Boundaries（信頼境界）**・**12 個の具体的な攻撃シナリオと多層防御マッピング**（guardrail / 5 種 VAP / zero-trust `apislice-operator` / 監査）・**テスト / E2E 証跡**、および **Non-Goals（対象外リスク）と本番緩和策** を整理したエンタープライズ向け脅威モデルです。

---

## 1. Scope & Assumptions

`kube-apislice` enables **trusted internal engineering teams** to run concurrent PR previews for Kubernetes Controller / Operator changes on a shared multi-tenant staging cluster using isolated API groups (`<id>.<baseGroup>`) or shared-CRD label sharding (`apislice.sh05.dev/preview-id`).

- **In scope**: Preventing accidental or tampered slice manifests, misconfigured webhooks, RBAC escalation, cross-slice namespace/workload interference, routing label spoofing, and accidental deletion of `main` or cluster-level resources.
- **Out of scope**: Sandboxing **untrusted or hostile code** (e.g., public fork PRs executing arbitrary container binaries inside the shared cluster). See [Section 4: Explicit Non-Goals](#4-explicit-non-goals--residual-risks).

---

## 2. Trust Boundaries & Actors

```mermaid
flowchart TB
  subgraph CI["Untrusted-for-Cluster-Admin CI Boundary"]
    Sub["apislice-ci-submitter SA<br/>(apislice-system Role only:<br/>previewslices, configmaps)"]
  end

  subgraph Platform["Platform Control Plane (apislice-system)"]
    Op["apislice-operator / apislice CLI<br/>SA: apislice-platform<br/>(Zero-trust guardrail re-validation)"]
    GC["apislice-gc CronJob<br/>SA: apislice-platform"]
    VAP["5 Platform ValidatingAdmissionPolicies<br/>(failurePolicy: Fail)"]
  end

  subgraph SliceA["Slice PR-A Boundary (as-pr-a-*)"]
    CtrlA["Controller Pod<br/>SA: as-pr-a-system:<op>"]
    NsA["as-pr-a-system<br/>as-pr-a-team-*<br/>as-pr-a-rt-*"]
  end

  subgraph Main["Shared main & Staging Boundary"]
    MainNS["app-system / team-alpha / team-beta<br/>staging-system / base CRDs"]
  end

  Sub -->|"PreviewSlice CR + BundleConfigMap<br/>(no TLS Secrets)"| Op
  Op -->|"Re-validates + ApplySet"| SliceA
  GC -->|"Ordered teardown"| SliceA
  Op -.->|"Enforced by"| VAP
  GC -.->|"Enforced by"| VAP
  CtrlA -.->|"Enforced by"| VAP
  CtrlA -->|"Fenced mutations"| NsA
  CtrlA x--x|"Blocked cross-slice"| Main
```

| Actor / Identity | Scope & Privileges | Key Restriction |
| --- | --- | --- |
| `system:serviceaccount:apislice-system:apislice-ci-submitter` | Namespace-scoped `Role` in `apislice-system` for `previewslices` and `configmaps` only | Cannot create Namespaces, CRDs, ClusterRoles, Secrets, or Webhooks directly |
| `system:serviceaccount:apislice-system:apislice-platform` (`apislice-operator` & `apislice-gc`) | Platform lifecycle controller / GC account | **DELETE** gated by `apislice-platform-gc-guard` VAP; runs non-root, `readOnlyRootFilesystem`, `drop: ["ALL"]`; re-runs `guardrail.ValidateBundle` before applying any CR |
| `system:serviceaccount:as-<id>-system:*` (Slice Controller) | Slice-scoped `ClusterRole` + `ClusterRoleBinding` | RBAC strictly allowlisted by guardrail; Namespace & workload mutations fenced to `as-<id>-*` by platform VAPs |
| `cluster-admin` (`system:masters`) | Full cluster administration | Installs platform namespaces, 5 VAPs, `apislice-operator`, and `main` operator |

---

## 3. Attack Scenarios & Defense-in-Depth Matrix

| # | Threat / Attack Scenario | Primary Enforcement Layer(s) | Secondary / Detective Controls | Automated Test / E2E Proof |
| --- | --- | --- | --- | --- |
| **T1** | **RBAC escalation (`secrets`, `*`, `pods/exec`, `serviceaccounts/token`, `apiregistration.k8s.io`, `apiextensions.k8s.io`, `admissionregistration.k8s.io`, `rbac.authorization.k8s.io`, `certificates.k8s.io`, etc.)** via tampered manifest or `extraAllowedResources` | `internal/guardrail/validate.go` (`forbiddenRBACGroups`, `isForbiddenResource`, `ClusterRoleBinding.RoleRef` exact check) + operator `--allowed-extra-resources` platform gate (default empty = none allowed) | Zero-trust `apislice-operator` re-runs `ValidateBundle` before creating any object; increments `apislice_operator_guardrail_rejections_total` | `TestValidateBundleRejections`, `TestReconcileTamperedClusterRoleRejected`, E2E Proof #8 (`pr-evil`) |
| **T2** | **`baseGroup` CRD / RBAC hijacking** (group-mode PR attempts to register CRDs or mutate RBAC/webhooks targeting `main`'s API group) | `rewrite.DiffAudit` + `rewrite.ResidualAudit` + `guardrail.ValidateBundle` (`crd.Spec.Group != baseGroup`, `rules` forbid `baseGroup`) | `apislice-platform-gc-guard` VAP blocks deletion of `main` CRDs | `TestValidateBundleRejections`, E2E Proof #1 & #4 (`assertCRDUnchanged`) |
| **T3** | **Conversion webhook SSRF / cross-namespace hijack** (external URL or `clientConfig.service.namespace` outside `as-<id>-system`) | `guardrail.validateCRDConversion` (forbids `clientConfig.url`, pins `service.namespace == as-<id>-system`, pins `service.name`, requires `ConversionReviewVersions: ["v1"]`) | TLS leaf certificate restricted to `<svc>.as-<id>-system.svc(.cluster.local)` | `TestValidateBundleRejections`, `TestBuildBundleConversionWebhook`, E2E Proof #6 |
| **T4** | **Admission webhook DoS or cluster-wide interception** (`failurePolicy: Ignore`, huge `timeoutSeconds`, wildcard `apiGroups`, missing `namespaceSelector` / shard `objectSelector`) | `guardrail.validateWebhookCommon` (forces `Fail`, `timeoutSeconds` in `[1,10]`, `sideEffects: None`, `matchPolicy: Exact`, `namespaceSelector`, shard `objectSelector`) | `manifest.hardenValidatingWebhook` / `hardenMutatingWebhook` overwrite unsafe defaults | `TestValidateBundleRejections`, E2E Proof #2 & #5 |
| **T5** | **Routing label spoofing** (tenant or compromised controller attaches/alters `apislice.sh05.dev/preview-id` on `main` or another slice's namespace) | VAP **`apislice-routing-label-guard`** (`failurePolicy: Fail`; only platform SA or matching `as-<id>-system:*` SA creating its own runtime NS with `created-by=preview-controller`) | Admission denial logged by Kubernetes audit log | E2E Proof #1 (`verifyRoutingLabelVAP`) & `verifyControllerFencingVAPs` |
| **T6** | **Cross-slice Namespace creation, modification, or deletion (including hyphen-prefix collisions like `as-pr-1-` vs `as-pr-1-foo-system`)** | VAP **`apislice-namespace-fencing`** (`failurePolicy: Fail`; enforces prefix match, excludes `-system`, requires both `created-by=preview-controller` AND exact `preview-id == variables.previewID` on UPDATE/DELETE) | `internal/kube/delete.go` verifies `preview-id` and `applyset.kubernetes.io/part-of` labels before deleting | E2E Proof #1 (`verifyControllerFencingVAPs`) |
| **T7** | **Cross-slice workload mutation or self-Deployment escalation** (`as-pr-a-system:*` tries to mutate resources in `team-alpha`, `as-pr-a-foo-*`, or its own `Deployment` in `as-pr-a-system`) | VAP **`apislice-workload-fencing`** (`failurePolicy: Fail`; covers all `Namespaced` resources `*/*`, requires exact `namespaceObject.metadata.labels['apislice.sh05.dev/preview-id'] == variables.previewID`, blocks mutations inside `saNS` except `events` & `leases`) | Shared staging `staging-deployment-policy` VAP enforces Pod security posture | E2E Proof #1 & Proof #8 (self-Deployment & prefix-collision denial) |
| **T8** | **Accidental or compromised GC / Operator deletion of `main` or shared cluster resources** | VAP **`apislice-platform-gc-guard`** (`failurePolicy: Fail`; covers `namespaces`, `CRDs`, webhooks, `ClusterRoles`, `ClusterRoleBindings`, `deployments`, `services`, `secrets`, `serviceaccounts`, `networkpolicies`) | `kube.Delete` validates `rec` consistency (`previewID`, `systemNamespace`, `targetGroup`) and verifies ApplySet labels in Stages 1, 3, 4, 5, 6 | E2E Proof #1 (`verifyPlatformGCGuardVAP`), Proof #4, Proof #6, Proof #7 |
| **T9** | **TLS key leakage or `cert-manager` DNS / CA injection spoofing** (CI submits static TLS Secret, wildcard `dnsNames`, foreign-namespace `dnsNames`, or mismatched `cert-manager.io/inject-ca-from`) | `PreviewSlice` mode never accepts TLS Secrets from CI; `guardrail.validateTLS` locks `Certificate` namespace, name, labels, `spec.secretName`, exact 2-entry `dnsNames`, `issuerRef.kind` (`ClusterIssuer` only), and exact `cert-manager.io/inject-ca-from` annotation | Self-signed mode auto-sizes TTL (`--cert-ttl`), uses dual-CA overlap rotation (`MergeCABundles`), and truncates CN <= 64 bytes | `TestBuildBundleCertManagerMode`, `TestValidateBundleCertManagerMode`, `TestReconcileCertManagerMode`, E2E Proof #8 |
| **T10** | **Supply-chain / CI bundle tampering** (compromised binary, remote `curl \| bash`, vulnerable dependency, or tampered `BundleConfigMap`) | Release pipeline signs/attests artifacts via `actions/attest@v4` + `checksums.txt` + pre-push Trivy image scan; CI uses `permissions: {}` + checksum-verified `kustomize`; Renovate pins `minimumReleaseAge: "3 days"` with immediate `osvVulnerabilityAlerts`; `govulncheck`, CodeQL, Trivy, OpenSSF Scorecard run continuously | Operator re-validates every `BundleConfigMap` (gzip `binaryData` capped at 8 MiB decompressed) against guardrails before apply | `TestOSSSecurityAndRenovateConfigs`, `TestOperatorManifests`, E2E Proof #8 |
| **T11** | **Malicious Deployment / Pod escape via tampered `BundleConfigMap` or `Bundle`** (`hostNetwork`, `hostPID`, `hostIPC`, `shareProcessNamespace`, `initContainers`, `ephemeralContainers`, `hostPath`, arbitrary `Secret` or `Projected` Secret mount, `privileged`, missing `capabilities.drop: ["ALL"]`, or sidecar container injection) | `internal/guardrail/validate.go` (`validateWorkloadResources` enforces Pod Security Admission `restricted` posture plus single-container, exact SA/Service/Deployment name & ApplySet labels, and TLS-only `Secret` / no `Projected` Secret volume rule) + `internal/manifest/bundle.go` (`capabilities.drop: ["ALL"]`) | `apislice-operator` re-runs `ValidateBundle` before creating any object, increments `apislice_operator_guardrail_rejections_total`, and emits `Warning GuardrailRejected` (`events.k8s.io/v1`) | `TestValidateBundleWorkloadRejections`, `TestReconcileTamperedDeploymentRejected`, E2E Proof #8 (`pr-evil`) |
| **T12** | **Confused-deputy state tampering via `PreviewRecord` ConfigMaps (`apislice-*`)** (CI submitter creates/modifies `apislice-<id>` to steer `kube.Delete` or `apislice-gc` at `main` CRs or `kube-system` workloads) | VAP **`apislice-state-guard`** (`failurePolicy: Fail`; forbids non-admin writes/deletes on `apislice-*` ConfigMaps in `apislice-system`, allowing only `apislice-bundle-*`) + `kube.Delete` ownership & `systemNamespace`/`targetGroup` invariant checks | `PreviewSlice` enforces `metadata.name == spec.previewID` and CEL immutability on `previewID` / `mode` / `baseGroup` | `TestDeleteRejectsTamperedRecord`, E2E Proof #8 (`apislice-state-guard` denial) |
| **T13** | **API-proxy sidecar spoofing / cross-shard leakage / unhardened initContainer** (tampered Deployment injects arbitrary initContainer, exposes proxy outside loopback, or bypasses `labelSelector` isolation) | `guardrail.ValidateBundle` forbids all `initContainers` unless `APIProxyEnabled` is true, and then requires strictly 1 native sidecar named `apislice-apiproxy` (`restartPolicy: Always`, `args[0]=="apiproxy"`, full PSA `restricted` `SecurityContext`, slice-owned `apislice-apiproxy-tls` Secret and `apislice-proxy-ca` ConfigMap); `apiproxy` binds strictly to `127.0.0.1:<port>`, injects `labelSelector` on LIST/WATCH, returns `404 NotFound` on cross-shard item `GET`, and preserves caller Bearer tokens | Platform VAPs (`apislice-namespace-fencing`, `apislice-workload-fencing`, `apislice-routing-label-guard`) remain the authoritative admission enforcement boundary even if the controller pod were compromised | `TestShardListWatchAndDiscovery`, `TestSingleItemGetIsolation`, `TestBuildBundleAPIProxySidecarAndInjectMain`, `TestValidateBundleWorkloadRejections`, E2E Proof #10 |

---

## 4. Explicit Non-Goals & Residual Risks

`kube-apislice` is **not** a hard multi-tenant security sandbox for untrusted code. Treat the following as explicit non-goals:

1. **Untrusted / fork PR code execution**: A PR container running inside `as-<id>-system` could attempt container breakouts, apiserver DoS, or exfiltration of resources visible to its allowlisted `ClusterRole`. Never trigger preview slices automatically on untrusted external fork PRs.
2. **Confidentiality of non-secret cluster metadata**: Kubernetes API group isolation prevents reconciliation conflicts and restricts write access, but is not a replacement for full virtual or physical cluster isolation when metadata confidentiality between teams is required.
3. **Shared components watching fixed original GVKs**: Any shared controller that strictly watches `baseGroup` will not observe PR CRs under `<id>.<baseGroup>` (explicitly reported in `VerificationScope.outOfScope`).
4. **In-cluster `apislice-platform` compromise**: Because `apislice-platform` must manage slice `ClusterRole`/`CRD`/`Webhook` lifecycles, a full compromise of the `apislice-operator` pod itself is high impact (mitigated by `apislice-platform-gc-guard` for DELETE protection, minimal container image, non-root `65532`, `readOnlyRootFilesystem`, `drop: ["ALL"]`, `allowPrivilegeEscalation: false`, and strict CI separation).

### Recommended Production Mitigations

- Trigger PR preview workflows only on **trusted internal branches** (require maintainer approval for forks).
- Enforce **Pod Security Admission (`restricted`)** and **default-deny `NetworkPolicy`** on `as-<id>-*` namespaces (supported directly via `--enforce-psa-restricted` and `--network-policy` / `apislice.yaml` `security` / `PreviewSlice.spec`).
- Bound concurrent preview capacity with **`--max-active-slices`** (Helm `operator.maxActiveSlices`) and enable Helm `operator.networkPolicy.enabled=true` + `operator.podDisruptionBudget.enabled=true`.
- Enable **`--cert-issuer`** with short-lived `cert-manager` issuers (`Issuer`/`ClusterIssuer`) for centrally audited TLS rotation.
- Configure **`apislice-gc`** (`--ttl`, `--stalled-ttl`, `--webhook-url`, `--metrics-file`) and alert on `apislice_operator_guardrail_rejections_total` spikes and expiring `apislice_operator_cert_expiry_timestamp_seconds`.
- For untrusted workloads or kernel-level isolation requirements, use **dedicated ephemeral clusters** (or vCluster with strict host isolation).
