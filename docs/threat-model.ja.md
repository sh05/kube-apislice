# `kube-apislice` 脅威モデル

[English](threat-model.md) | 日本語

本ドキュメントは、`kube-apislice` を共有マルチテナント Kubernetes ステージングクラスタ上で運用する際の **信頼境界（Trust Boundaries）**、**13 個の具体的な攻撃シナリオ** と多層防御マッピング（guardrail / 5 種 VAP / ゼロトラスト `apislice-operator` / 二重監査）、自動テスト・E2E 証跡、および **明示的な非対象リスク（Non-Goals）と本番緩和策** を整理した脅威モデルです。

---

## 1. スコープと前提

`kube-apislice` は、**信頼できる社内エンジニアリングチーム** が共有マルチテナントステージングクラスタ上で Kubernetes Controller / Operator の PR プレビューを、隔離された API Group（`<id>.<baseGroup>`）または共有 CRD 上のラベル sharding（`apislice.sh05.dev/preview-id`）を用いて並行実行するための仕組みです。

- **スコープ内**: 偶発的・改ざんされたスライスマニフェスト、Webhook 設定不備、RBAC 昇格、スライス間の Namespace / ワークロード / サブリソース干渉、ルーティングラベルなりすまし、未許可プロキシイメージ利用、および `main` やクラスタ共通リソースの誤削除防止。
- **スコープ外**: **信頼できない・悪意のあるコード**（例: 外部公開フォーク PR による共有クラスタ上での任意バイナリ実行）のサンドボックス化。[第 4 章: 明示的な非対象と残存リスク](#4-明示的な非対象と残存リスク) を参照してください。

---

## 2. 信頼境界とアクター

```mermaid
flowchart TB
  subgraph CI["CI 境界（クラスタ管理権限なし）"]
    Sub["apislice-ci-submitter SA<br/>（platform Namespace の Role のみ:<br/>previewslices, configmaps）"]
  end

  subgraph Platform["プラットフォーム Control Plane (apislice-system)"]
    Op["apislice-operator / apislice CLI<br/>SA: apislice-platform<br/>（ゼロトラスト guardrail 再検証）"]
    GC["apislice-gc CronJob<br/>SA: apislice-platform"]
    VAP["5 種のプラットフォーム ValidatingAdmissionPolicy<br/>（failurePolicy: Fail, deploy/base/vaps.yaml）"]
  end

  subgraph SliceA["スライス PR-A 境界 (as-pr-a-*)"]
    CtrlA["Controller Pod<br/>SA: as-pr-a-system:<op>"]
    NsA["as-pr-a-system<br/>as-pr-a-team-*<br/>as-pr-a-rt-*"]
  end

  subgraph Main["共有 main / Staging 境界"]
    MainNS["app-system / team-alpha / team-beta<br/>staging-system / base CRD"]
  end

  Sub -->|"PreviewSlice CR + BundleConfigMap<br/>（TLS Secret なし）"| Op
  Op -->|"再検証 + ApplySet"| SliceA
  GC -->|"順序付き撤去"| SliceA
  Op -.->|"強制"| VAP
  GC -.->|"強制"| VAP
  CtrlA -.->|"強制"| VAP
  CtrlA -->|"フェンシング内操作"| NsA
  CtrlA x--x|"スライス越境を拒否"| Main
```

| アクター / ID | スコープと権限 | 主な制限 |
| --- | --- | --- |
| `system:serviceaccount:apislice-system:apislice-ci-submitter` | プラットフォーム Namespace 内の `previewslices`・`configmaps` のみの Namespace スコープ `Role` | Namespace / CRD / ClusterRole / Secret / Webhook の直接作成不可。`apislice-*` の `PreviewRecord` ConfigMap は `apislice-state-guard` で保護 |
| `system:serviceaccount:apislice-system:apislice-platform`（`apislice-operator` および `apislice-gc`） | プラットフォームのライフサイクル Controller / GC 用アカウント | **DELETE** は `apislice-platform-gc-guard` VAP で制限。non-root、`readOnlyRootFilesystem`、`drop: ["ALL"]` で稼働。CR 適用前に `guardrail.ValidateBundle` と `--allowed-proxy-images` を再検証 |
| `system:serviceaccount:as-<id>-system:*`（スライス Controller） | スライス限定 `ClusterRole` + `ClusterRoleBinding` | RBAC は guardrail の厳格 allowlist に制限。Namespace およびワークロード（サブリソース `*/*` 含む）の変更は VAP で `as-<id>-*` に限定 |
| `cluster-admin`（`system:masters`） | クラスタ全体の管理権限 | プラットフォーム Namespace、5 種の VAP（`deploy/base/vaps.yaml`）、`apislice-operator`、`main` Operator を導入 |

---

## 3. 攻撃シナリオと多層防御マトリクス（T1〜T13）

| # | 脅威・攻撃シナリオ | 主な防御レイヤ | 副次防御・検知機構 | 自動テスト・E2E 証跡 |
| --- | --- | --- | --- | --- |
| **T1** | **RBAC 権限昇格**（改ざんマニフェストや `extraAllowedResources` による `secrets`、`*`、`pods/exec`、`serviceaccounts/token`、`apiregistration.k8s.io`、`apiextensions.k8s.io`、`admissionregistration.k8s.io`、`rbac.authorization.k8s.io`、`certificates.k8s.io` 等の要求） | `internal/guardrail/validate.go`（`alwaysForbiddenRBACGroups`、`readOnlyEligibleRBACGroups`、`isAlwaysForbiddenResource`、`isReadOnlyEligibleCoreResource`、`ClusterRoleBinding.RoleRef` の厳格一致）＋ Operator の `--allowed-extra-resources`（`<group>:<resource>[:readonly]`、デフォルト空＝全拒否。アクセスレベル検証により `:readonly` 承認で書込要求を拒否）。`readOnly: true`（`get`/`list`/`watch` 限定）は `storage.k8s.io`、`scheduling.k8s.io`、`node.k8s.io`、`apiextensions.k8s.io`、core `nodes`/`persistentvolumes` のみ許可し、**`secrets` / `secrets/*` および `alwaysForbiddenRBACGroups` は Read-Only でも絶対禁止**。 | ゼロトラスト `apislice-operator` がリソース作成前に `ValidateBundle` を再実行し、`apislice_operator_guardrail_rejections_total` を加算 | `TestValidateBundleRejections`、`TestValidateBundleReadOnlyRBACAllowlist`、`TestFindUnapprovedExtraResourcesAccessLevels`、`TestReconcileTamperedClusterRoleRejected`、E2E Proof #8（`pr-evil`）および Proof #12（`storageclasses` read-only） |
| **T2** | **`baseGroup` の CRD / RBAC 乗っ取り**（`group` モード PR が `main` の API Group の CRD 登録や RBAC / Webhook 変更を試みる） | `rewrite.DiffAudit` ＋ `rewrite.ResidualAudit`（`manifest-only` 時の `ResidualAuditWithOptions` は Webhook の `clientConfig.service.path` を保持しつつ、描画済み Webhook YAML 内のそれ以外の行を厳格に監査）＋ `guardrail.ValidateBundle`（`crd.Spec.Group != baseGroup`、`rules` で `GroupMap` 内の全元グループを禁止） | `apislice-platform-gc-guard` VAP が `main` CRD の削除を拒否 | `TestValidateBundleRejections`、`TestValidateBundleMultiGroup`、`TestResidualAuditWithOptionsRenderedOnlyAndPreserveWebhookPaths`、E2E Proof #1・#4（`assertCRDUnchanged`）・#12 |
| **T3** | **Conversion Webhook の SSRF / 他 Namespace 乗っ取り**（外部 URL 指定、または `as-<id>-system` 以外の `clientConfig.service.namespace`） | `guardrail.validateCRDConversion`（`clientConfig.url` 禁止、`service.namespace == as-<id>-system`・`service.name` 固定、`ConversionReviewVersions: ["v1"]` 必須） | TLS リーフ証明書を `<svc>.as-<id>-system.svc(.cluster.local)` に限定 | `TestValidateBundleRejections`、`TestBuildBundleConversionWebhook`、E2E Proof #6 |
| **T4** | **Admission Webhook DoS・クラスタ全体インターセプト**（`failurePolicy: Ignore`、巨大な `timeoutSeconds`、ワイルドカード `apiGroups`、`namespaceSelector` / `shard` `objectSelector` 欠落） | `guardrail.validateWebhookCommon`（`Fail`、`timeoutSeconds` `[1,10]`、`sideEffects: None`、`matchPolicy: Exact`、`namespaceSelector`、`shard` 時 `objectSelector` 強制） | `manifest.hardenValidatingWebhook` / `hardenMutatingWebhook` が安全でないデフォルト値を上書き | `TestValidateBundleRejections`、E2E Proof #2・#5 |
| **T5** | **ルーティングラベルなりすまし**（テナントまたは侵害された Controller が `main` や他スライスの Namespace に `apislice.sh05.dev/preview-id` を付与・変更） | VAP **`apislice-routing-label-guard`**（`failurePolicy: Fail`。プラットフォーム SA または自身のランタイム NS を `created-by=preview-controller` 付きで作成する `as-<id>-system:*` SA のみに限定） | Kubernetes 監査ログに拒否イベントを記録 | E2E Proof #1（`verifyRoutingLabelVAP`）および `verifyControllerFencingVAPs` |
| **T6** | **スライス越境 Namespace 操作（`as-pr-1-` vs `as-pr-1-foo-system` 等のハイフン接頭辞衝突含む）** | VAP **`apislice-namespace-fencing`**（`failurePolicy: Fail`。接頭辞一致・`-system` 除外・UPDATE/DELETE 時に `created-by=preview-controller` と `preview-id == variables.previewID` の完全一致を要求） | `internal/kube/delete.go` が削除前にラベル検証。`ensureNamespace` が既存他スライス NS の取り込みを拒否 | `TestEnsureNamespaceOwnershipAndPSACleanup`、E2E Proof #1（`verifyControllerFencingVAPs`） |
| **T7** | **スライス越境ワークロード／サブリソース改変、および自己 Deployment 改変**（`as-pr-a-system:*` が `team-alpha`、`as-pr-a-foo-*`、または `as-pr-a-system` の自身の `Deployment` を変更しようとする） | VAP **`apislice-workload-fencing`**（`failurePolicy: Fail`。全 `Namespaced` リソースおよびサブリソース `resources: ["*/*"]` を対象とし、`namespaceObject.metadata.labels['apislice.sh05.dev/preview-id'] == variables.previewID` を要求。`saNS` 内は `request.subResource == ''` の `events` と `coordination.k8s.io/leases` のみ許可） | 共有 staging `staging-deployment-policy` VAP が Pod セキュリティ姿勢を強制 | E2E Proof #1・Proof #8（自己 Deployment・サブリソース・接頭辞衝突の拒否検証） |
| **T8** | **GC / Operator による `main` や共有クラスタリソースの誤削除・侵害削除** | VAP **`apislice-platform-gc-guard`**（`failurePolicy: Fail`。`namespaces`、`services`、`secrets`、`serviceaccounts`、`configmaps`、`pods`、`persistentvolumes`、`nodes`、`deployments`、`statefulsets`、`daemonsets`、`replicasets`、`networkpolicies`、`ingresses`、`customresourcedefinitions`、`validatingwebhookconfigurations`、`mutatingwebhookconfigurations`、`clusterroles`、`clusterrolebindings`、`roles`、`rolebindings`、`cert-manager.io/certificates` を保護）。**Kubernetes VAP 自己評価免除に関する注記**: アップストリーム Kubernetes はロックアウト防止のため、`validatingadmissionpolicies` / `validatingadmissionpolicybindings` に対する VAP の自己評価（self-evaluation）を意図的にスキップします。そのため VAP 自体の削除保護は RBAC（`apislice-platform` に VAP 削除権限を持たせないこと）で担保します。 | `kube.Delete` が `rec` の整合性（`previewID`、`systemNamespace`、`targetGroup`）および ApplySet ラベルを Stage 1, 3, 4, 5, 6 で検証 | E2E Proof #1（`verifyPlatformGCGuardVAP` で ConfigMap / Deployment / CRD / Namespace / ValidatingWebhookConfiguration 拒否を検証）、Proof #4・#6・#7 |
| **T9** | **TLS 秘密鍵漏洩・`cert-manager` DNS / CA 注入なりすまし**（CI による静的 TLS Secret 提出、ワイルドカードや他 NS の `dnsNames`、`cert-manager.io/inject-ca-from` 不一致） | `PreviewSlice` モードは CI からの TLS Secret を一切受け付けない。`guardrail.validateTLS` が `Certificate` の Namespace・名前・ラベル・`spec.secretName`・2 件厳格一致の `dnsNames`・**`ClusterIssuer` 限定** の `issuerRef.kind`・`cert-manager.io/inject-ca-from` をロック | 自己署名モードは `--cert-ttl` 自動計算、Webhook / Proxy 共通のデュアル CA オーバーラップローテーション（`MergeCABundlesAt` で期限切れ CA を除去）、`APISliceWebhookCertExpiringSoon` アラートを実装 | `TestBuildBundleCertManagerMode`、`TestValidateBundleCertManagerMode`、`TestReconcileCertManagerMode`、E2E Proof #8 |
| **T10** | **サプライチェーン・CI バンドル改ざん**（バイナリ侵害、`curl \| bash`、脆弱な依存、`BundleConfigMap` 改ざん） | リリースパイプラインは `actions/attest@v4` + `checksums.txt` + push 前 Trivy イメージスキャン + プレリリースタグ保護を実施。CI は `permissions: {}`、`golangci-lint v2.15.0` 固定、checksum 検証付き `kustomize` を使用。Renovate は `minimumReleaseAge: "3 days"` ＋ `osvVulnerabilityAlerts` 即時 PR。`govulncheck` / CodeQL / Trivy / OpenSSF Scorecard を常時実行 | Operator が全 `BundleConfigMap`（gzip 展開後 8 MiB 上限）を適用前に guardrail で再検証 | `TestOSSSecurityAndRenovateConfigs`、`TestOperatorManifests`、E2E Proof #8 |
| **T11** | **改ざん `BundleConfigMap` / `Bundle` 経由の Pod エスケープ**（`hostNetwork`、`hostPID`、`hostIPC`、`shareProcessNamespace`、`initContainers`、`ephemeralContainers`、`hostPath`、`envFrom.secretRef`、`valueFrom.secretKeyRef`、`hostPort`、`nodeName`、`priorityClassName`、非許可 volume、`privileged`、`capabilities.drop: ["ALL"]` やコンテナ単位 `seccompProfile: RuntimeDefault` 欠落） | `internal/guardrail/validate.go`（`validateWorkloadResources`、`validateContainerHardening`、`validateContainerSecurityContext` で PSA `restricted` 姿勢＋ SA/Service/Deployment 名・ApplySet ラベルを強制）＋ `internal/manifest/deployment.go` | `apislice-operator` が適用前に `ValidateBundle` を再実行し、`apislice_operator_guardrail_rejections_total` を加算、`Warning GuardrailRejected` イベントを発行 | `TestValidateBundleWorkloadRejections`、`TestReconcileTamperedDeploymentRejected`、E2E Proof #8（`pr-evil`） |
| **T12** | **`PreviewRecord` ConfigMap（`apislice-*`）改ざんによる Confused-Deputy 攻撃**（CI submitter が `apislice-<id>` を細工して `kube.Delete` / `apislice-gc` に `main` CR や `kube-system` を消させる） | VAP **`apislice-state-guard`**（`failurePolicy: Fail`。プラットフォーム Namespace 内の `apislice-*` ConfigMap への非管理者操作を拒否し、`apislice-bundle-*` のみ許可）＋ `kube.Delete` の所有・`systemNamespace`/`targetGroup` 検証 | `PreviewSlice` は `metadata.name == spec.previewID` と `previewID` / `mode` / `baseGroup` の CEL 不変性を強制。`reconcileDelete` も `apislice-bundle-` 接頭辞と所有ラベルを検証してから削除 | `TestDeleteRejectsTamperedRecord`、E2E Proof #8（`apislice-state-guard` 拒否検証） |
| **T13** | **API プロキシサイドカーなりすまし・未許可プロキシイメージ・クロスシャード単体漏洩**（改ざん Deployment による任意 `initContainer` / `Command` 注入、未信頼 `spec.apiProxy.image` 指定、`as=Table`・gzip 応答・更新系 HTTP メソッド経由の他シャード漏洩、`labelSelector` バイパス） | `guardrail.ValidateBundle` は `APIProxyEnabled` 時以外は全 `initContainers` を禁止し、有効時は `apislice-apiproxy` ネイティブサイドカー 1 件のみ許可（`restartPolicy: Always`、`Command` 上書き禁止、`args[0]=="apiproxy"`、`--listen=127.0.0.1:<port>`、`--mode`、`automountServiceAccountToken: false`、有効な PEM CA + TLS Secret、PSA `restricted` 完全準拠）。`apislice-operator` は `--allowed-proxy-images`（Helm `operator.allowedProxyImages`）で未許可 `spec.apiProxy.image` を拒否。`apiproxy` は `GET`/`HEAD` を fail-closed 化し（`Accept-Encoding` 除去、`as=Table` 拒否、gzip 展開、不正 JSON/Table は 502）、`PUT`/`PATCH`/`DELETE`（サブリソース含む）前に pre-flight `GET` で所属を検証 | Controller Pod が侵害されても、プラットフォーム VAP（`apislice-namespace-fencing`、`apislice-workload-fencing`、`apislice-routing-label-guard`）が最終的な Admission 境界として機能 | `TestShardListWatchAndDiscovery`、`TestSingleItemSecurityHardening`、`TestNamespacePathRewriteAndGenerateName`、`TestReconcileRejectsUnapprovedProxyImageAndTargetGroupMismatch`、`TestAllowedProxyImagesAndResolveSliceConfig`、E2E Proof #10・#11 |

---

## 4. 明示的な非対象と残存リスク

`kube-apislice` は信頼できないコード向けの強固なマルチテナントセキュリティサンドボックスでは **ありません**。以下は明示的な非対象（Non-Goals）です。

1. **信頼できない／外部フォーク PR コードの実行**: `as-<id>-system` 内で動作する PR コンテナは、コンテナブレイクアウト、API Server DoS、許可済み `ClusterRole` から参照可能なリソースの窃取を試みる可能性があります。信頼できない外部フォーク PR でプレビュースライスを自動起動しないでください。
2. **秘密情報以外のクラスタメタデータの機密性**: API Group 分離は Reconcile 衝突の防止と書き込み権限の制限を行いますが、チーム間のメタデータ機密性が必須な環境では仮想／物理クラスタ分離の代替にはなりません。
3. **元の固定 GVK を監視する共有コンポーネント**: `baseGroup` を厳密に watch する共有 Controller からは `<id>.<baseGroup>` の PR CR は見えません（`VerificationScope.outOfScope` で明示）。
4. **Kubernetes の VAP 自己評価免除（self-evaluation exemption）**: アップストリーム Kubernetes は自己ロックアウト防止のため、`validatingadmissionpolicies` および `validatingadmissionpolicybindings`（ならびに自身を対象とする Webhook 設定）に対して VAP の評価を意図的にスキップします。そのため `apislice-platform-gc-guard` は VAP オブジェクト自体の削除を Admission Policy で阻止できず、5 種のプラットフォーム VAP の保護は RBAC（`apislice-platform` / `apislice-ci-submitter` に `validatingadmissionpolicies` の削除権限を付与しないこと）に依存します。
5. **クラスタ内 `apislice-platform` 侵害**: `apislice-platform` はスライスの `ClusterRole` / CRD / Webhook ライフサイクルを管理するため、`apislice-operator` Pod 自体の完全侵害は高影響です（`apislice-platform-gc-guard` による削除保護、最小 distroless イメージ、non-root `65532`、`readOnlyRootFilesystem`、`drop: ["ALL"]`、`allowPrivilegeEscalation: false`、厳格な CI 分離で緩和）。

### 推奨される本番緩和策

- PR プレビューワークフローは **信頼できる社内ブランチ** のみで起動する（フォーク PR はメンテナー承認を必須にする）。
- `as-<id>-*` Namespace に **Pod Security Admission（`restricted`）** と **デフォルト拒否 `NetworkPolicy`** を適用する（`--enforce-psa-restricted`、`--network-policy`、`apislice.yaml` の `security`、`PreviewSlice.spec` で直接指定可能）。
- 同時稼働数を **`--max-active-slices`**（Helm `operator.maxActiveSlices`）で制限し、CI 指定サイドカーイメージを **`--allowed-proxy-images`**（Helm `operator.allowedProxyImages`）で制限し、Helm `operator.networkPolicy.enabled=true` と `operator.podDisruptionBudget.enabled=true`（`minAvailable: 1` 時は `replicas >= 2`、単一レプリカでは `maxUnavailable`）を有効化する。
- **`--cert-issuer`** で短命な `cert-manager` **`ClusterIssuer`** を利用し、TLS ローテーションを一元監査する。
- **`apislice-gc`**（`--ttl`、`--stalled-ttl`、`--webhook-url`、`--metrics-file`）を構成し、`apislice_operator_guardrail_rejections_total` の急増および `apislice_operator_cert_expiry_timestamp_seconds` の期限接近をアラート監視する。
- 信頼できないワークロードやカーネルレベルの分離要件がある場合は、**専用の一時クラスタ**（または厳格なホスト分離付き vCluster）を利用する。
