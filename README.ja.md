# kube-apislice

[![CI](https://github.com/sh05/kube-apislice/actions/workflows/ci.yaml/badge.svg)](https://github.com/sh05/kube-apislice/actions/workflows/ci.yaml)
[![Security](https://github.com/sh05/kube-apislice/actions/workflows/security.yaml/badge.svg)](https://github.com/sh05/kube-apislice/actions/workflows/security.yaml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/sh05/kube-apislice/badge)](https://scorecard.dev/viewer/?uri=github.com/sh05/kube-apislice)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)

[Webサイト](https://apislice.sh05.dev) | [English](README.md) | [日本語](README.ja.md)

> **Carve out isolated API-group slices on a shared multi-tenant Kubernetes cluster for PR previews.**

CLI コマンド名は短く扱える **`apislice`** を使用します（リポジトリ名に `kube-` を付けつつ、`kubernetes-` プレフィックスの商標ガイドライン上の混同を避けています）。

`kube-apislice` は、**マルチテナント Kubernetes プラットフォームにおける CRD 変更を伴う Controller PR** を、共有ステージングクラスタを複製せずに **API 依存の境界だけ切り出して（slice して）** 並行 E2E 検証するための CLI / リファレンス実装です。

- **本番と同じマルチテナント構成を維持**: Control Plane 用の **System Namespace** と複数のユーザー向け **Tenant Namespace** を分離したまま検証できます。
- **Controller が動的に作成・削除するランタイム Namespace に対応**: CR を起点に `Namespace`（＋ `ResourceQuota` / `Deployment` / `Service`）を作成するタイプのプラットフォーム Operator でも、5 種の `ValidatingAdmissionPolicy`（VAP）による prefix フェンシング・`PreviewRecord` 保護および GC 保護のもと安全に並行稼働できます。
- **複製不要な共有ステージング周辺と直結**: 実ステージング上で稼働している `ValidatingAdmissionPolicy` や共有 Controller（例: `staging-policy-controller`）をそのまま通過させ、何が実環境同等に検証できたか・何が対象外かを明示します。
- **KEP-3659 ApplySet 準拠の更新・自動 prune・2 段階削除**: スライス単位で所有・更新・不要メンバーの自動削除・finalizer 完了待ち付き撤去までを管理します。

---

## 目次

1. [背景（Why `kube-apislice`?）](#背景why-kube-apislice)
2. [設計判断と他アプローチとの比較](#設計判断と他アプローチとの比較)
3. [アーキテクチャとトポロジ](#アーキテクチャとトポロジ)
4. [リポジトリ構成](#リポジトリ構成)
5. [パイプラインとライフサイクル詳細](#パイプラインとライフサイクル詳細)
6. [セキュリティモデルと多層防御](#セキュリティモデルと多層防御)
7. [KEP-3659 ApplySet とラベル・アノテーション仕様](#kep-3659-applyset-とラベルアノテーション仕様)
8. [固定ターゲット（`examples/app-operator`）と検証マトリクス](#固定ターゲットexamplesapp-operatorと検証マトリクス)
9. [クイックスタートと CLI リファレンス](#クイックスタートと-cli-リファレンス)
10. [CI パイプライン連携例](#ci-パイプライン連携例)
11. [非対象（Non-goals）](#非対象non-goals)

---

## 背景（Why `kube-apislice`?）

AI による PR 作成速度の増加に伴い、Kubernetes Controller / Operator 開発では **「実クラスタでの PR 動作確認」がボトルネック** になりがちです。

- 同じ CRD / 同じ Controller は同一クラスタ上で複数バージョンを同時に動かしにくい。
- かといって PR ごとにクラスタを増設すると、コンピューティングリソースも立ち上げ時間も重い。
- 特に **マルチテナント基盤**（`hoge-system` の Controller が複数のユーザー Namespace を監視し、必要に応じてランタイム Namespace やリソース群を動的作成する構成）では、PR ワークロードを **単一の Namespace に押し込むだけでは本番と同じ境界・権限・ポリシーが再現できない**。
- さらに CRD の schema / validation / version を変更する PR では、Controller イメージだけ入れ替えても共有 CRD は変化しない。

`kube-apislice` は **「共有クラスタを複製せず、PR の変更を成立させるのに必要な API 依存の境界だけを切り出して並行配置し、変えなくてよい周辺は共有側につないで E2E し、片付けまで責任を持つ」** というアプローチでこれを解きます。

---

## 設計判断と他アプローチとの比較

### なぜ Version 分離（`hoge/v1` → `hoge/pr-v123`）ではなく API Group 分離（`pr-123.hoge/v1`）なのか

直感的には `apiVersion` の Version 部分だけを変えたくなりますが、**Kubernetes API Server の仕様上、Version を分けても Reconcile 対象は分離されません**。

| 観点 | Version 分離 (`hoge/pr-v123`) | API Group 分離 (`pr-123.hoge/v1`) |
|---|---|---|
| CRD / etcd 空間 | **同一の 1 個の CRD・同一 etcd キー空間** に同居 | **別 CRD・別 etcd キー空間** に完全分離 |
| `main` Controller からの見え方 | API Server が `storageVersion` から自動変換して返すため、**PR の CR が `main` にも見えてしまい両方から Reconcile されて衝突** | `main` とは別 GVK のため **相互に一切見えない** |
| CRD 更新の競合 | 複数 PR が同じ CRD の `spec.versions` / `storedVersions` を書き合う | PR ごとに独立した CRD のため **競合しない** |
| 削除安全性 | 誤って `spec.versions` から消すと既存データや他 PR に影響 | CR と動的ランタイム NS の撤去後に PR CRD ごと安全に削除 |

### 方式選択マトリクス

| 検証したい変更・要件 | 推奨方式 | 強み | 制約・注意点 |
|---|---|---|---|
| CRD 変更あり ＋ 共有ステージング周辺と連携 ＋ 複数 NS / 動的 NS 作成 ＋ 大量 PR 並行 | **`kube-apislice`（API Group 分離）** | 最小リソースで実クラスタの Namespace 境界・共有ポリシー・周辺 Controller をそのまま利用可能 | API 依存箇所の書き換え・再ビルド・二重監査が必要 |
| CRD は不変で Controller のロジックだけ変更 | **`controller-sharding` 型（共有 CRD ＋ ラベル分離）** | コード・CRD 書き換え不要で最軽量。複数 NS 横断もそのまま動作 | CRD schema / validation 変更には使えない。`main` 側に PR ラベル除外条件が必要 |
| 後方互換な任意フィールド追加のみ | 共有 CRD の expand / contract | 並行 API group を作らずに済む | 共有スキーマ変更のため、互換性・並行 PR・縮退をプラットフォーム側で厳密に管理できる場合に限る |
| ホスト共有周辺への依存が薄く、自チーム完結で動かしたい | **`vCluster`** | **書き換えゼロ** で PR の CRD / Kustomize をそのまま適用可能 | Single-NS Sync ではホスト側 NS 境界（`NetworkPolicy` / `ResourceQuota` / VAP 等）がフラット化される。Multi-NS Sync でもホスト側周辺とは別 API Server のまま |
| 元の GVK に固定された周辺まで再現が必要、または **信頼できない PR コード** を動かす | **専用クラスタ等の別環境** | 完全な隔離・セキュリティ境界 | コスト・起動時間が大きい（`kube-apislice` の対象外） |

> **Note:** 名称に `shard`（`apishard`）ではなく `slice`（`apislice`）を採用したのは、分散システム文脈で `shard` が「同一ロジックの水平スケール・負荷分散」を強く連想させる一方、`slice` は「共有環境から縦割りの 1 切れ（vertical slice）を切り出して差し込み、終わったら抜く」という本ツールの実態に一致するためです。

---

## アーキテクチャとトポロジ

```mermaid
flowchart LR
  subgraph Platform["apislice CLI (Platform-Managed)"]
    direction TB
    RW["Rewrite (Go AST + markers)<br/>+ controller-gen"]
    DA["DiffAudit<br/>(inverse-normalize)"]
    GR["Guardrails<br/>(RBAC / Webhook / CRD / NS)"]
    RA["ResidualAudit<br/>(independent scan)"]
    LC["Lifecycle & ApplySet<br/>(apply / wait / prune / delete)"]
    RW --> DA --> GR --> RA --> LC
  end

  subgraph Cluster["Shared Multi-Tenant Cluster (kind for E2E)"]
    subgraph Shared["Un-duplicated Shared Staging"]
      VAP["ValidatingAdmissionPolicy<br/>(staging-deployment-policy)"]
      SPC["staging-policy-controller<br/>(Service -> NetworkPolicy)"]
      FENCE["5 Platform VAPs<br/>(routing-label / namespace / workload / gc-guard / state-guard)"]
    end

    Main["main (workloads.example.io)<br/>app-system -> team-alpha, team-beta<br/>-> payments-rt"]
    PRA["PR-A (pr-a.workloads.example.io)<br/>as-pr-a-system -> as-pr-a-team-alpha/beta<br/>-> as-pr-a-payments-rt"]
    PRB["PR-B (pr-b.workloads.example.io)<br/>as-pr-b-system -> as-pr-b-team-alpha/beta<br/>-> as-pr-b-payments-rt"]
  end

  Platform -->|"KEP-3659 ApplySet"| PRA
  Platform -->|"KEP-3659 ApplySet"| PRB
  Main -->|"standard Deployment / Service"| Shared
  PRA -->|"standard Deployment / Service"| Shared
  PRB -->|"standard Deployment / Service"| Shared
```

### 共有クラスタ上の Namespace トポロジ

```text
共有ステージングクラスタ
├── apislice-system                 # 各スライスの ApplySet 親 ConfigMap / 状態・停止診断記録
├── staging-system                  # 複製しない共有 staging-policy-controller
│
├── app-system                      # main Control Plane (workloads.example.io/v1alpha1)
├── team-alpha / team-beta          # main 用テナント Namespace (apislice.sh05.dev/main-tenant=true)
├── payments-rt                     # main Controller が動的作成したランタイム Namespace
│
├── as-pr-a-system                  # PR-A Control Plane (pr-a.workloads.example.io/v1alpha1)
├── as-pr-a-team-alpha              # PR-A テナント Namespace (ApplySet メンバー)
├── as-pr-a-team-beta               # PR-A テナント Namespace (ApplySet メンバー)
├── as-pr-a-payments-rt             # PR-A Controller が動的作成したランタイム Namespace
└── as-pr-a-rt-team-beta-billing    # PR-A Controller が別テナント CR から自動命名したランタイム Namespace
```

---

## リポジトリ構成

| パス | 責務 |
|---|---|
| [`cmd/apislice/main.go`](cmd/apislice/main.go) | プラットフォーム CLI（分割ファイル群: `cmd_lifecycle.go` / `cmd_ops.go` / `cmd_proxy.go` / `completion.go`。全 16 サブコマンド: `render` / `diff` / `apply` / `wait` / `status` / `list` / `delete` / `gc` / `extend` / `logs` / `doctor` / `init` / `apiproxy` / `inject-proxy` / `completion` / `version`） |
| [`cmd/apislice-operator/main.go`](cmd/apislice-operator/main.go) | `apislice-system` 内の `PreviewSlice` CRD を監視・Reconcile するインクラスタ Platform Operator（`:8080/metrics` 公開、`-version` 対応） |
| [`cmd/staging-policy-controller/main.go`](cmd/staging-policy-controller/main.go) | 複製しない共有ステージング Controller（`staging.example.io/expose=true` な `Service` から `NetworkPolicy` を生成・注釈） |
| [`api/v1alpha1/previewslice_types.go`](api/v1alpha1/previewslice_types.go) | `platform.apislice.sh05.dev/v1alpha1` `PreviewSlice` CRD 型定義 |
| [`internal/config/target.go`](internal/config/target.go) | `apislice.yaml` 契約（レガシー `preview-target.yaml` フォールバック対応）、複数 CRD・Kustomize 設定、`operator` カスタム名、`extraAllowedResources` 追加 RBAC allowlist、ID / テナント名検証 |
| [`internal/config/mode.go`](internal/config/mode.go) | `--mode=auto|group|shard` 判定（`--base-source` / `--base-ref` の API/CRD 差分検出、未指定時は安全側 `group`） |
| [`internal/applyset/applyset.go`](internal/applyset/applyset.go) | KEP-3659 ApplySet ID 計算、親・メンバーの標準ラベル/アノテーション生成、差分 prune 用 `DiffRemoved` |
| [`internal/rewrite/rewrite.go`](internal/rewrite/rewrite.go) | Baseline / Output 複製、`api/...` 展開、Go AST ＋ kubebuilder marker ＋ サンプル ＋ Kustomize YAML 書き換え、2 段階 `controller-gen` 再生成 |
| [`internal/rewrite/audit.go`](internal/rewrite/audit.go) | 逆正規化による意図しない差分検査（`DiffAudit`）と、複数 CRD・Mutating/Validating Webhook 対応の独立残留検査（`ResidualAudit`） |
| [`internal/certs/tls.go`](internal/certs/tls.go) | スライス専用の自己署名 CA ＋ サーバ TLS 証明書生成（ECDSA P-256、`--cert-ttl` / スライス TTL 連動自動決定、`NotAfter` 記録、有効期限残量監視による自動ローテーション） |
| [`internal/manifest/kustomize.go`](internal/manifest/kustomize.go) | `kustomize build`（または `kubectl kustomize` フォールバック）によるオーバーレイレンダリング |
| [`internal/manifest/bundle.go`](internal/manifest/bundle.go) | マルチテナント `Bundle` 構築と分割ファイル群（`artifacts.go` / `deployment.go` / `webhooks.go` / `main_bundle.go`） |
| [`internal/manifest/previewslice.go`](internal/manifest/previewslice.go) | 低権限 CI 提出向けの `BundleConfigMap` ＋ `PreviewSlice` CR 生成（TLS Secret 非同梱、`--emit-cr` 出力） |
| [`internal/operator/reconciler.go`](internal/operator/reconciler.go) | `PreviewSliceReconciler`（ゼロトラスト guardrail 再検証・TLS 自動発行/ローテーション・`DeleteStalled` 自動リキュー・TTL 期限削除・Prometheus メトリクス `metrics.go`） |
| [`internal/doctor/doctor.go`](internal/doctor/doctor.go) | `apislice doctor` プリフライト診断（オフラインツール・契約・クラスタ VAP・Operator 状態チェック） |
| [`internal/initcfg/init.go`](internal/initcfg/init.go) | `apislice init`（`config/crd/bases`・Kustomize・Go 参照ファイルから `apislice.yaml` 自動生成） |
| [`internal/guardrail/validate.go`](internal/guardrail/validate.go) | 適用前の静的ガードレール検査（Namespace 境界、ApplySet ラベル、複数 CRD・conversion webhook 制約、strict RBAC allowlist、`extraAllowedResources`、`shard` 時の CRD 所有禁止・`objectSelector` 強制） |
| [`internal/build/image.go`](internal/build/image.go) | Docker アーキテクチャ自動判定、静的 Linux クロスビルド、`docker build`、`kind load` |
| [`internal/state/record.go`](internal/state/record.go) | `PreviewRecord` の JSON 永続化（KEP-3659 親 ConfigMap）、複数 `CRDRecord`、`Mode`、`CreatedAt`/`TTL`/`CertExpiresAt`、`state.List`、`VerificationScope`、`StallDiagnostics` |
| [`internal/kube/client.go`](internal/kube/client.go) | 明示的な `--kubeconfig` / `--context` または in-cluster config を受ける typed / apiextensions / dynamic クライアント初期化 |
| [`internal/kube/apply.go`](internal/kube/apply.go) | 順序付き Apply（複数 CRD・Validating/Mutating Webhook）、KEP-3659 ApplySet 差分 prune（ライブ CR 残存時は拒否）、非ブロッキング `CheckReady` と全 CRD（＋ conversion 有効時は非 storage version）向け 4 段階 `Wait` |
| [`internal/kube/delete.go`](internal/kube/delete.go) | 2 段階・7 ステージの順序付き撤去（`shard` 時は `preview-id` ラベル限定 CR 削除＆共有 CRD 保護）、残留 CR / ランタイム NS 検出時の `*StallError` と診断保存 |
| [`internal/kube/gc.go`](internal/kube/gc.go) | 期限切れ・`DeleteStalled` スライスの検知・回収（`--dry-run`・個別 `rec.TTL` 優先・`--metrics-file` Prometheus メトリクス出力・`--webhook-url` アラート通知） |
| [`internal/report/markdown.go`](internal/report/markdown.go) | PR コメント・Step Summary 向け Markdown 出力（sticky marker・CRD 表・証明書期限・`list` 一覧・停止警告・GC レポート） |
| [`internal/version/version.go`](internal/version/version.go) | ビルド情報（`Version` / `Commit` / `Date` / `GoVersion`） |
| [`charts/kube-apislice/`](charts/kube-apislice/) | 本番向け Helm Chart（5 種 VAP・Operator・`--leader-elect`・`allowedProxyImages`・`createNamespace: false`・PDB `maxUnavailable`・metrics Service / `ServiceMonitor`・CI submitter・GC CronJob） |
| [`schemas/apislice.schema.json`](schemas/apislice.schema.json) | `apislice.yaml` 用 JSON Schema（Draft 2020-12、VS Code / Neovim 補完対応） |
| [`docs/onboarding.ja.md`](docs/onboarding.ja.md) / [`docs/onboarding.md`](docs/onboarding.md) | 既存 Kubebuilder / Operator SDK プロジェクトへの 5 分導入ガイド（日本語 / 英語） |
| [`docs/threat-model.ja.md`](docs/threat-model.ja.md) / [`docs/threat-model.md`](docs/threat-model.md) | 脅威モデルと 13 シナリオ多層防御マトリクス（日本語 / 英語、VAP 自己評価免除明記） |
| [`docs/codebase-guide.ja.md`](docs/codebase-guide.ja.md) / [`docs/codebase-guide.md`](docs/codebase-guide.md) | リポジトリの歩き方・コードの読み方（日本語 / 英語、Mermaid 図・15 パッケージマップ・`v0.1.0` レビュー急所） |
| [`deploy/base/`](deploy/base/) | 共通基盤 Kustomize（`Namespace/apislice-system`・`SA/apislice-platform`・5 種のプラットフォーム VAP）とルート [`deploy/kustomization.yaml`](deploy/kustomization.yaml)（本番統合スタック） |
| [`deploy/operator/`](deploy/operator/) | `PreviewSlice` CRD、`manager.yaml`（`:8080/metrics`・`:v0.1.0`・`--proxy-image`）、`ci-submitter-rbac.yaml`、`kustomization.yaml`（`../base` 参照） |
| [`deploy/platform/gc-cronjob.yaml`](deploy/platform/gc-cronjob.yaml) | `apislice-system/apislice-gc` CronJob・RBAC マニフェスト（`kustomization.yaml` は `../base` 参照） |
| [`deploy/platform/Dockerfile.apislice`](deploy/platform/Dockerfile.apislice) | GC CronJob 等で使う `apislice` 最小コンテナイメージ定義（`gcr.io/distroless/static-debian12:nonroot` digest 固定・CA 証明書同梱・マルチアーキ `ARG TARGETARCH` 対応） |
| [`.github/release.yml`](.github/release.yml) | 自動リリースノート生成のラベルカテゴリ定義 |
| [`deploy/staging/`](deploy/staging/) | ステージングデモ環境（`../base` 参照・デモ Namespace・共有ステージング VAP・共有 `staging-policy-controller`） |
| [`.github/renovate.json`](.github/renovate.json) | Renovate 設定（`go.mod` / `examples/app-operator/go.mod` / Actions / `Makefile` `controller-gen` / `ci.yaml` `KUSTOMIZE_VERSION`、`osvVulnerabilityAlerts`、`minimumReleaseAge`、`gomodTidy`） |
| [`.github/workflows/ci.yaml`](.github/workflows/ci.yaml) | リポジトリ本体 CI（`permissions: {}`・checksum 検証付き kustomize 導入・`make test && make build`・分離 `kind` E2E） |
| [`.github/workflows/security.yaml`](.github/workflows/security.yaml) | 脆弱性・静的解析ワークフロー（`govulncheck` / Trivy / CodeQL / OpenSSF Scorecard） |
| [`.github/workflows/release.yaml`](.github/workflows/release.yaml) | `v*` タグでのバイナリ配布（`linux/{amd64,arm64}` + `darwin/{amd64,arm64}`）・SHA-256 `checksums.txt`・Trivy イメージスキャン・マルチアーキ（`linux/amd64,linux/arm64`）GHCR 公開・自動リリースノート・SLSA 来歴証明（`actions/attest@v4`） |
| [`.github/workflows/apislice-preview.yaml`](.github/workflows/apislice-preview.yaml) | 再利用可能 GitHub Actions ワークフロー（`workflow_call`、分離 kubeconfig・sticky PR コメント upsert） |
| [`.github/workflows/pages.yaml`](.github/workflows/pages.yaml) | ゼロ依存バイリンガル製品サイト（`https://apislice.sh05.dev/`）の GitHub Pages デプロイワークフロー |
| [`website/`](website/) | ゼロ依存の静的製品 Web サイト（HTML/CSS/JS/SVG、日英切替・ダーク/ライト切替・インタラクティブ構成図・`CNAME`） |
| [`.golangci.yml`](.golangci.yml) | `golangci-lint` v2 設定（`standard` + `bodyclose` / `misspell` / `nilerr`） |
| [`.github/ISSUE_TEMPLATE/`](.github/ISSUE_TEMPLATE/) | GitHub Issue Form（`config.yml` / `bug_report.yml` / `feature_request.yml`） |
| [`.github/PULL_REQUEST_TEMPLATE.md`](.github/PULL_REQUEST_TEMPLATE.md) | Pull Request テンプレート（検証チェックリスト付き） |
| [`CONTRIBUTING.ja.md`](CONTRIBUTING.ja.md) / [`CONTRIBUTING.md`](CONTRIBUTING.md) | コントリビューションガイド（日本語 / 英語、3 Go モジュール・バイリンガル同期方針） |
| [`CODE_OF_CONDUCT.ja.md`](CODE_OF_CONDUCT.ja.md) / [`CODE_OF_CONDUCT.md`](CODE_OF_CONDUCT.md) | Contributor Covenant v2.1 行動規範（日本語 / 英語） |
| [`SECURITY.ja.md`](SECURITY.ja.md) / [`SECURITY.md`](SECURITY.md) | OSS 向けセキュリティポリシー（日本語 / 英語、5 種 VAP・Private Vulnerability Reporting） |
| [`examples/app-operator/`](examples/app-operator/) | 固定検証ターゲット（CRD 2 種: `AppWorkload` / `AppRoute`、Webhook 2 種、Kustomize overlay `config/apislice`、`apislice.yaml`） |
| [`examples/vanilla-operator/`](examples/vanilla-operator/) | **プロダクション Go コード変更ゼロ** の標準 Kubebuilder 風 Operator（`Widget` CRD・Webhook なし・`apislice apiproxy` 連携検証用） |
| [`e2e/e2e_test.go`](e2e/e2e_test.go) | 分離 `kind` クラスタ上で Proof #1〜#11（複数 CRD・Kustomize・ApplySet prune・VAP impersonation・自動 sharding・conversion webhook & 削除時 backend 維持・GC CronJob & Markdown・`PreviewSlice` CRD & `apislice-operator`・Helm Chart 実 API Server SSA dry-run 検証・`vanilla-operator` の `group`/`shard` 両モード無改造動作・`PreviewSlice` + `apiProxy` + `NetworkPolicy` + `logs --container` + `status --from-previewslice --events`）を自動検証する E2E テスト |
| [`e2e/fixtures/`](e2e/fixtures/) | `demo-app`（最小 HTTP サーバ）および `pr-a.patch` / `pr-b.patch` / `pr-shard.patch` / `pr-conv.patch` |

---

## パイプラインとライフサイクル詳細

### 1. `render` / `apply` パイプライン

1. **ID・設定検証**:
   - `--id` は DNS-1123 ラベル（**1〜20 文字**、`main` / `system` / `default` 予約）に制限し、`as-<id>-<name>` が 63 文字以内に収まるよう保証します。
   - `--tenant-namespaces` の各要素は DNS-1123 ラベル（**1〜24 文字**、`system` 予約）に制限します（デフォルト: `team-alpha,team-beta`）。
2. **書き換えと再生成 (`internal/rewrite/rewrite.go`)**:
   - 差分がないファイルも含めて `SourceDir` を `baseline` と `rewritten` の 2 箇所へ複製し、まず `baseline` 側で `controller-gen`（`object` / `crd` / `rbac` / `webhook`）を実行します。
   - `rewritten` 側の `goReferenceFiles` を `go/parser` で検証したうえで、`schema.GroupVersion{Group: ...}` の文字列リテラルおよび kubebuilder コメントマーカー（`+groupName=`, `+kubebuilder:rbac:`, `+kubebuilder:webhook:` と hyphenated 形式 `workloads-example-io`）を `pr-<id>.workloads.example.io` 系へ書き換え、再度 AST 検証します。
   - `config/samples/*.yaml` の `apiVersion` を書き換え、旧 CRD ファイル `<baseGroup>_<plural>.yaml` を削除し、`controller-gen` を再実行します。
3. **`DiffAudit`（逆正規化差分検査）**:
   - `rewritten` の全ファイル中の `targetGroup` / `targetGroupDashed` を `baseGroup` / `baseGroupDashed` へ逆置換し、`baseline` と **byte-for-byte 完全一致** するか検査します。
   - 想定外のファイル追加・削除や置換件数 0（no-op）も失敗として停止します。
4. **専用 TLS 証明書生成 (`internal/certs/tls.go`)**:
   - スライスごとに ECDSA P-256 の CA およびサーバ証明書を生成します。有効期限は `--cert-ttl` で指定でき、未指定時は `--ttl` ＋ 6h バッファ（最低 24h）で自動決定されます。証明書の期限は `PreviewRecord.certExpiresAt`（および `PreviewSlice.status.certExpiresAt`）へ記録され、`apislice-operator` は有効期限残量が閾値を下回ると自動ローテーションします。
   - SAN は `<svc>.<systemNS>.svc` と `<svc>.<systemNS>.svc.cluster.local`。
   - Deployment の Pod Template に `apislice.sh05.dev/tls-sha256` アノテーションを埋め込むため、再 `apply` 時に証明書がローテーションすると **自動で Pod ロールアウトが発生** します。
5. **`Bundle` 構築と `guardrail.ValidateBundle`**:
   - System NS (`as-<id>-system`)・Tenant NS 群 (`as-<id>-<tenant>`)・CRD・Secret・SA・ClusterRole/Binding・Deployment・Service・Webhook を合成し、全オブジェクトへ KEP-3659 ApplySet メンバーラベルを付与します。
   - 適用前に [guardrail/validate.go](internal/guardrail/validate.go) で全制約を検査します。
6. **`ResidualAudit`（独立した残留検査）**:
   - `DiffAudit` だけでは未変換の参照箇所を検出できないため、別途 **全 Go / YAML ファイル（`apislice.yaml` / `preview-target.yaml` 除く）およびレンダリング済み全マニフェスト** を検査します。
   - 構造化チェック（CRD `spec.group` / `metadata.name`、RBAC `rules[*].apiGroups`、Webhook `name` / `path` / `rules[*].apiGroups`、Sample CR `apiVersion`）と、テキスト行スキャン（`targetGroup` をマスクしたうえで `baseGroup` / `baseGroupDashed` を検出、`sharedContractAllowlist` を考慮）の二重で実施します。
7. **ビルド・ロード・Apply・自動 Prune (`internal/build`, `internal/kube/apply.go`)**:
   - Docker デーモンのアーキテクチャ（`arm64` / `amd64`）に合わせて `CGO_ENABLED=0 GOOS=linux` で静的ビルドし、`docker build`（＋指定時は `kind load`）を実行します。
   - 適用順序: `apislice-system` → 親 `PreviewRecord` (`Applying`) → `SystemNamespace` → 各 `TenantNamespace` → TLS `Secret` → `CRD` → `ServiceAccount` → `ClusterRole` → `ClusterRoleBinding` → `Deployment` → `Service` → `ValidatingWebhookConfiguration`。
   - 前回の `PreviewRecord` と比較し、`applyset.DiffRemoved` に出たメンバー（例: `--tenant-namespaces` から外したテナント Namespace）を自動 prune します。その際、所有ラベル検証に加え **対象テナント Namespace にライブのプレビュー CR が残っていれば prune を拒否** します。

### 2. `wait` の 4 段階疎通確認

1. **CRD `Established == True`**
2. **Deployment 完全ロールアウト**: `Available == True` かつ `ObservedGeneration >= Generation` かつ `UpdatedReplicas == ReadyReplicas == Replicas == desired`（TLS ローテーション中の旧 Pod を誤検知しない）
3. **Webhook `EndpointSlice` Ready**: 対象 Service に Ready エンドポイントが 1 つ以上存在
4. **Tenant Namespace での `DryRun=All` プローブ CR 作成**: 実際の `namespaceSelector` 経由で API Server → CRD schema → Validating Webhook（TLS 含む）の疎通を証明してから `PhaseReady` に遷移

### 3. `delete` の 2 段階・7 ステージ順序制御

CI から見た契約は **`apply / wait / delete`** です。CR や動的作成ランタイム Namespace の後始末が終わらないうちに Controller・Webhook・CRD を消すと孤立リソースや外部資源リークが起きるため、以下の順序を厳守します。

| ステージ | `PreviewRecord.Phase` | 処理内容 |
|---|---|---|
| 1 | `DeletingCRs` | 全 Namespace から `<targetGroup>/<version>/<plural>` の全 CR を取得して削除要求。**Controller / Webhook / RBAC / TLS Secret / CRD / System NS / Tenant NS はすべて維持** |
| 2 | `WaitingCRDeletion` | **CR 残数 0** かつ **Controller 作成ランタイム Namespace（`created-by=preview-controller`）残数 0** まで待機。タイムアウト時は `DeleteStalled` と詳細診断を保存し、**後続リソースを一切削除せず `*StallError` で非ゼロ終了** |
| 3 | `DeletingWebhook` | `apislice.sh05.dev/preview-id` と `applyset.kubernetes.io/part-of` を検証したうえで `ValidatingWebhookConfiguration` を削除 |
| 4 | `DeletingWorkload` | `Deployment` → `Service` → TLS `Secret` → `ClusterRoleBinding` → `ClusterRole` → `ServiceAccount` を削除 |
| 5 | `DeletingCRD` | 所有ラベルを検証したうえで CRD を削除し、`NotFound` まで待機 |
| 6 | `DeletingNamespace` | 所有ラベルを検証したうえで全 Tenant NS ＋ System NS を削除し、すべて `NotFound` まで待機 |
| 7 | （完了） | `--keep-record` 未指定なら `apislice-system/apislice-<id>` 親 ConfigMap を削除 |

#### `delete --json` 停止時（`DeleteStalled`）の診断出力イメージ

```json
{
  "previewID": "pr-a",
  "phase": "DeleteStalled",
  "stallDiagnostics": {
    "stalledPhase": "WaitingCRDeletion",
    "reason": "1 CR(s) and 1 managed runtime namespace(s) remained after waiting for finalizer cleanup",
    "remainingCRs": [
      {
        "namespace": "as-pr-a-team-beta",
        "name": "stuck-app",
        "deletionTimestamp": "2026-12-28T04:24:10Z",
        "finalizers": ["appworkload.pr-a.workloads.example.io/finalizer"],
        "statusPhase": "Terminating",
        "statusMessage": "cleanup blocked by annotation appworkload.preview/hold-finalizer=true"
      }
    ],
    "remainingManagedNamespaces": ["as-pr-a-rt-team-beta-stuck-app"],
    "controllerPods": [
      {
        "namespace": "as-pr-a-system",
        "name": "app-operator-xxxxxxxxxx-xxxxx",
        "phase": "Running",
        "ready": true
      }
    ]
  }
}
```

---

## セキュリティモデルと多層防御

`kube-apislice` は共有クラスタの変更権限を PR ワークロードに渡さず、**静的 guardrail ＋ RBAC allowlist ＋ 5 種の `ValidatingAdmissionPolicy`** で多層に閉じ込めます。

### 1. RBAC Allowlist（`internal/guardrail/validate.go`）

| 区分 | API Group | Resource | 扱い |
|---|---|---|---|
| 許可 | `<targetGroup>`（例: `pr-a.workloads.example.io`） | `<plural>`, `<plural>/status`, `<plural>/finalizers` | 許可（verbs に `*` 禁止） |
| 許可 | `""` (core) | `namespaces`, `services`, `configmaps`, `resourcequotas`, `events` | 許可（実変更は下記 VAP で `as-<id>-*` に限定） |
| 許可 | `apps` | `deployments` | 許可（実変更は下記 VAP で `as-<id>-*` に限定） |
| 許可 | `coordination.k8s.io` | `leases` | 許可（実変更は下記 VAP で自 `system` NS に限定） |
| 追加許可（任意） | `apislice.yaml` の `extraAllowedResources` 指定分 | 宣言された非禁止リソース | 許可（禁止 API Group、`group` モード時の `<baseGroup>`、`secrets`、`*` は上書き不可） |
| 明示拒否 | `apiextensions.k8s.io`, `admissionregistration.k8s.io`, `rbac.authorization.k8s.io`, `certificates.k8s.io`, `apiregistration.k8s.io`, `authentication.k8s.io`, `authorization.k8s.io`, `flowcontrol.apiserver.k8s.io`, `node.k8s.io`, `scheduling.k8s.io`, `storage.k8s.io`, `*`, `<baseGroup>`（`group` モード時） | すべて | **拒否** |
| 明示拒否 | `""` / 任意 | `secrets`, `*`, `serviceaccounts` (core), `nodes` (core), `nodes/status` (core), `persistentvolumes` (core), `*/token`, `*/exec`, `*/attach`, `*/portforward`, `*/proxy`, `*/finalize` | **拒否** |
| Subject 制限 | `ClusterRoleBinding` | — | `as-<id>-system` 内の `ServiceAccount` のみ許可 |

### 2. 5 種のプラットフォーム `ValidatingAdmissionPolicy`（[`deploy/base/vaps.yaml`](deploy/base/vaps.yaml)）

| Policy 名 | 対象 | 目的・制約 |
|---|---|---|
| `apislice-routing-label-guard` | `namespaces` (`CREATE`, `UPDATE`) | `apislice.sh05.dev/preview-id` ラベルの追加・変更・削除をプラットフォーム管理者（`system:masters`, `kubeadm:cluster-admins`, `system:serviceaccount:apislice-system:apislice-platform`）に限定。例外は preview controller SA（`system:serviceaccount:as-<id>-system:*` — `apislice.yaml` のカスタム SA 名にも対応）が自身の `as-<id>-*`（`as-<id>-system` 除外）へ `preview-id=<id>` かつ `created-by=preview-controller` 付きで操作する場合のみ |
| `apislice-namespace-fencing` | `namespaces` (`CREATE`, `UPDATE`, `DELETE`) | `as-*-system` 配下の SA に対し、操作対象 Namespace が自身の `as-<id>-*`（`as-<id>-system` 除外）であることを強制。`CREATE`/`UPDATE` では必須ラベルを要求し、`UPDATE`/`DELETE` では `oldObject` にも `created-by=preview-controller` を要求 |
| `apislice-workload-fencing` | `Namespaced` 全リソース・サブリソース `resources: ["*/*"]` (`CREATE`, `UPDATE`, `DELETE`) | `as-*-system` 配下の SA による変更を自身の `as-<id>-*` Namespace 配下に限定し、自身の `system` NS 内は `request.subResource == ''` の `events` / `coordination.k8s.io/leases` のみ許可 |
| `apislice-platform-gc-guard` | `namespaces`, `services`, `secrets`, `serviceaccounts`, `configmaps`, `pods`, `persistentvolumes`, `nodes`, `deployments`, `statefulsets`, `daemonsets`, `replicasets`, `networkpolicies`, `ingresses`, `customresourcedefinitions`, `validatingwebhookconfigurations`, `mutatingwebhookconfigurations`, `clusterroles`, `clusterrolebindings`, `roles`, `rolebindings`, `cert-manager.io/certificates` (`DELETE`) | `apislice-platform` による DELETE を `apislice.sh05.dev/preview-id` かつ `managed-by=apislice`（または `created-by=preview-controller`）ラベル付きリソースのみに厳格制限（VAP 自体の削除保護は K8s の自己評価免除のため RBAC で担保） |
| `apislice-state-guard` | プラットフォーム Namespace 内 `configmaps` (`CREATE`, `UPDATE`, `DELETE`) | 非管理者による `apislice-*`（`PreviewRecord`）改ざん・削除を拒否し、`apislice-bundle-*` のみ許可 |

### 3. Validating Webhook の厳格化仕様

プラットフォームが生成・検証する `ValidatingWebhookConfiguration` は以下を必須とします。

- `rules[*].apiGroups`: `[<targetGroup>]` のみ（`<baseGroup>` や `*` を禁止）
- `namespaceSelector.matchLabels`: `apislice.sh05.dev/preview-id: <id>`
- `failurePolicy`: `Fail`
- `timeoutSeconds`: `5`（guardrail は `1..10` のみ許容）
- `sideEffects`: `None`
- `matchPolicy`: `Exact`
- `admissionReviewVersions`: `v1` を含むこと
- `clientConfig.service.namespace`: `as-<id>-system`（`port: 443` → Pod `9443`）
- `clientConfig.caBundle`: 非空

### 4. 検証できる範囲（`verifiedAgainstStaging`）と対象外（`outOfScope`）

`apislice wait` および `apislice status` は以下を明示出力します。

- **`verifiedAgainstStaging`（実ステージング同等に検証できるもの）**
  - Controller が動的作成したランタイム Namespace には `staging.example.io/workload-namespace=true` が付与され、共有ステージングのポリシー評価対象になる
  - ランタイム Namespace 内の標準 `apps/v1 Deployment` が、共有ステージングの `ValidatingAdmissionPolicy` で検証される
  - ランタイム Namespace 内の標準 `v1 Service` が、未複製の `staging-policy-controller` により `NetworkPolicy` へ reconcile される
  - preview controller の Namespace・ワークロード変更が VAP で自身の `as-<id>-*` プレフィックスに制限される
- **`outOfScope`（検証対象外）**
  - 元の GVK（例: `workloads.example.io/v1alpha1 AppWorkload`）を直接 watch している共有コンポーネントには、別 API group の PR CR は見えない
  - **信頼できない PR コードの実行**（共有クラスタ上の API 分離方式はセキュリティサンドボックスではない）

---

## KEP-3659 ApplySet とラベル・アノテーション仕様

### 親オブジェクト（`apislice-system/apislice-<id>` ConfigMap）

| 種別 | キー | 値の例 |
|---|---|---|
| Label | `applyset.kubernetes.io/id` | `applyset-<43-char-base64url-sha256>-v1` |
| Label | `apislice.sh05.dev/preview-id` | `pr-a` |
| Label | `apislice.sh05.dev/managed-by` | `apislice` |
| Annotation | `applyset.kubernetes.io/tooling` | `apislice/v0.1` |
| Annotation | `applyset.kubernetes.io/contains-group-kinds` | `ClusterRole.rbac.authorization.k8s.io,ClusterRoleBinding.rbac.authorization.k8s.io,CustomResourceDefinition.apiextensions.k8s.io,Deployment.apps,Namespace,Secret,Service,ServiceAccount,ValidatingWebhookConfiguration.admissionregistration.k8s.io` |
| Annotation | `applyset.kubernetes.io/additional-namespaces` | `as-pr-a-system,as-pr-a-team-alpha,as-pr-a-team-beta` |
| Data | `record.json` | `PreviewRecord` JSON（所有一覧・フェーズ・`VerificationScope`・`StallDiagnostics`） |

### 主なラベル・アノテーション一覧

| キー | 付与対象 | 意味 |
|---|---|---|
| `applyset.kubernetes.io/part-of` | ApplySet 全メンバー | 親 ConfigMap の ApplySet ID への紐付け |
| `apislice.sh05.dev/preview-id` | スライス配下の全リソース・ランタイム NS | スライス識別子（Webhook `namespaceSelector` とキャッシュ分離のキー） |
| `apislice.sh05.dev/role` | System NS / Tenant NS | `system` または `tenant` |
| `apislice.sh05.dev/created-by` | Controller 作成ランタイム NS | `preview-controller` / `main-controller`（VAP と Stage 2 削除待機の判定キー） |
| `apislice.sh05.dev/owner-cr-namespace` / `owner-cr-name` / `owner-group` | ランタイム NS・配下資源・`ext-*` | cross-namespace `OwnerReference` の代替となるラベル所有情報 |
| `apislice.sh05.dev/main-tenant` | `team-alpha` / `team-beta` | `main` 用 Webhook の `namespaceSelector` 対象 |
| `apislice.sh05.dev/tls-sha256` | Operator Pod Template | TLS 証明書ローテーション時に自動ロールアウトさせるためのハッシュ |
| `staging.example.io/workload-namespace` | Tenant NS / ランタイム NS | 共有ステージング VAP と `staging-policy-controller` の適用対象マーク |
| `staging.example.io/managed-by` | Deployment / NetworkPolicy 等 | 共有ステージング VAP の必須ラベル・管理元識別 |
| `staging.example.io/expose` | Controller 作成 `Service` | `"true"` のとき共有 `staging-policy-controller` が `NetworkPolicy` を生成 |
| `staging.example.io/netpol-reconciled` / `reconciled-by` | `Service` | 共有 `staging-policy-controller` による処理完了マーク |

---

## 固定ターゲット（`examples/app-operator`）と検証マトリクス

Phase 1 で **`apislice.yaml` 契約** を導入し、単一 CRD 固定から「同一 API Group 配下の複数 CRD（`AppWorkload` + `AppRoute`）・複数 Webhook・Kustomize overlay（`config/apislice`）」および軽量ラベル sharding モード（`--mode=auto|group|shard`）へ一般化しました。旧 `preview-target.yaml` も後方互換で読み込めます。

### 1. `AppWorkload` (`workloads.example.io/v1alpha1`)

- **Spec**: `image`（必須）, `replicas`（default `1`, min `1`, max `10`）, `port`（default `8080`, `1..65535`）, `tier`（default `"staging"`, enum `dev;staging;prod`）, `runtimeNamespace`（任意）, `externalRef`（任意）
- **Status**: `observedGeneration`, `phase`（`Ready` / `PolicyBlocked` / `Terminating`）, `message`, `handledBy`, `apiGroup`, `runtimeNamespace`, `deploymentName`, `serviceName`, `quotaName`
- **Reconcile 動作**:
  - CR ごとにランタイム Namespace（`ManagedNamespacePrefix` ＋ `spec.runtimeNamespace`、未指定時は `rt-<論理tenantNS>-<crName>`）を作成
  - 配下に `ResourceQuota/workload-quota`（`pods: 10`）、`Deployment`（non-root / readOnlyRootFS）、`Service`（`staging.example.io/expose=true`）を配置
  - CR の Namespace に `OwnerReference` なしの模擬外部資源 `ConfigMap/ext-<name>` を作成（finalizer 実行の必須性を再現）
  - `ShouldReconcileCR` と `cache.ByObject` で、`main` は `apislice.sh05.dev/preview-id` ラベル付き CR と `as-*` 配下 CR を完全除外し、`shard` スライスは自身と一致する `preview-id` かつ `as-<id>-*` 配下の CR のみ処理
  - アノテーション `appworkload.preview/hold-finalizer: "true"` が付いている間は削除時に finalizer とランタイム Namespace を保持し、`DeleteStalled` を意図的に再現可能

### 2. `AppRoute` (`workloads.example.io/v1alpha1`)

- **Spec**: `workloadName`（必須）, `host`（必須、`.internal` 末尾は Webhook 拒否）, `pathPrefix`（default `"/"`、`/` 始まり必須）, `weight`（default `100`, `1..100`）
- **Status**: `observedGeneration`, `phase`, `message`, `handledBy`, `apiGroup`, `configMapName`, `shardMode`（`group` / `shard`）
- **Reconcile 動作**: CR と同一 Namespace に `OwnerReference` なしの `ConfigMap/route-<name>` を作成し、削除時は finalizer で回収

### PR フィクスチャ差分（`main` vs `PR-A` vs `PR-B` vs `PR-SHARD` vs `PR-CONV`）

| 項目 | `main` | `PR-A` ([`pr-a.patch`](e2e/fixtures/pr-a.patch)) | `PR-B` ([`pr-b.patch`](e2e/fixtures/pr-b.patch)) | `PR-SHARD` ([`pr-shard.patch`](e2e/fixtures/pr-shard.patch)) | `PR-CONV` ([`pr-conv.patch`](e2e/fixtures/pr-conv.patch)) |
|---|---|---|---|---|---|
| API/CRD 差分（`--mode=auto` 結果） | — | あり（`group`） | あり（`group`） | **なし（`shard`）** | あり（`group`） |
| CRD versions / storage / conversion | `v1alpha1` (`storage`) | `v1alpha1` (`storage`) | `v1alpha1` (`storage`) | `v1alpha1`（共有 CRD） | **`v1alpha1` + `v1beta1` (`storage`) + `/convert` Webhook** |
| `AppWorkload.spec.replicas` 上限（CRD schema） | `10` | **`3`** | `10` | `10`（共有 CRD） | `10`（`profile: high-availability` は Webhook で `>= 2` 必須） |
| `AppWorkload.spec.tier` enum（CRD schema） | `dev;staging;prod` | `dev;staging;prod` | **`dev;staging;prod;canary`** | `dev;staging;prod`（共有 CRD） | `dev;staging;prod` |
| `AppWorkload.spec.port < 1024`（Webhook） | 許可 | **拒否 (`PR-A`)** | 許可 | 許可 | 許可（`v1beta1` では `servicePort`） |
| `AppWorkload.spec.port == 9999`（Webhook） | 許可 | 許可 | 許可 | **拒否 (`PR-SHARD`)** | 許可 |
| `AppWorkload.spec.image` が `:latest`（Webhook） | 許可 | 許可 | **拒否 (`PR-B`)** | 許可 | 許可 |
| `AppWorkload.tier == canary && port < 8000`（Webhook） | （schema 拒否） | （schema 拒否） | **拒否 (`PR-B`)** | （schema 拒否） | （schema 拒否） |
| `AppRoute.spec.weight > 50`（Webhook） | 許可 | **拒否 (`PR-A`)** | 許可 | 許可 | 許可 |
| `AppRoute.spec.host` が `.internal`（Webhook） | 拒否 | 拒否 | 拒否 | 拒否 | 拒否 |
| `AppWorkload.status.message` | `reconciled` | `reconciled` | `reconciled` | **`reconciled-by-pr-shard`** | `reconciled` |

### テストスイートで自動証明している内容

#### ユニットテスト（クラスタ不要、`make test`）
- `internal/config`: `apislice.yaml` 複数 CRD 読込、`operator` カスタム名と `extraAllowedResources`、レガシー `preview-target.yaml` フォールバック、重複 plural / 不正 storageVersion 拒否、`ResolveMode`（`base-source` / `base-ref` / 安全側 `group`）
- `internal/applyset`: KEP-3659 ID 形式・決定性、親アノテーション、`DiffRemoved`
- `internal/certs`: CA による `<svc>.<ns>.svc` / `.svc.cluster.local` 検証、`GenerateWebhookTLSWithTTL`・`EffectiveCertTTL`（`--ttl` ＋ 6h バッファ、最低 24h）
- `internal/manifest`: 複数 CRD + Kustomize overlay アノテーション注入、ApplySet ラベル、`group`/`shard` 両モードの `objectSelector` / `--shard-mode=true` / サンプルラベル付与、`pr-conv.patch` の `spec.conversion.webhook.clientConfig` 自動配線
- `internal/guardrail`: 全 26 ケースの拒否テスト（境界外/衝突 Tenant NS、元 group CRD、外部 URL / 境界外 / CA 欠落 / 不正 service・path・reviewVersion conversion webhook、複数 `storage: true`、禁止 API group、`secrets`、wildcard verb、Webhook 制約違反、`shard` 時の CRD 所有および `objectSelector` 欠落拒否、`extraAllowedResources` の禁止ルール非上書き）
- `internal/rewrite`: `base` / `pr-a` / `pr-b` / `pr-shard` / `pr-conv` の複数 CRD 書き換え＋二重監査、`DiffAudit` の意図しない変更検知、`ResidualAudit` の 5 箇所（Go / CRD / RBAC / Webhook / Test CR）残留検知
- `internal/kube`: 削除順序（CR → Webhook → Workload → CRD → Namespace → 親 CM）、`shard` 削除時の共有 CRD ＆ `main` CR 保護、CR＋ランタイム NS 残留時の `DeleteStalled`、ApplySet テナント NS の prune 成功・ライブ CR 存在時の拒否、`RunGC`（dry-run・TTL 判定・個別 `rec.TTL` 優先・`DeleteStalled` 独立再試行・`shard` GC 時の共有 CRD 保護・Prometheus メトリクス出力・Webhook アラート通知）
- `internal/operator`: `PreviewSliceReconciler`（正常系 `Applying`→`Ready`、改ざん `ClusterRole` の `secrets` 要求を `Phase=Failed` で拒否し Namespace 未作成、`DeleteStalled` 時の finalizer 維持と解除後の自動完了＆`BundleConfigMap` 削除、TTL 期限切れによる削除開始）
- `internal/report`: `FormatStatusMarkdown`（sticky marker・CRD 表・証明書期限・停止警告・`Conversion backend preserved`）・`FormatListMarkdown`・`FormatGCMarkdown`・`deploy/platform/gc-cronjob.yaml` / `.github/workflows/{apislice-preview,ci,release}.yaml`・`deploy/operator/{crd,manager,ci-submitter-rbac}` 構造検証
- `examples/app-operator/internal/controller`: `ShouldReconcileCR`（`main` の `preview-id` ＆ `as-*` 除外、`shard` の prefix ＆ `preview-id` 制限）

#### ライブ `kind` E2E（`make e2e`、`TestAPISliceMultiTenantE2E`）
- **Proof #1（複数 CRD・Kustomize overlay・ApplySet prune・多層防御）**:
  - `pr-a` を `--mode auto --base-source examples/app-operator`（`group` 自動選択）＋ 3 テナント NS で展開後、Kustomize overlay アノテーション（`apislice.example.io/kustomize-overlay: config/apislice`）反映、`team-gamma` の自動 prune、親 ConfigMap の KEP-3659 メタデータを確認
  - `SubjectAccessReview` と実 impersonation で RBAC および 5 種の VAP（`apislice-routing-label-guard`・`apislice-namespace-fencing`・`apislice-workload-fencing`・`apislice-platform-gc-guard`・`apislice-state-guard`）を確認
- **Proof #2（複数 CRD 並行動作・複数 Webhook マトリクス）**:
  - `main` の両 CRD（`appworkloads` / `approutes`）の `resourceVersion`・`spec` が無変更であることを確認
  - 同一の `spec.runtimeNamespace: "payments-rt"` で `main` / `PR-A` / `PR-B` を並行作成し、独立したランタイム NS・`ResourceQuota`・`Deployment`・`Service` と `AppRoute` の `ConfigMap/route-*` 生成を確認
  - `AppWorkload` 17 ケース ＋ `AppRoute` 5 ケースの schema + webhook 検証マトリクスを確認
- **Proof #3（共有ステージング連携・範囲明示）**:
  - 未複製の共有 `staging-policy-controller` が 4 つの動的作成ランタイム NS すべてに `NetworkPolicy` を生成し `Service` に注釈すること、`:forbidden` イメージの CR が `PolicyBlocked` になること、`apislice status --id pr-a --json` に `liveCRCountsByCRD` / `verifiedAgainstStaging` / `outOfScope` が出力されることを確認
- **Proof #4（停止診断・完全撤去・無影響継続）**:
  - `stuck-app`（`hold-finalizer=true`）で `apislice delete --id pr-a --timeout 10s --json` が非ゼロ終了し、両 CRD・Controller・Webhook・ClusterRole・Tenant NS が維持されること、解除後の `delete` で全リソースが `NotFound` になることを確認
- **Proof #5（`--mode=auto` による軽量ラベル sharding モード）**:
  - `pr-shard`（API/CRD 差分なし）を `--mode auto --base-source examples/app-operator` で展開すると `shard` モードが自動選択され、共有 CRD が無変更かつ追加 CRD が作られないことを確認
  - `team-alpha` に `apislice.sh05.dev/preview-id: pr-shard` 付き CR を作成しても `main` も `pr-shard` も Reconcile しないことを確認
  - `as-pr-shard-team-alpha/beta` 上で PR-SHARD 固有の Webhook（`port: 9999` 拒否、`main` では許可）と Controller 動作（`status.message == "reconciled-by-pr-shard"`, `status.apiGroup == "workloads.example.io"`, 共有ステージング `NetworkPolicy`, `AppRoute` `status.shardMode == "shard"`）を確認し、`delete --id pr-shard` 後に共有 CRD と `main` / `pr-b` が無傷であることを確認
- **Proof #6（Conversion Webhook / Multi-Version CRD & 削除時 Backend 維持証明）**:
  - `pr-conv`（`v1alpha1` → `v1beta1` 追加・storage version 変更・`/convert` conversion webhook）を `--mode auto` で展開し、`as-pr-conv-system/app-operator-webhook:443/convert` とスライス専用 CA bundle への自動配線および `v1alpha1` / `v1beta1` 両バージョンの `DryRun=All` プローブ通過を確認
  - `v1alpha1` で作成した CR（`port: 9090`）を `v1beta1` で GET（`servicePort: 9090`, `profile: standard`）、`v1beta1` で作成した CR（`servicePort: 8085`, `profile: high-availability`, `replicas: 2`）を `v1alpha1` で GET（`port: 8085`）、および `high-availability` + `replicas: 1` の `v1beta1` webhook 拒否を確認
  - `v1alpha1` で作成した `hold-finalizer=true` 付き CR により `delete --id pr-conv --timeout 10s --json` が `DeleteStalled`（`conversionProtectedCRDs` 出力）で停止した最中に、**非 storage バージョン `v1alpha1` の GET が継続応答すること（conversion backend 維持）** と Deployment / TLS Secret 無傷を証明し、解除後の完全撤去と `main` 無影響を確認
- **Proof #7（`status --markdown`・`list`・`apislice gc`・Prometheus メトリクス・CronJob 実 Job 実行）**:
  - `apislice status --id pr-gc-fresh --markdown` が sticky marker（`<!-- apislice-status:... -->`）・モード・証明書期限・CRD 表・`Verification Scope` を出力すること、および `apislice list --markdown` に全管理スライスが出力されることを確認
  - `pr-gc-old`（期限切れ）・`pr-gc-fresh`（有効）・`pr-gc-held`（`DeleteStalled`）を用意し、`apislice gc --ttl 10m --dry-run --json --metrics-file` の候補判定と Prometheus メトリクス出力を確認したうえで、`deploy/platform/gc-cronjob.yaml` を kind へ適用しワンショット `Job` を実行して `pr-gc-old` の自動回収・`pr-gc-fresh` と `main` の無傷・`hold-finalizer` 解除後の `pr-gc-held` 回収を確認
- **Proof #8（`PreviewSlice` CRD & `apislice-operator`）**:
  - `deploy/operator/`（CRD・`manager.yaml`・`ci-submitter-rbac.yaml`）を展開し、`apislice render --emit-cr` で生成した `BundleConfigMap` ＋ `PreviewSlice` CR を低権限 `system:serviceaccount:apislice-system:apislice-ci-submitter` の impersonation で投入
  - 低権限 SA による直接の Namespace / CRD 作成が `Forbidden` で拒否されること、正当な `pr-op` が `Ready`（`certExpiresAt` 設定・`systemNamespace: as-pr-op-system`）に遷移することを確認
  - `ClusterRole` に `secrets` 権限を混入させた `pr-evil` がインクラスタのゼロトラスト guardrail 再検証で `Phase=Failed`（`secrets` 言及）となり `as-pr-evil-system` が一切作成されないこと、および `apislice-state-guard` による `PreviewRecord` 改ざん拒否を確認
  - `op-stuck`（`hold-finalizer=true`）が存在する状態で `pr-op` を削除すると `Phase=DeleteStalled` で `as-pr-op-system` が維持され、アノテーション解除後は追加の `delete` コマンドなしで `apislice-operator` が自動リキューし `PreviewSlice`・`BundleConfigMap`・全 Namespace を完全撤去することを確認
- **Proof #9（Helm Chart 実 API Server SSA dry-run 検証）**:
  - `helm template` 出力を分離 `kind` クラスタへ Server-Side Apply dry-run し、OpenAPI スキーマおよび全 5 種 VAP の CEL 式が通ることを確認
- **Proof #10（`examples/vanilla-operator` 無改造での `group` / `shard` 両モード動作証明）**:
  - `examples/vanilla-operator/**/*.go` に `apislice` 参照が一切ないことを検証したうえで、`apislice inject-proxy` を staging `main` に適用
  - **Proof #10a（`--mode=group`）**: サイドカー注入ゼロ（オーバーヘッドゼロ）のまま `pr-van-g.widgets.example.io` CRD と `ConfigMap/widget-grp-w` が正常に Reconcile・撤去されることを確認
  - **Proof #10b（`--mode=shard` + `apislice-apiproxy`）**: PSA `restricted` ネイティブサイドカー経由で `pr-van-s` のみが `preview-id=pr-van-s` 付き `Widget` を処理し、`main` が `team-alpha` 内の同ラベル CR を無視しつつ無ラベル CR を通常処理できること、および `delete` 後に共有 CRD と `main` CR が無傷であることを確認
- **Proof #11（`PreviewSlice` + `apiProxy` + `NetworkPolicy` + `logs --container` + `status --from-previewslice --events`）**:
  - `examples/vanilla-operator` の `shard` + `--api-proxy` + `--network-policy` を `PreviewSlice` CR（`--emit-cr`）経由で投入し、`apislice wait --from-previewslice` で `Ready` 到達、`apislice-system-isolation` `NetworkPolicy` 作成、`apislice logs --container=apislice-apiproxy` の起動ログ出力、`apislice status --from-previewslice --events --markdown` の `API Proxy` / `Recent Events` 表示、および `delete` による完全撤去を確認
- **Proof #12（`manifest-only` 複数 API Group + `--manifest-source` + Webhook パス保持 + `transform-cr` + Read-Only RBAC）**:
  - 契約ディレクトリと外部マニフェストリポジトリを分離し、`controller-gen` ゼロ・`go-ast` 書き換えゼロで 2 API Group（`apps.spoke.example.io` + `net.spoke.example.io`）の CRD・ClusterRole・ValidatingWebhook（ハードコードパス保持）を展開
  - `extraAllowedResources` の `readOnly: true`（`storage.k8s.io/storageclasses` の `get`/`list`/`watch`）が guardrail を通過すること、`apislice transform-cr --prefix-namespaces` で変換した複数グループ CR YAML が両グループとも Reconcile され、`deny-me` が保持済み Webhook パスで拒否され、`delete` 後に両 CRD・Webhook・全 Namespace が完全撤去されることを確認

---

## クイックスタートと CLI リファレンス

### 前提ツール

- Go `1.26` 以上（動作確認環境: Go `1.27.3`）
- Docker（Rancher Desktop / Docker Desktop 等）
- `kind`（動作確認環境: `v0.33.0`, node `v1.37.0`）
- `kubectl`
- `controller-gen v0.23.0`（`make tools` が `./bin/controller-gen` へ自動インストール）

### Makefile ターゲット

`make e2e` は既存の `~/.kube/config` や current-context を **一切変更せず**、`.tmp/kind-kubeconfig.yaml` と `kind-apislice-e2e` を分離して使用します。

```bash
# 全 3 モジュールの go.mod / go.sum 整理（make test から分離）
make tidy

# 静的解析（go vet + golangci-lint v2.15.0、e2e -tags=e2e および両サンプル含む）
make lint

# ユニットテストとビルド（クラスタ不要）
make test && make build

# 到達可能な Go 脆弱性スキャン（ルート＋examples/{app,vanilla}-operator）
make vulncheck

# 分離 kind クラスタ (apislice-e2e) で E2E（Proof #1〜#12）を全実行
make e2e

# 一時 kind クラスタと分離 kubeconfig を削除
make kind-down
```

主な上書き変数: `KIND_CLUSTER`（デフォルト `apislice-e2e`）、`KUBECONFIG_E2E`（デフォルト `.tmp/kind-kubeconfig.yaml`）。

### CLI サブコマンド

| サブコマンド | 主なフラグ（括弧内はデフォルト） | 用途 |
|---|---|---|
| `apislice render` | `--id`（必須）, `--out`（必須）, `--source`（`.`）, `--manifest-source`, `--rewrite-strategy`（`go-ast`\|`manifest-only`）, `--platform-namespace`, `--mode`（`auto`）, `--api-proxy`, `--proxy-image`, `--proxy-port`, `--proxy-rewrite-namespaces`, `--base-source`, `--base-ref`, `--ttl`, `--cert-ttl`（`0`＝`--ttl`+6h 自動, 最低 24h）, `--cert-issuer`, `--enforce-psa-restricted`, `--network-policy`, `--emit-cr`, `--image`, `--tenant-namespaces`（`team-alpha,team-beta`）, `--controller-gen` | クラスタ不要のモード判定・オフライン書き換え（`go-ast` または `manifest-only`）・二重監査・guardrail 検証・マニフェスト出力（`--cert-issuer` / PSA `restricted` / `NetworkPolicy` 連携、`--emit-cr` 指定時は `previewslice-bundle-cm.yaml` / `previewslice-cr.yaml` / `previewslice.yaml` も生成） |
| `apislice diff` | `--id`（必須）, `--source`（`.`）, `--manifest-source`, `--rewrite-strategy`, `--platform-namespace`, `--mode`（`auto`）, `--api-proxy`, `--proxy-image`, `--proxy-port`, `--proxy-rewrite-namespaces`, `--base-source`, `--base-ref`, `--ttl`, `--cert-ttl`, `--cert-issuer`, `--enforce-psa-restricted`, `--network-policy`, `--json`, `--markdown` | 一時ディレクトリ自動削除付きのオフライン dry-run プラン表示（mode / API Group / TLS モード / API Proxy / PSA・NetworkPolicy / 置換件数 / ApplySet メンバー） |
| `apislice apply` | `--id`（必須）, `--source`（`.`）, `--manifest-source`, `--rewrite-strategy`, `--platform-namespace`, `--mode`（`auto`）, `--api-proxy`, `--proxy-image`, `--proxy-port`, `--proxy-rewrite-namespaces`, `--base-source`, `--base-ref`, `--ttl`, `--cert-ttl`（`0`＝自動）, `--cert-issuer`, `--enforce-psa-restricted`, `--network-policy`, `--image`, `--tenant-namespaces`, `--kind-cluster`, `--skip-build`, `--controller-gen`, `--kubeconfig`, `--context`, `--work-dir` | モード判定・（`group` 時）書き換え/監査・guardrail・（`manifest-only` 以外）イメージビルド/ロード・順序付き Apply・ApplySet 差分 prune |
| `apislice wait` | `--id`（必須）, `--platform-namespace`, `--from-previewslice`, `--timeout`（`120s`）, `--kubeconfig`, `--context`, `--json` | 全 CRD・完全ロールアウト・EndpointSlice・Tenant NS での全 CRD `DryRun=All` プローブ完了を待機（`--from-previewslice` 時は `PreviewSlice.status.phase` をポーリング） |
| `apislice status` | `--id`（必須）, `--platform-namespace`, `--from-previewslice`, `--events`, `--kubeconfig`, `--context`, `--json`, `--markdown` | `Mode`, `ApplySetID`, System/Tenant/動的作成ランタイム NS 一覧, CRD 別ライブ CR 数, 証明書期限, API Proxy, Controller Pod 健全性, `verificationScope`, 直近 Events（`--events`）, 停止診断を表示 |
| `apislice list` | `--platform-namespace`, `--kubeconfig`, `--context`, `--json`, `--markdown` | プラットフォーム Namespace（デフォルト `apislice-system`）配下の全管理スライスのモード・フェーズ・経過時間・TTL・証明書期限・対象 API Group を一覧表示 |
| `apislice delete` | `--id`（必須）, `--platform-namespace`, `--timeout`（`90s`）, `--keep-record`, `--direct`, `--kubeconfig`, `--context`, `--json` | 2 段階・7 ステージの順序付き撤去（`shard` 時は `preview-id` 限定 CR 削除＆共有 CRD 保護）。停止時は非ゼロ終了＋`DeleteStalled` 診断 |
| `apislice gc` | `--platform-namespace`, `--ttl`（`24h`）, `--stalled-ttl`（`0s`）, `--include-stalled`（`true`）, `--dry-run`, `--timeout`（`90s`）, `--fail-on-stalled`, `--metrics-file`, `--webhook-url`, `--json`, `--markdown`, `--kubeconfig`, `--context` | 期限切れ・`DeleteStalled` スライス（孤立 `Failed`/`Pending` `PreviewSlice` CR 含む）を検知し順序付き撤去を実行（`0644` モード Prometheus メトリクス出力・Webhook アラート対応） |
| `apislice extend` | `--id`（必須）, `--platform-namespace`, `--ttl`（必須）, `--json`, `--kubeconfig`, `--context` | 稼働中スライスの TTL を延長（`PreviewRecord` 更新が `Forbidden` の低権限 CI submitter でも `PreviewSlice.spec.ttl` 同期で成功） |
| `apislice logs` | `--id`（必須）, `--platform-namespace`, `--container`（`manager`\|`apislice-apiproxy`\|`all`）, `--tail`（`100`）, `--since`, `--previous`, `--follow`, `--kubeconfig`, `--context` | `as-<id>-system` 配下のスライス Controller / `apiproxy` サイドカーログを取得・追従 |
| `apislice doctor` | `--source`（`.`）, `--platform-namespace`, `--controller-gen`, `--cert-issuer`, `--kubeconfig`（省略時はオフライン検査のみ）, `--context`, `--json`, `--markdown` | ローカルツール・`apislice.yaml` 契約・（クラスタ指定時は）プラットフォーム NS / 5 種 VAP / `PreviewSlice` CRD・Operator・`cert-manager` `ClusterIssuer` 健全性を一括診断 |
| `apislice init` | `--source`（`.`）, `--out`（`-` で標準出力）, `--name`, `--force` | 既存の Kubebuilder / Operator SDK リポジトリから `apislice.yaml` を自動生成 |
| `apislice apiproxy` | `--listen`（`127.0.0.1:16443`）, `--health-addr`, `--mode`（`shard`\|`main`\|`group`）, `--group`, `--preview-id`, `--managed-namespace-prefix`, `--rewrite-namespaces`, `--tls-cert`, `--tls-key` | プロダクションコード変更ゼロで `labelSelector` 注入・ストリーミング `watch`・単体 `GET` 404 分離・任意 Namespace プレフィックス変換を行うループバックリバースプロキシネイティブサイドカー |
| `apislice inject-proxy` | `--input`（必須）, `--output`, `--namespace`, `--group`（必須）, `--proxy-image`, `--proxy-port`（`16443`）, `--cert-ttl` | staging 用 `main` Deployment へ `apiproxy --mode=main` サイドカー・localhost TLS Secret / CA ConfigMap および Webhook `objectSelector` 除外をオフライン注入 |
| `apislice transform-cr` | `--id`（必須）, `--mode`, `--source`（`.`）, `--group`, `--input`（`-` で stdin）, `--output`, `--prefix-namespaces`, `--namespace-map` | 複数ドキュメント CR YAML をオフラインで `group` モード `apiVersion` 書き換え（または `shard` モード `preview-id` ラベル付与）＋任意 Namespace 接頭辞/マッピング変換 |
| `apislice completion` | `<bash\|zsh\|fish>` | シェル補完スクリプトを生成 |
| `apislice version` | `--json` | ビルド時の `version` / `commit` / `date` / `goVersion` を表示（`-v` / `--version` 対応、`apislice-operator` は `-version`・`-leader-elect` 対応） |

```bash
# 例: オフライン確認
./bin/apislice render --id pr-a --source examples/app-operator --out .tmp/render-pr-a --tenant-namespaces team-alpha,team-beta

# 例: kind 上で展開〜検証〜撤去
./bin/apislice apply  --id pr-a --mode auto --base-source examples/app-operator --source /path/to/pr-a --image example.local/app-operator:pr-a --tenant-namespaces team-alpha,team-beta --kind-cluster apislice-e2e --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
./bin/apislice wait   --id pr-a --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
./bin/apislice status --id pr-a --markdown --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
./bin/apislice gc     --ttl 24h --dry-run --markdown --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
./bin/apislice delete --id pr-a --timeout 120s --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
```

---

## CI パイプライン連携例

再利用可能ワークフロー [`.github/workflows/apislice-preview.yaml`](.github/workflows/apislice-preview.yaml)（`workflow_call`）を同梱しています。外部リポジトリからの呼び出し（`apislice-version` 指定時の SHA-256 検証付きリリース取得 / ローカルビルド）、`apply` / `wait` / `status --markdown`（`include-events` で `--events` 付与）の `$GITHUB_STEP_SUMMARY` 出力＋ sticky PR コメント（`<!-- apislice-status:<id> -->`）の upsert、`use-operator`（`PreviewSlice` CR モード）・`cert-issuer`・`enforce-psa-restricted`・`network-policy` 指定、および PR クローズ時の `delete` までを分離 kubeconfig で実行します。

```yaml
jobs:
  preview-up:
    if: github.event.action != 'closed'
    uses: ./.github/workflows/apislice-preview.yaml
    with:
      action: apply
      preview-id: pr-${{ github.event.number }}
      source-dir: examples/app-operator
      image: ghcr.io/org/operator:pr-${{ github.event.number }}
      mode: auto
      base-ref: origin/main
      ttl: 24h
    secrets:
      KUBECONFIG_B64: ${{ secrets.STAGING_KUBECONFIG_B64 }}

  preview-down:
    if: github.event.action == 'closed'
    uses: ./.github/workflows/apislice-preview.yaml
    with:
      action: delete
      preview-id: pr-${{ github.event.number }}
    secrets:
      KUBECONFIG_B64: ${{ secrets.STAGING_KUBECONFIG_B64 }}
```

放置・期限切れスライス（`DeleteStalled` 再試行含む）の定期回収には [`deploy/platform/gc-cronjob.yaml`](deploy/platform/gc-cronjob.yaml) をクラスタへ適用します（`apislice-system/apislice-platform` ServiceAccount・non-root・`readOnlyRootFilesystem: true`）。

```bash
kubectl apply -f deploy/platform/gc-cronjob.yaml
```

### GitOps / Platform Operator モード（`PreviewSlice` CRD + `apislice-operator`）

CI にクラスタ管理権限や `ClusterRole` / CRD 作成権限を渡したくない場合は、`apislice-operator` をクラスタに常駐させ、CI 側には `apislice-system` 内の `previewslices` と `configmaps` だけを操作できる低権限 `apislice-ci-submitter` SA を割り当てます。

```bash
# プラットフォーム管理者: Helm Chart（GHCR OCI）または Kustomize バンドルで CRD / Operator / 低権限 CI Submitter RBAC を導入
helm upgrade --install kube-apislice oci://ghcr.io/sh05/kube-apislice/charts/kube-apislice \
  --version 0.1.0 --namespace apislice-system --create-namespace
# またはローカル Kustomize: kubectl apply -k deploy/operator
# またはリリース固定: kubectl apply -k github.com/sh05/kube-apislice/deploy/operator?ref=v0.1.0

# 動作確認・メトリクス: :8080/metrics で apislice_operator_{reconcile_total,guardrail_rejections_total,slice_phase,cert_expiry_timestamp_seconds} を公開

# CI 側: オフラインで BundleConfigMap + PreviewSlice CR（TLS Secret 非同梱）を生成し投入
./bin/apislice render --id pr-123 --mode auto --source examples/app-operator --emit-cr --out .tmp/op-render
kubectl -n apislice-system apply -f .tmp/op-render/previewslice.yaml
```

`apislice-operator` は `BundleConfigMap` 更新を Watch し、投入されたマニフェスト（RBAC / Webhook / Deployment Pod Security `restricted`）に対してゼロトラストの `guardrail.ValidateBundle` を再検証してからリソースを作成します。定常時は `appliedDigest` で不要な書き込みを抑止しつつ、`events.k8s.io/v1` Events（`Applied` / `Ready` / `GuardrailRejected` / `ApplyError` / `DeleteStalled` / `TTLExpired` / `Deleted`）の発行、TLS 証明書の発行・ローテーション（または `spec.certIssuerRef` / `--cert-issuer` 指定による `cert-manager` 委譲）、TTL 期限切れ削除、および `DeleteStalled` 時の自動リキュー完了までを自律的に実行します。

- `make test` は **`go test -race`** で競合検査を含め、`internal/state`（`Save`/`Load`/`List`/`Delete`・ApplySet 親メタデータ・`StallDiagnostics`）および `cmd/apislice`（`version`・`render --emit-cr`・`doctor`・`extend` / `logs`・フラグ検証）までカバーしています。
- 既存 Operator プロジェクトへの導入手順は [docs/onboarding.ja.md](docs/onboarding.ja.md)（[English](docs/onboarding.md)）、脅威モデルと 13 シナリオの多層防御マトリクス（K8s VAP 自己評価免除含む）は [docs/threat-model.ja.md](docs/threat-model.ja.md)（[English](docs/threat-model.md)）を参照してください。
- CLI 配布テンプレート: Krew プラグイン（[`packaging/krew/apislice.yaml`](packaging/krew/apislice.yaml)） / Homebrew Formula（[`packaging/homebrew/apislice.rb`](packaging/homebrew/apislice.rb)）。リリース時に実ハッシュ入りの `apislice.krew.yaml` / `apislice.rb` を自動生成します。
- 監視アセット: Helm `operator.prometheusRule.enabled=true`（`PrometheusRule` 5 アラート）＋ [`deploy/monitoring/grafana-dashboard.json`](deploy/monitoring/grafana-dashboard.json)。

### 脆弱性対応・依存管理（OSS セキュリティ運用）

OSS 公開を見据え、依存更新と脆弱性検知・サプライチェーン保護を標準ワークフローに組み込んでいます。

- **Renovate ([`.github/renovate.json`](.github/renovate.json))**:
  - `config:best-practices` ＋ 週次スケジュール（`Asia/Tokyo`）で全 3 Go モジュール（ルート・`examples/app-operator`・`examples/vanilla-operator`）の `go.mod`、GitHub Actions、および `customManagers`（`Makefile` の `controller-gen`、`ci.yaml` の `KUSTOMIZE_VERSION`）を追従します。
  - `k8s.io/*` ＋ `sigs.k8s.io/controller-runtime` のグループ更新、`postUpdateOptions: ["gomodTidy"]`、`minimumReleaseAge: "3 days"`（通常更新のサプライチェーン保護）を設定しつつ、`osvVulnerabilityAlerts: true`（`vulnerabilityAlerts.minimumReleaseAge: null`）で脆弱性修正 PR は即時発行します。
- **定期・PR セキュリティ検査 ([`.github/workflows/security.yaml`](.github/workflows/security.yaml))**:
  - `govulncheck`（全 3 Go モジュール: ルート・`examples/app-operator`・`examples/vanilla-operator`）、Trivy（`fs` / `vuln,secret,misconfig` — VAP フェンシング済みのプラットフォーム RBAC 向けに最小限の [`.trivyignore.yaml`](.trivyignore.yaml) を設定）、CodeQL（`go` / `actions`、public repo または手動実行時）、OpenSSF Scorecard（public repo のデフォルトブランチのみ）を実行します。
- **ワークフロー・リリースハードニング**:
  - 全ワークフローでトップレベル `permissions: {}` ＋ ジョブ単位の最小権限、`actions/checkout@v7`（`persist-credentials: false`）を採用しています。
  - [`ci.yaml`](.github/workflows/ci.yaml) の `kustomize` 導入はバージョン固定＋`checksums.txt` の `sha256sum --check` 検証を行い、`curl | bash` を排除しています。
  - [`release.yaml`](.github/workflows/release.yaml) は `-trimpath -ldflags="-s -w"` ビルド、SHA-256 `checksums.txt`、push 前の Trivy コンテナイメージスキャン、`docker/build-push-action@v6` の SBOM / provenance 付与、および `actions/attest@v4` によるバイナリ・イメージの SLSA 来歴証明を出力します。
- **セキュリティポリシー ([`SECURITY.md`](SECURITY.md))**: Private Vulnerability Reporting による非公開報告手順・サポート範囲・リリース検証コマンドを明記しています。

GitHub リポジトリを OSS 公開する際は、リポジトリ設定側で以下を有効化してください。
1. **Mend Renovate GitHub App** をインストール
2. **Private Vulnerability Reporting** を有効化
3. **Secret Scanning + Push Protection** を有効化
4. **Dependabot Alerts** は通知のみ ON（PR 自動作成は Renovate と競合するため OFF）

---

## 非対象（Non-goals）

- 任意の Kustomize build の自動分割・汎用依存発見
- 共有 CRD の自動 expand / contract
- Controller の負荷分散や既存オブジェクトの再割り当て
- 信頼できない PR コードのサンドボックス実行（`outOfScope` にも明示）
