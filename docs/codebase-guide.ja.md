# kube-apislice リポジトリの歩き方・コードの読み方

[English](codebase-guide.md) | 日本語

`v0.1.0` をタグ打ちする前に、外出先や GitHub Web / モバイルアプリから迷わずコード全体を読み進めるための実用ガイドです。すべての関数名・ファイルパスは、リポジトリ内の該当行への直リンク（`#L...`）になっています。

> **なぜ HTML / Actions Artifact ではなく Markdown？** GitHub の `blob/` 画面は `.html` を生ソース表示し、Actions Artifact は `.zip` ダウンロード展開が必要で外出先で読みにくいため、Mermaid 図・表・ソース直リンクがそのまま描画される Markdown を正本としています。

---

## 目次

1. [30 秒で掴む全体像と「最初に読み飛ばしていいファイル」](#1-30-秒で掴む全体像と最初に読み飛ばしていいファイル)
2. [具体例で追う `pr-123` の一生（`apislice apply --id pr-123`）](#2-具体例で追う-pr-123-の一生apislice-apply---id-pr-123)
3. [3 つの実行モード早見表（何が動き、何がスキップされるか）](#3-3-つの実行モード早見表何が動き何がスキップされるか)
4. [逆引き辞典：「あの処理はどこに書いてある？」（重要 10 問）](#4-逆引き辞典あの処理はどこに書いてある重要-10-問)
5. [目的別・時間別リーディングルート（読む関数／スキップする箇所）](#5-目的別時間別リーディングルート読む関数スキップする箇所)
6. [Mermaid 図で追う 4 つの主要フロー](#6-mermaid-図で追う-4-つの主要フロー)
7. [全リポジトリ・15 `internal/` パッケージ詳細マップ（行数目安付き）](#7-全リポジトリ15-internal-パッケージ詳細マップ行数目安付き)
8. [`v0.1.0` リリース前セルフレビューの 8 つの急所](#8-v010-リリース前セルフレビューの-8-つの急所)

---

## 1. 30 秒で掴む全体像と「最初に読み飛ばしていいファイル」

プラットフォーム／分散システムの視点で見ると、`kube-apislice` はたった **3 つの柱** で成り立っています。

1. **縦割りの一時環境（Vertical Slice）**: 共有クラスタを複製せず、API Group（`pr-123.<baseGroup>`）と接頭辞付き Namespace（`as-pr-123-*`）だけを切り出して差し込み、終わったら 7 段階で抜く。
2. **CLI と Operator で単一エンジンを共有**: [`cmd/apislice/`](../cmd/apislice/main.go)（17 サブコマンド）も [`cmd/apislice-operator/`](../cmd/apislice-operator/main.go) も、同じ `config` → `manifest` → `guardrail` → `kube` パイプラインを呼ぶ（検証ロジックの二重管理ゼロ）。
3. **2 段構えの安全境界**: 適用前の静的検証 [`guardrail.ValidateBundle`](../internal/guardrail/validate.go#L186) ＋ API Server 上の fail-closed な 5 種 VAP（[`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml)）。

> **最初に読み飛ばしていいファイル（初回レビューで開く必要なし）**
> - 自動生成コード: `api/v1alpha1/zz_generated.deepcopy.go`
> - 定型コード・整形ヘルパー: [`cmd/apislice/completion.go`](../cmd/apislice/completion.go)、[`internal/report/markdown.go`](../internal/report/markdown.go)、[`internal/version/version.go`](../internal/version/version.go)
> - テスト・フィクスチャ・サンプル: `*_test.go`、`e2e/fixtures/*`、[`examples/app-operator/`](../examples/app-operator/)、[`examples/vanilla-operator/`](../examples/vanilla-operator/)

---

## 2. 具体例で追う `pr-123` の一生（`apislice apply --id pr-123`）

まず、クラスタ上で **Before（`main`）→ After（`pr-123`）** がどう変わるかを頭に入れると、その後のコードが一気に読めるようになります。

| 対象 | Before（`main` 側） | After（`pr-123` の `group` モード） |
| --- | --- | --- |
| API Group | `workloads.example.io` | `pr-123.workloads.example.io` |
| CRD 名 | `appworkloads.workloads.example.io` | `appworkloads.pr-123.workloads.example.io` |
| Control Plane NS | `app-system` | `as-pr-123-system` |
| Tenant NS | `team-alpha` / `team-beta` | `as-pr-123-team-alpha` / `as-pr-123-team-beta` |
| 動的ランタイム NS | `payments-rt` | `as-pr-123-payments-rt` |
| 状態・ApplySet 親 | なし | `apislice-system/ConfigMap/apislice-pr-123` |
| Webhook 対象範囲 | 全対象（staging では `!preview-id`） | `namespaceSelector: apislice.sh05.dev/preview-id=pr-123` |

`apislice apply --id pr-123` を実行すると、オーケストレータである [`prepareSlice`](../cmd/apislice/main.go#L169) が **Step 1〜5** を順番に呼び出し、最後に Step 6 でクラスタへ反映します。

| Step | 起きること | 読むべき関数・行 |
| --- | --- | --- |
| **1. 設定とモード判定** | `apislice.yaml` を読み、`auto` なら API/CRD 差分有無から `group` か `shard` を決定し、`GroupMap` や TLS 設定を正規化 | [`LoadTargetConfig`](../internal/config/target.go#L735) → [`ResolveSliceConfig`](../internal/config/resolved.go#L59) → [`ResolveMode`](../internal/config/mode.go#L19) |
| **2. API Group 書き換え** | `go-ast` 戦略は Go AST・kubebuilder marker・Kustomize を書き換えて `controller-gen` を再実行。`manifest-only` 戦略は描画済み YAML オブジェクトだけを書き換える（Webhook path は保持） | [`Rewrite`](../internal/rewrite/rewrite.go#L51) または [`rewriteLoadedArtifacts`](../internal/manifest/rewrite_objects.go#L15) |
| **3. 二重監査** | `DiffAudit` で逆正規化 byte-for-byte 比較、`ResidualAuditWithOptions` で元 API Group の残留ゼロを独立検査 | [`DiffAudit`](../internal/rewrite/audit.go#L68)、[`ResidualAuditWithOptions`](../internal/rewrite/audit.go#L203) |
| **4. Bundle 合成** | ApplySet ラベル、TLS（自己署名 / `cert-manager`）、PSA `restricted` 硬直化、`NetworkPolicy`、必要なら `apiproxy` サイドカーを合成 | [`assembleBundle`](../internal/manifest/bundle.go#L197)、[`normalizeOperatorDeployment`](../internal/manifest/deployment.go#L316) |
| **5. 静的セキュリティ検証** | RBAC allowlist（`secrets`・常時禁止グループ・Read-Only 制約）、CRD、Webhook、Pod Security `restricted` を一括検査 | [`ValidateBundle`](../internal/guardrail/validate.go#L186)（Workload [`L275`](../internal/guardrail/validate.go#L275) / CRD [`L736`](../internal/guardrail/validate.go#L736) / RBAC [`L822`](../internal/guardrail/validate.go#L822) / Webhook [`L1047`](../internal/guardrail/validate.go#L1047)） |
| **6. 順序付き適用・撤去** | ApplySet 親 → NS → CRD → RBAC → Workload → Webhook の順で適用し、不要メンバーを安全に prune。削除時は CR・動的 NS が 0 件になるまで Webhook / Workload / CRD を維持 | [`Apply`](../internal/kube/apply.go#L35)、[`Delete`](../internal/kube/delete.go#L87) |

---

## 3. 3 つの実行モード早見表（何が動き、何がスキップされるか）

コードを読むとき「ここはどのモードで通るパスか？」を確認するための対応表です。

| 処理・特徴 | `group`（`go-ast`、デフォルト） | `group`（`manifest-only`） | `shard`（＋ `apiproxy`） |
| --- | --- | --- | --- |
| **主な用途** | CRD / スキーマ / Webhook 変更 PR | 外部マニフェスト Repo / 実行時 Group 注入 Operator | API / CRD 差分なしのロジック PR |
| **Go AST 書き換え / `controller-gen`** | 実行（[`Rewrite`](../internal/rewrite/rewrite.go#L51)） | **スキップ** | **スキップ** |
| **オブジェクト書き換え** | `controller-gen` 出力を使用 | 実行（[`rewriteLoadedArtifacts`](../internal/manifest/rewrite_objects.go#L15)） | **スキップ**（共有 CRD をそのまま使用） |
| **`DiffAudit`（逆正規化検査）** | 実行（[`DiffAudit`](../internal/rewrite/audit.go#L68)） | **スキップ** | **スキップ** |
| **`ResidualAudit`（残留検査）** | ソース＋描画 YAML を全件検査 | 描画 YAML のみ（`RenderedOnly` + `PreserveWebhookPaths`） | **スキップ** |
| **`docker build` / イメージ再構築** | 実行（`--skip-build` で省略可） | **スキップ**（事前ビルド済みイメージ利用） | 任意 |
| **所有する CRD** | `<plural>.pr-<id>.<baseGroup>`（複数 Group 対応） | `<plural>.pr-<id>.<baseGroup>`（複数 Group 対応） | **0 件**（共有 CRD を絶対に消さない） |
| **Webhook `clientConfig.service.path`** | 新 Group 向けに書き換え | **元のまま保持**（事前ビルド済みハンドラと一致） | 元のまま（`objectSelector` で分離） |
| **`apiproxy` サイドカー** | なし（`rewriteNamespaces` 時は注入） | なし（`rewriteNamespaces` 時は注入） | 注入（[`injectProxySidecar`](../internal/manifest/deployment.go#L51)） |
| **外部 CR YAML の変換** | `controller-gen` サンプル / [`transform-cr`](../internal/manifest/transform_cr.go#L38) | [`apislice transform-cr`](../cmd/apislice/cmd_transform.go)（`apiVersion` 変換） | [`apislice transform-cr`](../cmd/apislice/cmd_transform.go)（ラベル付与） |

---

## 4. 逆引き辞典：「あの処理はどこに書いてある？」（重要 10 問）

気になる観点だけをピンポイントで確認したいときに使ってください。

| # | 疑問・確認したいこと | 実装場所（直リンク） |
| --- | --- | --- |
| **1** | 元 `baseGroup` の書き換え漏れゼロはどう保証している？ | [`replaceMultiAvoidingTargets`](../internal/rewrite/rewrite.go#L537) → [`DiffAudit`](../internal/rewrite/audit.go#L68) → [`ResidualAuditWithOptions`](../internal/rewrite/audit.go#L203) |
| **2** | `secrets` や危険 RBAC の遮断、Read-Only allowlist（`:readonly`）はどこ？ | [`validateRBAC`](../internal/guardrail/validate.go#L822)、Operator 側のアクセスレベル検証 [`findUnapprovedExtraResources`](../internal/operator/spec.go#L11) |
| **3** | スライス Controller が `main` や他スライスへ越境するのをどこで止める？ | [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml): `routing-label-guard`（[`#L4`](../deploy/base/vaps.yaml#L4)）、`namespace-fencing`（[`#L58`](../deploy/base/vaps.yaml#L58)）、`workload-fencing`（[`#L111`](../deploy/base/vaps.yaml#L111)）、`platform-gc-guard`（[`#L152`](../deploy/base/vaps.yaml#L152)）、`state-guard`（[`#L215`](../deploy/base/vaps.yaml#L215)） |
| **4** | GC や `delete` が `main` の CRD / NS を誤削除しない保証は？ | [`Delete`](../internal/kube/delete.go#L87)、所有ラベル検査 [`verifyOwnedLabels`](../internal/kube/delete.go#L505)、VAP [`apislice-platform-gc-guard`](../deploy/base/vaps.yaml#L152) |
| **5** | `DeleteStalled` 中に Conversion Webhook を生かし続ける処理はどこ？ | [`Delete`](../internal/kube/delete.go#L87)、停止診断 [`buildStallDiagnostics`](../internal/kube/delete.go#L429)、自動再試行 [`reconcileDelete`](../internal/operator/delete.go#L23) |
| **6** | 無改造ラベル sharding と単体 GET/PUT/PATCH/DELETE の 404 分離は？ | [`ServeHTTP`](../internal/apiproxy/proxy.go#L273)、[`handleItemGet`](../internal/apiproxy/proxy.go#L535)、[`authorizeItemMutation`](../internal/apiproxy/proxy.go#L607)、[`rewriteNamespaceCreate`](../internal/apiproxy/proxy.go#L424)、staging `main` 用 [`InjectMainProxyYAML`](../internal/manifest/inject.go#L36) |
| **7** | CI から `ClusterRole` / CRD / TLS Secret 権限を奪う仕組みは？ | [`Reconcile`](../internal/operator/reconciler.go#L209)、デュアル CA 回転 [`loadOrGenerateTLSBundle`](../internal/operator/tls.go#L14)、最小 Role [`ci-submitter-rbac.yaml`](../deploy/operator/ci-submitter-rbac.yaml) |
| **8** | `sub.apps.io` と `apps.io` のような接尾辞重複グループは壊れない？ | [`GroupMap`](../internal/config/target.go#L531)、プレースホルダマスク [`replaceMultiAvoidingTargets`](../internal/rewrite/rewrite.go#L537)、[`replaceGroupForm`](../internal/manifest/rewrite_objects.go#L94) |
| **9** | `manifest-only` でハードコード済み Webhook パスをどう保持＆監査してる？ | [`rewriteLoadedArtifacts`](../internal/manifest/rewrite_objects.go#L15)、[`ResidualAuditWithOptions`](../internal/rewrite/audit.go#L203) |
| **10** | 複数ドキュメント CR YAML のオフライン変換（`transform-cr`）はどこ？ | [`TransformCRYAML`](../internal/manifest/transform_cr.go#L38)、[`cmd/apislice/cmd_transform.go`](../cmd/apislice/cmd_transform.go) |

---

## 5. 目的別・時間別リーディングルート（読む関数／スキップする箇所）

時間がないときは **ルート A（15 分）** だけ読めばコア設計と安全境界の 8 割を把握できます。

| ルート | 所要時間 | 読むべき関数（順番） | 今回はスキップしてよい箇所 |
| --- | --- | --- | --- |
| **A. コア全体（まずここから）** | 約 15 分 | 1. [`prepareSlice`](../cmd/apislice/main.go#L169)（全体接続図）<br>2. [`ResolveSliceConfig`](../internal/config/resolved.go#L59)<br>3. [`Rewrite`](../internal/rewrite/rewrite.go#L51) / [`DiffAudit`](../internal/rewrite/audit.go#L68)<br>4. [`assembleBundle`](../internal/manifest/bundle.go#L197)<br>5. [`ValidateBundle`](../internal/guardrail/validate.go#L186) → [`validateRBAC`](../internal/guardrail/validate.go#L822)<br>6. [`Delete`](../internal/kube/delete.go#L87) | `target.go` 後半の細かい getter、`bundle.go` の YAML シリアライズ、`completion.go` |
| **B. 無改造 sharding / `apiproxy`** | 約 10 分 | 1. [`ServeHTTP`](../internal/apiproxy/proxy.go#L273)<br>2. [`handleItemGet`](../internal/apiproxy/proxy.go#L535) / [`authorizeItemMutation`](../internal/apiproxy/proxy.go#L607)<br>3. [`injectProxySidecar`](../internal/manifest/deployment.go#L51)<br>4. [`InjectMainProxyYAML`](../internal/manifest/inject.go#L36) | `tlsCertReloader`、ヘッダーコピー補助関数 |
| **C. ゼロトラスト Operator** | 約 15 分 | 1. [`previewslice_types.go`](../api/v1alpha1/previewslice_types.go)<br>2. [`Reconcile`](../internal/operator/reconciler.go#L209)<br>3. [`findUnapprovedExtraResources`](../internal/operator/spec.go#L11)<br>4. [`loadOrGenerateTLSBundle`](../internal/operator/tls.go#L14)<br>5. [`reconcileDelete`](../internal/operator/delete.go#L23) | `zz_generated.deepcopy.go`、`metrics.go` の Gauge 登録定型文 |
| **D. セキュリティ・配布・CI** | 約 10 分 | 1. [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml)（5 種 CEL 式）<br>2. [`deploy/kustomization.yaml`](../deploy/kustomization.yaml)<br>3. [`charts/kube-apislice/values.yaml`](../charts/kube-apislice/values.yaml)<br>4. [`.github/workflows/release.yaml`](../.github/workflows/release.yaml) | `grafana-dashboard.json`、`packaging/` テンプレート細部 |

---

## 6. Mermaid 図で追う 4 つの主要フロー

### Flow 1: `apislice apply`（3 モード分岐と二重監査）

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

### Flow 2: `apislice delete`（2 段階・7 ステージ撤去と `DeleteStalled`）

```mermaid
stateDiagram-v2
  [*] --> Phase1_DeleteCRs: "1. 所有 CR へ DELETE (shard は preview-id のみ)"
  Phase1_DeleteCRs --> Phase2_WaitDrain: "2. 0 CR & 0 動的ランタイム NS を待機"
  Phase2_WaitDrain --> DeleteStalled: "タイムアウト (Conversion backend 維持)"
  DeleteStalled --> Phase2_WaitDrain: "Operator 自動再試行 / GC 再回収"
  Phase2_WaitDrain --> DeleteWebhooks: "3. Validating / Mutating Webhook 削除"
  DeleteWebhooks --> DeleteWorkload: "4. Deployment / Service / Secret / RBAC / SA"
  DeleteWorkload --> DeleteCRDs: "5. CRD 削除 (group モードのみ)"
  DeleteCRDs --> DeleteNamespaces: "6. Tenant NS + System NS 削除"
  DeleteNamespaces --> DeleteParent: "7. ApplySet 親 PreviewRecord 削除"
  DeleteParent --> [*]
```

### Flow 3: ゼロトラスト `PreviewSlice` Operator の Reconcile

```mermaid
sequenceDiagram
  participant CI as "CI (apislice-ci-submitter)"
  participant API as "Kubernetes API Server"
  participant OP as "apislice-operator"
  participant GR as "guardrail + TLS"
  participant SL as "as-{id}-* スライス"

  CI->>API: "BundleConfigMap (gzip) + PreviewSlice CR を投入"
  Note over CI,API: "Role は previewslices / configmaps のみ"
  API-->>OP: "Watch 通知 (BundleConfigMap 変更も監視)"
  OP->>OP: "name == spec.previewID / quotaMu 枠確認"
  OP->>OP: "AllowedProxyImages / AllowedExtraResources 検査"
  OP->>GR: "TLS 発行・デュアル CA 回転 (or ClusterIssuer)"
  OP->>GR: "guardrail.ValidateBundle でクラスタ内再検証"
  OP->>SL: "kube.Apply & Ready 確認 / Events 発行"
  OP->>API: "PreviewSlice.status 更新 (phase / certExpiresAt)"
```

### Flow 4: `apislice apiproxy` ネイティブサイドカー

```mermaid
flowchart LR
  CTRL["無改造 Controller Pod<br/>(manager コンテナ)"] -->|"HTTPS 127.0.0.1:16443<br/>localhost TLS"| PX["apislice apiproxy<br/>(native sidecar)"]
  PX -->|"list/watch: labelSelector 注入<br/>単体操作: fail-closed 404<br/>NS 作成: as-{id}- 接頭辞"| APIS["Kubernetes API Server"]
```

---

## 7. 全リポジトリ・15 `internal/` パッケージ詳細マップ（行数目安付き）

### エントリポイント & CRD 型

| パス | 行数目安 | 役割・注目ポイント |
| --- | --- | --- |
| [`api/v1alpha1/previewslice_types.go`](../api/v1alpha1/previewslice_types.go) | ~182 | `PreviewSlice` CRD の `Spec` / `Status`（`previewID` / `mode` / `baseGroup` の CEL immutable 制約、CRD 個別 `group`、`readOnly`） |
| [`api/v1alpha1/groupversion_info.go`](../api/v1alpha1/groupversion_info.go) | — | `platform.apislice.sh05.dev/v1alpha1` の GVK 登録 |
| [`cmd/apislice/main.go`](../cmd/apislice/main.go) | ~551 | CLI ルータ、`usage()`、共通フラグ（`registerSliceFlags`）、`prepareSlice`（[`L169`](../cmd/apislice/main.go#L169)） |
| [`cmd/apislice/cmd_lifecycle.go`](../cmd/apislice/cmd_lifecycle.go) | ~456 | `render` / `diff` / `apply` / `wait` / `delete`（`--emit-cr`・`--from-previewslice`・`PreviewSlice` 委譲削除） |
| [`cmd/apislice/cmd_ops.go`](../cmd/apislice/cmd_ops.go) | ~660 | `status` / `list` / `gc` / `extend` / `logs` / `doctor` / `init` / `version` |
| [`cmd/apislice/cmd_proxy.go`](../cmd/apislice/cmd_proxy.go) | ~107 | `apiproxy` / `inject-proxy` |
| [`cmd/apislice/cmd_transform.go`](../cmd/apislice/cmd_transform.go) | ~130 | `transform-cr`（複数ドキュメント CR YAML のオフライン `group` / `shard` 変換） |
| [`cmd/apislice/completion.go`](../cmd/apislice/completion.go) | — | `completion`（`bash` / `zsh` / `fish`） |
| [`cmd/apislice-operator/main.go`](../cmd/apislice-operator/main.go) | ~136 | Operator 起動、`--allowed-extra-resources` / `--allowed-proxy-images` / `--max-active-slices` / `--leader-elect` |
| [`cmd/staging-policy-controller/main.go`](../cmd/staging-policy-controller/main.go) | — | 共有ステージングデモ用 Controller（`Service` → `NetworkPolicy`） |

### `internal/` 全 15 パッケージ

| # | パッケージ | 主なファイル（行数目安） | 責務 |
| --- | --- | --- | --- |
| 1 | `config` | [`target.go`](../internal/config/target.go) (~1244), [`mode.go`](../internal/config/mode.go) (~176), [`resolved.go`](../internal/config/resolved.go) (~188) | `apislice.yaml` ロード・検証、`GroupMap`、`RewriteStrategy`、`--mode=auto` 判定、`ResolvedSliceConfig` |
| 2 | `rewrite` | [`rewrite.go`](../internal/rewrite/rewrite.go) (~631), [`audit.go`](../internal/rewrite/audit.go) (~531), [`fuzz_test.go`](../internal/rewrite/fuzz_test.go) | Go AST + marker + Kustomize 書き換え、`DiffAudit`、`ResidualAuditWithOptions` |
| 3 | `certs` | [`tls.go`](../internal/certs/tls.go) | Webhook / localhost `apiproxy` 用 ECDSA P-256 証明書生成・期限判定・CA マージ |
| 4 | `applyset` | [`applyset.go`](../internal/applyset/applyset.go) | KEP-3659 ApplySet ID 計算、親アノテーション生成、削除対象メンバー差分 |
| 5 | `manifest` | [`bundle.go`](../internal/manifest/bundle.go) (~757), [`deployment.go`](../internal/manifest/deployment.go) (~613), [`inject.go`](../internal/manifest/inject.go) (~256), [`rewrite_objects.go`](../internal/manifest/rewrite_objects.go) (~130), [`transform_cr.go`](../internal/manifest/transform_cr.go) (~121), [`kustomize.go`](../internal/manifest/kustomize.go), [`webhooks.go`](../internal/manifest/webhooks.go), [`artifacts.go`](../internal/manifest/artifacts.go), [`main_bundle.go`](../internal/manifest/main_bundle.go), [`previewslice.go`](../internal/manifest/previewslice.go) | `Bundle` 合成、Kustomize 実行、`manifest-only` 書き換え、`transform-cr`、PSA restricted + `apiproxy` 注入、Webhook 配線、gzip 済み `BundleConfigMap`、`inject-proxy` |
| 6 | `guardrail` | [`validate.go`](../internal/guardrail/validate.go) (~1124) | 静的セキュリティ検証（常時禁止グループ・`secrets` 絶対禁止・Read-Only RBAC allowlist・Webhook `url` 拒否・conversion 制約・`shard` 保護・PSA restricted） |
| 7 | `apiproxy` | [`proxy.go`](../internal/apiproxy/proxy.go) (~923) | ループバック HTTPS リバースプロキシ（複数 Group CSV 対応 `list/watch` selector 注入、単体 fail-closed 404、NS 接頭辞リライト、証明書ホットリロード） |
| 8 | `build` | [`image.go`](../internal/build/image.go) | Docker アーキテクチャ自動判定、静的 Linux クロスビルド、`docker build`、`kind load` |
| 9 | `state` | [`record.go`](../internal/state/record.go) | `PreviewRecord` ConfigMap 永続化、`CRDRecord`（`Group` / `TargetGroup`）、`VerificationScope`、`StallDiagnostics` |
| 10 | `kube` | [`apply.go`](../internal/kube/apply.go) (~657), [`delete.go`](../internal/kube/delete.go) (~603), [`gc.go`](../internal/kube/gc.go) (~386), [`client.go`](../internal/kube/client.go), [`ops.go`](../internal/kube/ops.go) | 明示 `--kubeconfig` クライアント、順序付き Apply & prune、2 段階・7 段階 Delete、GC & Prometheus metrics |
| 11 | `operator` | [`reconciler.go`](../internal/operator/reconciler.go) (~745), [`spec.go`](../internal/operator/spec.go) (~147), [`tls.go`](../internal/operator/tls.go) (~70), [`delete.go`](../internal/operator/delete.go) (~106), [`metrics.go`](../internal/operator/metrics.go) | `PreviewSliceReconciler`、`quotaMu` 排他制御、アクセスレベル付き RBAC 照合、デュアル CA 回転、`appliedDigest` スキップ、`DeleteStalled` 自動再試行 |
| 12 | `doctor` | [`doctor.go`](../internal/doctor/doctor.go) | `apislice doctor`（契約・ツール・5 種 VAP・Operator・`ClusterIssuer` 診断、`manifest-only` 時は `controller-gen` 不要判定） |
| 13 | `initcfg` | [`init.go`](../internal/initcfg/init.go) | `apislice init`（`config/crd/bases` / Kustomize / Go 参照から複数 Group 対応 `apislice.yaml` 自動生成） |
| 14 | `report` | [`markdown.go`](../internal/report/markdown.go), [`manifests_test.go`](../internal/report/manifests_test.go) | Markdown 出力、および Helm / Kustomize / Workflow / 日英ドキュメントリンク整合テスト |
| 15 | `version` | [`version.go`](../internal/version/version.go) | `-ldflags` 埋め込みの `Version` / `Commit` / `Date` / `GoVersion` |

### 配布・マニフェスト・検証資産

| パス | 役割 |
| --- | --- |
| [`deploy/base/`](../deploy/base/) | `Namespace/apislice-system`、`SA/apislice-platform`、5 種 VAP（[`vaps.yaml`](../deploy/base/vaps.yaml)、~245 行） |
| [`deploy/kustomization.yaml`](../deploy/kustomization.yaml) | 本番統合スタック（`base` + `platform` + `operator`、重複・デモ資源なし） |
| [`deploy/operator/`](../deploy/operator/) | `PreviewSlice` CRD、Operator Deployment、低権限 `ci-submitter-rbac.yaml`、`Dockerfile.operator` |
| [`deploy/platform/`](../deploy/platform/) | GC CronJob（`gc-cronjob.yaml`）および `Dockerfile.apislice` |
| [`deploy/staging/`](../deploy/staging/) | E2E / デモ用共有ステージング資産（本番スタック対象外） |
| [`deploy/monitoring/grafana-dashboard.json`](../deploy/monitoring/grafana-dashboard.json) | そのまま取り込める Grafana ダッシュボード |
| [`charts/kube-apislice/`](../charts/kube-apislice/) | 本番 Helm Chart（`values.yaml`、`values.schema.json`、`crds/`、`templates/`） |
| [`examples/app-operator/`](../examples/app-operator/) | 複数 CRD・Webhook 2 種・Kustomize overlay を持つ固定テストターゲット |
| [`examples/vanilla-operator/`](../examples/vanilla-operator/) | 無改造 Kubebuilder 風 Operator（`group` / `shard` 両モード実証） |
| [`e2e/e2e_test.go`](../e2e/e2e_test.go) | 分離 `kind` クラスタで Proof #1〜#12 を一気通貫検証（`e2e/fixtures/pr-*.patch`・`injectable-operator`） |
| [`schemas/apislice.schema.json`](../schemas/apislice.schema.json) | `apislice.yaml` 用 Draft 2020-12 JSON Schema |
| [`packaging/`](../packaging/) & [`scripts/render_release_packages.py`](../scripts/render_release_packages.py) | Krew / Homebrew テンプレートとリリース時の checksum 埋め込みスクリプト |
| [`.github/workflows/`](../.github/workflows/) | `ci.yaml` / `security.yaml` / `release.yaml` / `apislice-preview.yaml` |

### E2E Proof #1〜#12 インデックス（[`e2e/e2e_test.go`](../e2e/e2e_test.go)）

- **#1〜#4**: 複数 CRD + Kustomize + ApplySet prune + 5 VAP + 22 ケース検証 + 共有 `staging-policy-controller` + 2 段階削除 & `DeleteStalled`（[`pr-a.patch`](../e2e/fixtures/pr-a.patch), [`pr-b.patch`](../e2e/fixtures/pr-b.patch)）
- **#5**: `--mode=auto` による自動ラベル sharding & 共有 CRD 保護（[`pr-shard.patch`](../e2e/fixtures/pr-shard.patch)）
- **#6**: `v1alpha1` ↔ `v1beta1` Conversion Webhook 配線と `DeleteStalled` 中の backend 維持（[`pr-conv.patch`](../e2e/fixtures/pr-conv.patch)）
- **#7**: `status --markdown` / `list` / `apislice gc` / `--metrics-file` / GC CronJob
- **#8**: Helm Chart 導入・低権限 CI submitter・`PreviewSlice` Operator・ゼロトラスト拒否・`/metrics`・`DeleteStalled` 自動再試行
- **#9**: Helm Chart の実 API Server Server-Side Apply dry-run 検証
- **#10**: 無改造 [`examples/vanilla-operator/`](../examples/vanilla-operator/) の `group` & `shard` 両モード動作
- **#11**: `PreviewSlice` + `apiProxy` + `NetworkPolicy` + `logs --container=apislice-apiproxy` + `status --from-previewslice --events --markdown`
- **#12**: `rewriteStrategy: manifest-only` 複数 API Group（`apps.spoke.example.io` + `net.spoke.example.io`）+ `--manifest-source` + Webhook パス保持 + `apislice transform-cr` + Read-Only `extraAllowedResources`（`storage.k8s.io:storageclasses:readonly`）

---

## 8. `v0.1.0` リリース前セルフレビューの 8 つの急所

最終チェック時は、次の 8 点だけを押さえれば十分です。

1. **API 契約と immutability**: [`previewslice_types.go`](../api/v1alpha1/previewslice_types.go) の `previewID` / `mode` / `baseGroup` に CEL `self == oldSelf` があるか。[`schemas/apislice.schema.json`](../schemas/apislice.schema.json) と Helm CRD（`charts/kube-apislice/crds/`）が同期しているか。
2. **Rewrite・複数 Group・二重監査**: [`replaceMultiAvoidingTargets`](../internal/rewrite/rewrite.go#L537) / [`replaceGroupForm`](../internal/manifest/rewrite_objects.go#L94) で接尾辞重複が安全に処理され、[`DiffAudit`](../internal/rewrite/audit.go#L68) と [`ResidualAuditWithOptions`](../internal/rewrite/audit.go#L203)（`PreserveWebhookPaths` 時も path 以外の全行監査）に抜け道がないか。
3. **Read-Only RBAC と `secrets` 絶対禁止**: [`validateRBAC`](../internal/guardrail/validate.go#L822) と [`findUnapprovedExtraResources`](../internal/operator/spec.go#L11) で、Read-Only でも `secrets` / `secrets/*`・常時禁止グループが絶対に開かず、`:readonly` 承認で書込要求が拒否されるか。
4. **5 種 VAP と自己評価免除**: [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml) の各 CEL 式・`failurePolicy: Fail`、および VAP 自体の削除保護が RBAC 担保であることを [`docs/threat-model.ja.md`](threat-model.ja.md) と照合する。
5. **Operator のゼロトラスト境界**: [`Reconcile`](../internal/operator/reconciler.go#L209)・[`loadOrGenerateTLSBundle`](../internal/operator/tls.go#L14)・[`reconcileDelete`](../internal/operator/delete.go#L23) で `quotaMu` 排他制御、`AllowedProxyImages`、デュアル CA ローテーション、未適用 `Failed` 時のフォールバック削除スキップを確認する。
6. **`apiproxy` の fail-closed 分離**: [`handleItemGet`](../internal/apiproxy/proxy.go#L535)・[`authorizeItemMutation`](../internal/apiproxy/proxy.go#L607)・[`rewriteNamespaceCreate`](../internal/apiproxy/proxy.go#L424) の 404 分離・gzip 上限・接頭辞リライトを確認する。
7. **7 段階撤去と `DeleteStalled`**: [`Delete`](../internal/kube/delete.go#L87) で CR と動的ランタイム NS が 0 件になるまで Webhook / Workload / CRD を消さず、`shard` モードで共有 CRD を消さないことを確認する。
8. **Helm / Kustomize 本番デフォルトとリリース署名**: [`charts/kube-apislice/values.yaml`](../charts/kube-apislice/values.yaml)・[`deploy/kustomization.yaml`](../deploy/kustomization.yaml) にデモ資源や過度な権限がなく、[`.github/workflows/release.yaml`](../.github/workflows/release.yaml) の prerelease 判定ガード・Trivy スキャンゲート・`actions/attest@v4` が揃っているか確認する。

関連ドキュメント: [5 分導入ガイド](onboarding.ja.md) / [脅威モデル（T1〜T13）](threat-model.ja.md) / [セキュリティポリシー](../SECURITY.ja.md) / [コントリビューションガイド](../CONTRIBUTING.ja.md)
