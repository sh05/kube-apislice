# kube-apislice

> **Carve out isolated API-group slices on a shared multi-tenant Kubernetes cluster for PR previews.**

CLI コマンド名は短く扱える **`apislice`** を使用します（リポジトリ名に `kube-` を付けつつ、`kubernetes-` プレフィックスの商標ガイドライン上の混同を避けています）。

`kube-apislice` は、**マルチテナント Kubernetes プラットフォームにおける CRD 変更を伴う Controller PR** を、共有ステージングクラスタを複製せずに **API 依存の境界だけ切り出して（slice して）** 並行 E2E 検証するための CLI / リファレンス実装です。

- **本番と同じマルチテナント構成を維持**: Control Plane 用の **System Namespace** と複数のユーザー向け **Tenant Namespace** を分離したまま検証できます。
- **Controller が動的に作成・削除するランタイム Namespace に対応**: CR を起点に `Namespace`（＋ `ResourceQuota` / `Deployment` / `Service`）を作成するタイプのプラットフォーム Operator でも、3 種の `ValidatingAdmissionPolicy`（VAP）による prefix フェンシングのもと安全に並行稼働できます。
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
11. [非対象（Non-goals）と今後のロードマップ](#非対象non-goalsと今後のロードマップ)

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
      FENCE["Platform VAPs<br/>(routing-label / namespace / workload fencing)"]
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
| [`cmd/apislice/main.go`](cmd/apislice/main.go) | プラットフォーム CLI（`render` / `apply` / `wait` / `status` / `delete`） |
| [`cmd/staging-policy-controller/main.go`](cmd/staging-policy-controller/main.go) | 複製しない共有ステージング Controller（`staging.example.io/expose=true` な `Service` から `NetworkPolicy` を生成・注釈） |
| [`internal/config/target.go`](internal/config/target.go) | `preview-target.yaml` 読込、ID / テナント名検証、Namespace・CRD・RBAC・Webhook の命名規約 |
| [`internal/applyset/applyset.go`](internal/applyset/applyset.go) | KEP-3659 ApplySet ID 計算、親・メンバーの標準ラベル/アノテーション生成、差分 prune 用 `DiffRemoved` |
| [`internal/rewrite/rewrite.go`](internal/rewrite/rewrite.go) | Baseline / Output 複製、Go AST ＋ kubebuilder marker の書き換え、`config/samples` 更新、`controller-gen` 再生成 |
| [`internal/rewrite/audit.go`](internal/rewrite/audit.go) | 逆正規化による意図しない差分検査（`DiffAudit`）と、独立した元 group 残留検査（`ResidualAudit`） |
| [`internal/certs/tls.go`](internal/certs/tls.go) | スライス専用の自己署名 CA ＋ サーバ TLS 証明書生成（ECDSA P-256、有効期限 24h） |
| [`internal/manifest/bundle.go`](internal/manifest/bundle.go) | マルチテナント `Bundle`（System NS + 複数 Tenant NS + CRD + RBAC + Deployment + Service + 厳格化 Webhook + Samples）構築と `main` 用ビルダー |
| [`internal/guardrail/validate.go`](internal/guardrail/validate.go) | 適用前の静的ガードレール検査（Namespace 境界、ApplySet ラベル、CRD、厳格な RBAC allowlist、Webhook 制約） |
| [`internal/build/image.go`](internal/build/image.go) | Docker アーキテクチャ自動判定、静的 Linux クロスビルド、`docker build`、`kind load` |
| [`internal/state/record.go`](internal/state/record.go) | `PreviewRecord` の JSON 永続化（KEP-3659 親 ConfigMap）、`VerificationScope`、`StallDiagnostics` |
| [`internal/kube/client.go`](internal/kube/client.go) | 明示的な `--kubeconfig` / `--context` を受ける typed / apiextensions / dynamic クライアント初期化 |
| [`internal/kube/apply.go`](internal/kube/apply.go) | 順序付き Apply、KEP-3659 ApplySet 差分 prune（ライブ CR 残存時は拒否）、4 段階 `Wait` |
| [`internal/kube/delete.go`](internal/kube/delete.go) | 2 段階・7 ステージの順序付き撤去、残留 CR / ランタイム NS 検出時の `*StallError` と診断保存 |
| [`deploy/staging/`](deploy/staging/) | プラットフォーム Namespace、3 種のフェンシング VAP、共有ステージング VAP、共有 `staging-policy-controller` マニフェスト |
| [`examples/app-operator/`](examples/app-operator/) | 固定検証ターゲット（CRD 1 種 / Controller 1 種 / Validating Webhook 1 種 / `preview-target.yaml`） |
| [`e2e/e2e_test.go`](e2e/e2e_test.go) | 分離 `kind` クラスタ上で Proof #1〜#4・ApplySet prune・VAP impersonation を自動検証する E2E テスト |
| [`e2e/fixtures/`](e2e/fixtures/) | `demo-app`（最小 HTTP サーバ）および `pr-a.patch` / `pr-b.patch` |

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
   - スライスごとに ECDSA P-256 の CA およびサーバ証明書（24 時間有効）を生成します。
   - SAN は `<svc>.<systemNS>.svc` と `<svc>.<systemNS>.svc.cluster.local`。
   - Deployment の Pod Template に `apislice.sh05.dev/tls-sha256` アノテーションを埋め込むため、再 `apply` 時に証明書がローテーションすると **自動で Pod ロールアウトが発生** します。
5. **`Bundle` 構築と `guardrail.ValidateBundle`**:
   - System NS (`as-<id>-system`)・Tenant NS 群 (`as-<id>-<tenant>`)・CRD・Secret・SA・ClusterRole/Binding・Deployment・Service・Webhook を合成し、全オブジェクトへ KEP-3659 ApplySet メンバーラベルを付与します。
   - 適用前に [guardrail/validate.go](internal/guardrail/validate.go) で全制約を検査します。
6. **`ResidualAudit`（独立した残留検査）**:
   - `DiffAudit` だけでは未変換の参照箇所を検出できないため、別途 **全 Go / YAML ファイル（`preview-target.yaml` 除く）およびレンダリング済み全マニフェスト** を検査します。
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

`kube-apislice` は共有クラスタの変更権限を PR ワークロードに渡さず、**静的 guardrail ＋ RBAC allowlist ＋ 3 種の `ValidatingAdmissionPolicy`** で多層に閉じ込めます。

### 1. RBAC Allowlist（`internal/guardrail/validate.go`）

| 区分 | API Group | Resource | 扱い |
|---|---|---|---|
| 許可 | `<targetGroup>`（例: `pr-a.workloads.example.io`） | `<plural>`, `<plural>/status`, `<plural>/finalizers` | 許可（verbs に `*` 禁止） |
| 許可 | `""` (core) | `namespaces`, `services`, `configmaps`, `resourcequotas`, `events` | 許可（実変更は下記 VAP で `as-<id>-*` に限定） |
| 許可 | `apps` | `deployments` | 許可（実変更は下記 VAP で `as-<id>-*` に限定） |
| 明示拒否 | `apiextensions.k8s.io`, `admissionregistration.k8s.io`, `rbac.authorization.k8s.io`, `certificates.k8s.io`, `*`, `<baseGroup>` | すべて | **拒否** |
| 明示拒否 | `""` / 任意 | `secrets`, `*` | **拒否** |
| Subject 制限 | `ClusterRoleBinding` | — | `as-<id>-system` 内の `ServiceAccount` のみ許可 |

### 2. 3 種のプラットフォーム `ValidatingAdmissionPolicy`（[`deploy/staging/platform-namespace.yaml`](deploy/staging/platform-namespace.yaml)）

| Policy 名 | 対象 | 目的・制約 |
|---|---|---|
| `apislice-routing-label-guard` | `namespaces` (`CREATE`, `UPDATE`) | `apislice.sh05.dev/preview-id` ラベルの追加・変更・削除をプラットフォーム管理者（`system:masters`, `kubeadm:cluster-admins`, `system:serviceaccount:apislice-system:apislice-platform`）に限定。例外は preview controller SA（`system:serviceaccount:as-<id>-system:app-operator`）が自身の `as-<id>-*`（`as-<id>-system` 除外）へ `preview-id=<id>` かつ `created-by=preview-controller` 付きで操作する場合のみ |
| `apislice-namespace-fencing` | `namespaces` (`CREATE`, `UPDATE`, `DELETE`) | `as-*-system` 配下の SA に対し、操作対象 Namespace が自身の `as-<id>-*`（`as-<id>-system` 除外）であることを強制。`CREATE`/`UPDATE` では必須ラベルを要求し、`UPDATE`/`DELETE` では `oldObject` にも `created-by=preview-controller` を要求（プラットフォームが作った Tenant NS の破壊・改変を防止） |
| `apislice-workload-fencing` | `apps/v1 deployments`, `v1 services`, `v1 configmaps`, `v1 resourcequotas` (`CREATE`, `UPDATE`, `DELETE`) | `as-*-system` 配下の SA によるワークロードリソース変更を、自身の `as-<id>-*` Namespace 配下に限定 |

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

### `AppWorkload` (`workloads.example.io/v1alpha1`)

- **Spec**: `image`（必須）, `replicas`（default `1`, min `1`, max `10`）, `port`（default `8080`, `1..65535`）, `tier`（default `"staging"`, enum `dev;staging;prod`）, `runtimeNamespace`（任意）, `externalRef`（任意）
- **Status**: `observedGeneration`, `phase`（`Ready` / `PolicyBlocked` / `Terminating`）, `message`, `handledBy`, `apiGroup`, `runtimeNamespace`, `deploymentName`, `serviceName`, `quotaName`
- **Reconcile 動作**:
  - CR ごとにランタイム Namespace（`ManagedNamespacePrefix` ＋ `spec.runtimeNamespace`、未指定時は `rt-<論理tenantNS>-<crName>`）を作成
  - 配下に `ResourceQuota/workload-quota`（`pods: 10`）、`Deployment`（non-root / readOnlyRootFS）、`Service`（`staging.example.io/expose=true`）を配置
  - CR の Namespace に `OwnerReference` なしの模擬外部資源 `ConfigMap/ext-<name>` を作成（finalizer 実行の必須性を再現）
  - `cache.ByObject` で `Namespace` / `Deployment` / `Service` / `ResourceQuota` / `ConfigMap` の監視対象を `preview-id`（`main` では `!apislice.sh05.dev/preview-id`）で分離
  - アノテーション `appworkload.preview/hold-finalizer: "true"` が付いている間は削除時に finalizer とランタイム Namespace を保持し、`DeleteStalled` を意図的に再現可能

### PR フィクスチャ差分（`main` vs `PR-A` vs `PR-B`）

| 項目 | `main` | `PR-A` ([`pr-a.patch`](e2e/fixtures/pr-a.patch)) | `PR-B` ([`pr-b.patch`](e2e/fixtures/pr-b.patch)) |
|---|---|---|---|
| `spec.replicas` 上限（CRD schema） | `10` | **`3`** | `10` |
| `spec.tier` enum（CRD schema） | `dev;staging;prod` | `dev;staging;prod` | **`dev;staging;prod;canary`** |
| `spec.port == 22`（Webhook） | 拒否 | 拒否 | 拒否 |
| `spec.port < 1024`（Webhook） | 許可 | **拒否 (`PR-A`)** | 許可 |
| `spec.image` が `:latest`（Webhook） | 許可 | 許可 | **拒否 (`PR-B`)** |
| `tier == canary && port < 8000`（Webhook） | （schema 拒否） | （schema 拒否） | **拒否 (`PR-B`)** |

### テストスイートで自動証明している内容

#### ユニットテスト（クラスタ不要、`make test`）
- `internal/applyset`: KEP-3659 ID 形式・決定性、親アノテーション、`DiffRemoved`
- `internal/certs`: CA による `<svc>.<ns>.svc` / `.svc.cluster.local` 検証
- `internal/manifest`: System NS + 複数 Tenant NS 構成、ApplySet ラベル、prefix 引数、Webhook selector
- `internal/guardrail`: 全 20 ケースの拒否テスト（境界外/衝突 Tenant NS、元 group CRD、外部 conversion webhook、禁止 API group、`secrets`、wildcard verb、Webhook 制約違反）
- `internal/rewrite`: `base` / `pr-a` / `pr-b` の書き換え＋二重監査、`DiffAudit` の意図しない変更検知、`ResidualAudit` の 5 箇所（Go / CRD / RBAC / Webhook / Test CR）残留検知
- `internal/kube`: 削除順序（CR → Webhook → Workload → CRD → Namespace → 親 CM）、CR＋ランタイム NS 残留時の `DeleteStalled`、ApplySet テナント NS の prune 成功・ライブ CR 存在時の拒否

#### ライブ `kind` E2E（`make e2e`、`TestAPISliceMultiTenantE2E`）
- **Proof #1（展開・ApplySet prune・多層防御）**:
  - `pr-a` を 3 テナント NS（`team-alpha,team-beta,team-gamma`）で展開後、`team-gamma` を外して再 `apply` し `as-pr-a-team-gamma` の自動 prune と親 ConfigMap の KEP-3659 メタデータを確認
  - `SubjectAccessReview` による CRD / Webhook / Secrets / 元 group 拒否を確認
  - `apislice-pr-a` Controller SA と非特権 SA を実 impersonation し、`as-pr-a-rt-probe` 作成許可および 3 種の VAP 拒否（`rogue-ns`、`as-pr-b-rt-spoof`、ラベルなりすまし、`app-system` / `team-alpha` / `as-pr-b-system` / `as-pr-a-system` / `as-pr-a-team-alpha` 削除、`team-alpha` / `as-pr-b-team-alpha` への Deployment 作成）を確認
- **Proof #2（マルチテナント並行動作・検証マトリクス）**:
  - `main` CRD の `resourceVersion`・`spec` が無変更であることを確認
  - 同一の `spec.runtimeNamespace: "payments-rt"` で `main` / `PR-A` / `PR-B` を並行作成し、各々独立したランタイム NS（`payments-rt`, `as-pr-a-payments-rt`, `as-pr-b-payments-rt`）と第 2 テナント NS 経由の `as-pr-a-rt-team-beta-billing` が作成され、`ResourceQuota` / `Deployment` / `Service` が揃うことを確認
  - `team-alpha` / `team-beta` を横断した **17 ケースの schema + webhook 検証マトリクス** を確認
- **Proof #3（共有ステージング連携・範囲明示）**:
  - 未複製の共有 `staging-policy-controller` が 4 つの動的作成ランタイム NS すべてに `NetworkPolicy` を生成し `Service` に注釈することを確認
  - `:forbidden` イメージの CR がランタイム NS を作成したうえで共有 `staging-deployment-policy` VAP に拒否され `status.phase == "PolicyBlocked"` になることを確認
  - `apislice status --id pr-a --json` に `applySetID`・`managedRuntimeNamespaces`・`verifiedAgainstStaging`・`outOfScope` が出力されることを確認
- **Proof #4（停止診断・完全撤去・無影響継続）**:
  - `as-pr-a-team-beta/stuck-app`（`hold-finalizer=true`）で `apislice delete --id pr-a --timeout 10s --json` が非ゼロ終了し、残留 CR ＋ 残留ランタイム NS `as-pr-a-rt-team-beta-stuck-app` を報告しつつ Controller / Webhook / ClusterRole / CRD / Tenant NS がすべて維持されることを確認
  - finalizer 解除後の `delete` で 4 ランタイム NS ＋ 2 Tenant NS ＋ System NS ＋ CRD ＋ Webhook ＋ ClusterRole ＋ 親 ConfigMap がすべて `NotFound` になり、`main` と `pr-b` が無傷で `team-beta` への新規 CR を正常処理することを確認後、`pr-b` もクリーンに撤去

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
# ユニットテストとビルド（クラスタ不要）
make test && make build

# 分離 kind クラスタ (apislice-e2e) で E2E を全実行
make e2e

# 一時 kind クラスタと分離 kubeconfig を削除
make kind-down
```

主な上書き変数: `KIND_CLUSTER`（デフォルト `apislice-e2e`）、`KUBECONFIG_E2E`（デフォルト `.tmp/kind-kubeconfig.yaml`）。

### CLI サブコマンド

| サブコマンド | 主なフラグ（括弧内はデフォルト） | 用途 |
|---|---|---|
| `apislice render` | `--id`（必須）, `--out`（必須）, `--source`（`examples/app-operator`）, `--image`（`example.local/app-operator:<id>`）, `--tenant-namespaces`（`team-alpha,team-beta`）, `--controller-gen` | クラスタ不要のオフライン書き換え・二重監査・guardrail 検証・マニフェスト出力（`manifests/`, `diff-audit.json`, `residual-audit.json`, `preview-record.json`） |
| `apislice apply` | `--id`（必須）, `--source`, `--image`, `--tenant-namespaces`, `--kind-cluster`, `--skip-build`, `--controller-gen`, `--kubeconfig`, `--context`, `--work-dir` | 書き換え・監査・guardrail・イメージビルド/ロード・順序付き Apply・ApplySet 差分 prune |
| `apislice wait` | `--id`（必須）, `--timeout`（`120s`）, `--kubeconfig`, `--context`, `--json` | CRD・完全ロールアウト・EndpointSlice・Tenant NS での `DryRun=All` プローブ完了を待機し `verificationScope` を表示 |
| `apislice status` | `--id`（必須）, `--kubeconfig`, `--context`, `--json` | `ApplySetID`、System/Tenant/動的作成ランタイム NS 一覧、ライブ CR 数、Controller Pod 健全性、`verificationScope`、停止診断を表示 |
| `apislice delete` | `--id`（必須）, `--timeout`（`90s`）, `--keep-record`, `--kubeconfig`, `--context`, `--json` | 2 段階・7 ステージの順序付き撤去。停止時は非ゼロ終了＋`DeleteStalled` 診断 |

```bash
# 例: オフライン確認
./bin/apislice render --id pr-a --source examples/app-operator --out .tmp/render-pr-a --tenant-namespaces team-alpha,team-beta

# 例: kind 上で展開〜検証〜撤去
./bin/apislice apply  --id pr-a --source /path/to/pr-a --image example.local/app-operator:pr-a --tenant-namespaces team-alpha,team-beta --kind-cluster apislice-e2e --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
./bin/apislice wait   --id pr-a --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
./bin/apislice status --id pr-a --json --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
./bin/apislice delete --id pr-a --timeout 120s --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
```

---

## CI パイプライン連携例

PR オープン/更新時に `apply` → `wait` → E2E テストを実行し、PR クローズ時は必ず `delete` を流す契約になります。

```yaml
# GitHub Actions イメージ
jobs:
  preview-e2e:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - name: Apply slice
        run: |
          apislice apply \
            --id "pr-${{ github.event.number }}" \
            --source ./operator \
            --image "ghcr.io/org/operator:pr-${{ github.event.number }}" \
            --tenant-namespaces team-alpha,team-beta \
            --skip-build
      - name: Wait until ready
        run: apislice wait --id "pr-${{ github.event.number }}" --timeout 180s
      - name: Run E2E tests
        run: ./scripts/run-e2e.sh "pr-${{ github.event.number }}.workloads.example.io" "as-pr-${{ github.event.number }}-team-alpha"
      - name: Status snapshot on failure
        if: failure()
        run: apislice status --id "pr-${{ github.event.number }}" --json
      - name: Delete slice
        if: always() && github.event.action == 'closed'
        run: apislice delete --id "pr-${{ github.event.number }}" --timeout 120s --json
```

---

## 非対象（Non-goals）と今後のロードマップ

### 現段階の非対象
- 任意の Kustomize build の自動分割・汎用依存発見
- 共有 CRD の自動 expand / contract
- Controller の負荷分散や既存オブジェクトの再割り当て
- 信頼できない PR コードのサンドボックス実行（`outOfScope` にも明示）

### 今後の拡張候補
1. **Conversion webhook / storage version migration 対応**（PR 用 CRD の conversion backend を CR 削除完了まで維持したまま切り替える検証）
2. **CRD 変更なし PR 向けのラベル sharding 併用モード**（書き換えゼロの最軽量パスと API Group 分離パスの自動選択）
3. **既存 Kustomize 構成 / 複数 Controller・CRD ターゲットへの拡張**
4. **状態・所有・削除順序を表す `PreviewEnvironment` CRD / Operator 化**（複数チームで共有運用する段階での導入を検討）
