# kube-apislice リポジトリの歩き方・コードの読み方

[English](codebase-guide.md) | 日本語

`v0.1.0` をタグ打ちする前に、外出先や GitHub Web / モバイルアプリからコード全体を俯瞰・レビューするためのガイドです。すべてのファイルパスはリポジトリ内の該当ソースへのリンクになっています。

> **なぜ HTML / Artifact ではなく Markdown？** GitHub の `blob/` 画面は `.html` を生ソース表示し、GitHub Actions Artifact は `.zip` ダウンロード展開が必要で外出先では読みにくいため、Mermaid 図と相対リンクがそのままレンダリングされる Markdown で管理しています。

---

## 1. 30 秒で掴む全体像

リポジトリは **3 つの Go モジュール** と **3 つのバイナリ** で構成されています。

- **Go モジュール**
  1. `.`（ルート）: `api/`, `internal/`, `cmd/`, `e2e/`
  2. [`examples/app-operator/`](../examples/app-operator/) — 複数 CRD（`AppWorkload` / `AppRoute`）＋ Webhook 2 種＋ Kustomize overlay の検証ターゲット
  3. [`examples/vanilla-operator/`](../examples/vanilla-operator/) — **プロダクション Go コード変更ゼロ**（`Widget` CRD・Webhook なし）の無改造 sharding 検証ターゲット
- **バイナリ（[`cmd/`](../cmd/)）**
  - [`cmd/apislice/`](../cmd/apislice/main.go) — 開発者・CI 向け CLI（17 サブコマンド、うち `apiproxy` はネイティブサイドカー本体も兼ねる）
  - [`cmd/apislice-operator/`](../cmd/apislice-operator/main.go) — クラスタ常駐のゼロトラスト `PreviewSlice` Operator
  - [`cmd/staging-policy-controller/`](../cmd/staging-policy-controller/main.go) — 共有ステージングデモ用の最小ポリシー Controller（`Service` → `NetworkPolicy`）

```mermaid
flowchart TD
  subgraph Entry["エントリポイント (cmd/)"]
    CLI["cmd/apislice<br/>17 サブコマンド + apiproxy"]
    OP["cmd/apislice-operator<br/>PreviewSlice Reconciler"]
    SPC["cmd/staging-policy-controller<br/>共有ステージングデモ"]
  end

  subgraph Core["共通パイプライン (internal/)"]
    CFG["config<br/>target / mode / resolved"]
    RW["rewrite<br/>AST書き換え / DiffAudit / ResidualAudit"]
    MAN["manifest + certs + applyset<br/>Bundle合成 / TLS / ApplySet"]
    GR["guardrail<br/>静的セキュリティ検証"]
    KUBE["kube + state<br/>Apply / Wait / Delete / GC"]
    PROXY["apiproxy<br/>localhost HTTPS プロキシ"]
    OPPKG["operator<br/>ゼロトラスト再検証 / CA回転 / Quota"]
  end

  API["api/v1alpha1<br/>PreviewSlice CRD 型定義"]
  DEPLOY["deploy/ + charts/kube-apislice/<br/>5種 VAP / RBAC / Helm / Kustomize"]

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

## 2. 目的別・おすすめリーディングルート

時間がない場合は **ルート A（15 分）** だけでも全体の設計判断と安全境界が掴めます。

| ルート | 所要時間 | 読む順 | わかること |
|---|---|---|---|
| **A. コア全体把握（推奨）** | 約 15 分 | 1. [`internal/config/target.go`](../internal/config/target.go) / [`resolved.go`](../internal/config/resolved.go)<br>2. [`cmd/apislice/main.go`](../cmd/apislice/main.go)（`prepareSlice`）<br>3. [`internal/rewrite/rewrite.go`](../internal/rewrite/rewrite.go) / [`audit.go`](../internal/rewrite/audit.go)<br>4. [`internal/manifest/bundle.go`](../internal/manifest/bundle.go)<br>5. [`internal/guardrail/validate.go`](../internal/guardrail/validate.go)<br>6. [`internal/kube/apply.go`](../internal/kube/apply.go) / [`delete.go`](../internal/kube/delete.go) | CLI・Operator 共通の正規設定、API Group 書き換えと二重監査、ApplySet 適用、7 段階撤去の骨格 |
| **B. 無改造 sharding / `apiproxy`** | 約 10 分 | 1. [`internal/apiproxy/proxy.go`](../internal/apiproxy/proxy.go)<br>2. [`internal/manifest/deployment.go`](../internal/manifest/deployment.go) / [`inject.go`](../internal/manifest/inject.go)<br>3. [`cmd/apislice/cmd_proxy.go`](../cmd/apislice/cmd_proxy.go)<br>4. [`examples/vanilla-operator/`](../examples/vanilla-operator/) | 本番 Go コードを 1 行も変えずに `preview-id` ラベルで隔離する仕組みと `main` 側 `inject-proxy` |
| **C. ゼロトラスト `PreviewSlice` Operator** | 約 15 分 | 1. [`api/v1alpha1/previewslice_types.go`](../api/v1alpha1/previewslice_types.go)<br>2. [`cmd/apislice-operator/main.go`](../cmd/apislice-operator/main.go)<br>3. [`internal/operator/reconciler.go`](../internal/operator/reconciler.go)<br>4. [`internal/operator/spec.go`](../internal/operator/spec.go) / [`tls.go`](../internal/operator/tls.go) / [`delete.go`](../internal/operator/delete.go) / [`metrics.go`](../internal/operator/metrics.go) | CI から ClusterRole / TLS Secret を奪い、クラスタ内で再検証・CA ローテーション・クォータ強制する流れ |
| **D. `v0.1.0` 前のセキュリティ・配布確認** | 約 15 分 | 1. [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml)<br>2. [`deploy/kustomization.yaml`](../deploy/kustomization.yaml)<br>3. [`charts/kube-apislice/values.yaml`](../charts/kube-apislice/values.yaml) / [`templates/`](../charts/kube-apislice/templates/)<br>4. [`.github/workflows/release.yaml`](../.github/workflows/release.yaml)<br>5. [`scripts/render_release_packages.py`](../scripts/render_release_packages.py) | 5 種 VAP の CEL 境界、Helm / Kustomize 本番構成、リリース成果物と SLSA 署名の流れ |

---

## 3. Mermaid 図で追う 4 つの主要フロー

### Flow 1: `apislice apply`（`--mode=auto` 分岐と二重監査）

```mermaid
flowchart LR
  IN["Source + apislice.yaml<br/>+ --id / --mode"] --> RES["config.ResolveSliceConfig<br/>(mode / group / TLS / proxy)"]
  RES -->|"group"| RW["rewrite.Rewrite<br/>(Go AST + marker + controller-gen)"]
  RW --> DA["rewrite.DiffAudit<br/>(逆正規化 byte-for-byte)"]
  DA --> BB["manifest.BuildBundle<br/>(ApplySet ラベル + TLS)"]
  RES -->|"shard"| BB2["manifest.BuildBundle<br/>(CRD なし + apiproxy 注入)"]
  BB --> GR["guardrail.ValidateBundle<br/>(RBAC / Webhook / CRD / PSA)"]
  BB2 --> GR
  GR -->|"group"| RA["rewrite.ResidualAudit<br/>(元 baseGroup 残留ゼロ)"]
  GR -->|"shard"| AP["kube.Apply<br/>(順序付き適用 + prune)"]
  RA --> AP
```

### Flow 2: `apislice delete`（2 段階・7 ステージ撤去と `DeleteStalled`）

```mermaid
stateDiagram-v2
  [*] --> Phase1_DeleteCRs: 1. 所有 CR へ DELETE（shard は preview-id のみ）
  Phase1_DeleteCRs --> Phase2_WaitDrain: 2. 0 CR & 0 動的ランタイム NS を待機
  Phase2_WaitDrain --> DeleteStalled: タイムアウト（Conversion backend 維持）
  DeleteStalled --> Phase2_WaitDrain: Operator 再試行 / GC 再回収
  Phase2_WaitDrain --> DeleteWebhooks: 3. Validating / Mutating Webhook 削除
  DeleteWebhooks --> DeleteWorkload: 4. Deployment / Service / Secret / RBAC / SA
  DeleteWorkload --> DeleteCRDs: 5. CRD 削除（group モードのみ）
  DeleteCRDs --> DeleteNamespaces: 6. Tenant NS + System NS 削除
  DeleteNamespaces --> DeleteParent: 7. ApplySet 親 PreviewRecord 削除
  DeleteParent --> [*]
```

### Flow 3: ゼロトラスト `PreviewSlice` Operator の Reconcile

```mermaid
sequenceDiagram
  participant CI as CI (apislice-ci-submitter)
  participant API as Kubernetes API Server
  participant OP as apislice-operator
  participant GR as guardrail + TLS
  participant SL as as-{id}-* スライス

  CI->>API: BundleConfigMap (gzip) + PreviewSlice CR を投入
  Note over CI,API: Role は previewslices / configmaps のみ
  API-->>OP: Watch 通知（BundleConfigMap 変更も監視）
  OP->>OP: metadata.name == spec.previewID / quotaMu 枠確認
  OP->>OP: AllowedProxyImages / AllowedExtraResources 検査
  OP->>GR: TLS 発行・デュアル CA 回転（or ClusterIssuer）
  OP->>GR: guardrail.ValidateBundle でクラスタ内再検証
  OP->>SL: kube.Apply & Ready 確認 / Events 発行
  OP->>API: PreviewSlice.status 更新（phase / certExpiresAt）
```

### Flow 4: `apislice apiproxy` ネイティブサイドカー

```mermaid
flowchart LR
  CTRL["無改造 Controller Pod<br/>(manager コンテナ)"] -->|"HTTPS 127.0.0.1:16443<br/>localhost TLS"| PX["apislice apiproxy<br/>(native sidecar)"]
  PX -->|"list/watch: labelSelector 注入<br/>単体操作: fail-closed 404<br/>NS 作成: as-{id}- 接頭辞"| APIS["Kubernetes API Server"]
```

---

## 4. 全ディレクトリ・15 `internal/` パッケージ徹底マップ

### エントリポイント & CRD 型

| パス | 役割・注目ポイント |
|---|---|
| [`api/v1alpha1/previewslice_types.go`](../api/v1alpha1/previewslice_types.go) | `PreviewSlice` CRD の `Spec` / `Status` 定義（`previewID` / `mode` / `baseGroup` の CEL immutable 制約） |
| [`api/v1alpha1/groupversion_info.go`](../api/v1alpha1/groupversion_info.go) | `platform.apislice.sh05.dev/v1alpha1` の GVK 登録 |
| [`cmd/apislice/main.go`](../cmd/apislice/main.go) | CLI ルータ、`usage()`、共通フラグ（`registerSliceFlags`）、`prepareSlice` パイプライン本体 |
| [`cmd/apislice/cmd_lifecycle.go`](../cmd/apislice/cmd_lifecycle.go) | `render` / `diff` / `apply` / `wait` / `delete`（`--emit-cr`・`--from-previewslice`・`PreviewSlice` 委譲削除） |
| [`cmd/apislice/cmd_ops.go`](../cmd/apislice/cmd_ops.go) | `status` / `list` / `gc` / `extend` / `logs` / `doctor` / `init` / `version` |
| [`cmd/apislice/cmd_proxy.go`](../cmd/apislice/cmd_proxy.go) | `apiproxy` / `inject-proxy` |
| [`cmd/apislice/cmd_transform.go`](../cmd/apislice/cmd_transform.go) | `transform-cr`（複数ドキュメント CR YAML のオフライン `group`/`shard` 変換・Namespace 接頭辞/マップ） |
| [`cmd/apislice/completion.go`](../cmd/apislice/completion.go) | `completion`（`bash` / `zsh` / `fish`） |
| [`cmd/apislice-operator/main.go`](../cmd/apislice-operator/main.go) | `apislice-operator` 起動、`--allowed-proxy-images` / `--max-active-slices` / `--leader-elect` |
| [`cmd/staging-policy-controller/main.go`](../cmd/staging-policy-controller/main.go) | 共有ステージングデモ用 Controller |

### `internal/` 全 15 パッケージ

| # | パッケージ | 主なファイル | 責務 |
|---|---|---|---|
| 1 | `config` | [`target.go`](../internal/config/target.go), [`mode.go`](../internal/config/mode.go), [`resolved.go`](../internal/config/resolved.go) | `apislice.yaml` ロード・検証、`--mode=auto` 判定、CLI / Operator 共通の `ResolvedSliceConfig` 正規化 |
| 2 | `rewrite` | [`rewrite.go`](../internal/rewrite/rewrite.go), [`audit.go`](../internal/rewrite/audit.go), [`fuzz_test.go`](../internal/rewrite/fuzz_test.go) | Go AST + kubebuilder marker + Kustomize YAML 書き換え、`DiffAudit`（逆正規化）、`ResidualAudit`（独立残留検査） |
| 3 | `certs` | [`tls.go`](../internal/certs/tls.go) | Webhook / localhost `apiproxy` 用 ECDSA P-256 証明書生成、有効期限判定、CA バンドルマージ |
| 4 | `applyset` | [`applyset.go`](../internal/applyset/applyset.go) | KEP-3659 ApplySet ID 計算、親アノテーション生成、削除対象メンバー差分計算 |
| 5 | `manifest` | [`bundle.go`](../internal/manifest/bundle.go), [`kustomize.go`](../internal/manifest/kustomize.go), [`deployment.go`](../internal/manifest/deployment.go), [`webhooks.go`](../internal/manifest/webhooks.go), [`artifacts.go`](../internal/manifest/artifacts.go), [`main_bundle.go`](../internal/manifest/main_bundle.go), [`inject.go`](../internal/manifest/inject.go), [`previewslice.go`](../internal/manifest/previewslice.go), [`rewrite_objects.go`](../internal/manifest/rewrite_objects.go), [`transform_cr.go`](../internal/manifest/transform_cr.go) | `Bundle` 合成、Kustomize 実行、`manifest-only` オブジェクト書き換え、`transform-cr` オフライン CR 変換、PSA restricted 準拠 Deployment 正規化＋`apiproxy` サイドカー注入、Webhook 配線、gzip 済み `BundleConfigMap` 生成・展開、`inject-proxy` オフライン変換 |
| 6 | `guardrail` | [`validate.go`](../internal/guardrail/validate.go) | 適用前／クラスタ内共通の静的セキュリティ検査（禁止 RBAC グループ・`secrets`・`*`・Webhook `url` 拒否・conversion 制約・`shard` 保護・PSA restricted） |
| 7 | `apiproxy` | [`proxy.go`](../internal/apiproxy/proxy.go) | ループバック HTTPS リバースプロキシ（`list/watch` selector 注入、単体 GET/PUT/PATCH/DELETE fail-closed 分離、動的・直接 Namespace 接頭辞リライト、証明書ホットリロード） |
| 8 | `build` | [`image.go`](../internal/build/image.go) | Docker アーキテクチャ自動判定、静的 Linux クロスビルド、`docker build`、`kind load` |
| 9 | `state` | [`record.go`](../internal/state/record.go) | `PreviewRecord` JSON の ConfigMap 永続化、`CRDRecord`、`VerificationScope`、`StallDiagnostics` |
| 10 | `kube` | [`client.go`](../internal/kube/client.go), [`apply.go`](../internal/kube/apply.go), [`delete.go`](../internal/kube/delete.go), [`gc.go`](../internal/kube/gc.go), [`ops.go`](../internal/kube/ops.go) | 明示 `--kubeconfig` クライアント、順序付き Apply & 安全 prune、2 段階・7 段階 Delete、期限切れ/孤立 CR の GC & Prometheus metrics 出力 |
| 11 | `operator` | [`reconciler.go`](../internal/operator/reconciler.go), [`spec.go`](../internal/operator/spec.go), [`tls.go`](../internal/operator/tls.go), [`delete.go`](../internal/operator/delete.go), [`metrics.go`](../internal/operator/metrics.go) | `PreviewSliceReconciler`、クォータ排他制御（`quotaMu`）、デュアル CA ローテーション、`appliedDigest` スキップ、`DeleteStalled` 自動再試行、Prometheus metrics |
| 12 | `doctor` | [`doctor.go`](../internal/doctor/doctor.go) | `apislice doctor`（契約・ローカルツール・5 種 VAP・Operator・`cert-manager` `ClusterIssuer` 診断） |
| 13 | `initcfg` | [`init.go`](../internal/initcfg/init.go) | `apislice init`（`config/crd/bases` / Kustomize / Go 参照から `apislice.yaml` 自動生成） |
| 14 | `report` | [`markdown.go`](../internal/report/markdown.go), [`manifests_test.go`](../internal/report/manifests_test.go) | `status`/`diff`/`list`/`gc` の Markdown 出力、および Helm/Kustomize/Workflow/日英ドキュメント整合テスト |
| 15 | `version` | [`version.go`](../internal/version/version.go) | `-ldflags` で埋め込む `Version` / `Commit` / `Date` / `GoVersion` |

### 配布・マニフェスト・検証資産

| パス | 役割 |
|---|---|
| [`deploy/base/`](../deploy/base/) | `Namespace/apislice-system`、`SA/apislice-platform`、5 種 VAP（[`vaps.yaml`](../deploy/base/vaps.yaml)） |
| [`deploy/kustomization.yaml`](../deploy/kustomization.yaml) | 本番統合スタック（`base` + `platform` + `operator`、重複なし・デモ資源なし） |
| [`deploy/operator/`](../deploy/operator/) | `PreviewSlice` CRD、Operator Deployment、低権限 `ci-submitter-rbac.yaml`、`Dockerfile.operator` |
| [`deploy/platform/`](../deploy/platform/) | GC CronJob（`gc-cronjob.yaml`）および `Dockerfile.apislice` |
| [`deploy/staging/`](../deploy/staging/) | E2E / デモ用共有ステージング資産（本番スタックには含まれない） |
| [`deploy/monitoring/grafana-dashboard.json`](../deploy/monitoring/grafana-dashboard.json) | そのまま取り込める Grafana ダッシュボード |
| [`charts/kube-apislice/`](../charts/kube-apislice/) | 本番 Helm Chart（`values.yaml`、`values.schema.json`、`templates/`） |
| [`examples/app-operator/`](../examples/app-operator/) | 複数 CRD・Webhook 2 種・Kustomize overlay を持つ固定テストターゲット |
| [`examples/vanilla-operator/`](../examples/vanilla-operator/) | 無改造 Kubebuilder 風 Operator（`group` / `shard` 両モード実証） |
| [`e2e/e2e_test.go`](../e2e/e2e_test.go) | 分離 `kind` クラスタで Proof #1〜#12 を一気通貫検証（`e2e/fixtures/pr-*.patch` と連携） |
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

## 5. `v0.1.0` リリース前セルフレビューの 8 つの急所

実際にコードを見るときは、次の 8 点を中心に確認すると効率的です。

1. **API 契約と immutability**: [`api/v1alpha1/previewslice_types.go`](../api/v1alpha1/previewslice_types.go) の `previewID` / `mode` / `baseGroup` に CEL `self == oldSelf` があるか。[`schemas/apislice.schema.json`](../schemas/apislice.schema.json) の DNS-1123 制約と揃っているか。
2. **Rewrite と二重監査**: [`internal/rewrite/rewrite.go`](../internal/rewrite/rewrite.go) で書き換えた後、[`internal/rewrite/audit.go`](../internal/rewrite/audit.go) の `DiffAudit`（逆正規化 byte-for-byte）と `ResidualAudit`（残留ゼロ検査）に抜け道がないか。
3. **5 種 VAP と自己評価免除**: [`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml) の各 CEL 式、`failurePolicy: Fail`、および VAP 自体の削除保護が RBAC 担保であることを [`docs/threat-model.ja.md`](threat-model.ja.md) と照合する。
4. **Operator のゼロトラスト境界**: [`internal/operator/reconciler.go`](../internal/operator/reconciler.go)・[`tls.go`](../internal/operator/tls.go)・[`delete.go`](../internal/operator/delete.go) で `quotaMu` の排他制御、`AllowedProxyImages`、デュアル CA ローテーション、未適用 `Failed` 時のフォールバック削除スキップを確認する。
5. **`apiproxy` の fail-closed 分離**: [`internal/apiproxy/proxy.go`](../internal/apiproxy/proxy.go) の単体 GET/HEAD/PUT/PATCH/DELETE 404 分離、gzip 展開上限、直接 `/api/v1/namespaces/<ns>` の接頭辞リライトを確認する。
6. **7 段階撤去と `DeleteStalled`**: [`internal/kube/delete.go`](../internal/kube/delete.go) で CR と動的ランタイム NS が 0 件になるまで Webhook / Workload / CRD を消さないこと、`shard` モードで共有 CRD を消さないことを確認する。
7. **Helm / Kustomize の本番デフォルト**: [`charts/kube-apislice/values.yaml`](../charts/kube-apislice/values.yaml) と [`deploy/kustomization.yaml`](../deploy/kustomization.yaml) にデモ資源や過度な権限が混入していないか。
8. **リリースワークフローと SLSA**: [`.github/workflows/release.yaml`](../.github/workflows/release.yaml) の prerelease 判定ガード、Trivy イメージスキャンゲート、マルチアーキ GHCR 公開、`actions/attest@v4`、および [`scripts/render_release_packages.py`](../scripts/render_release_packages.py) を確認する。

関連ドキュメント: [5 分導入ガイド](onboarding.ja.md) / [脅威モデル（T1〜T13）](threat-model.ja.md) / [セキュリティポリシー](../SECURITY.ja.md) / [コントリビューションガイド](../CONTRIBUTING.ja.md)
