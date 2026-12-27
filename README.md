# kube-apislice

CLI コマンド名は短く扱える `apislice` を使用します。

マルチテナント Kubernetes プラットフォームの **CRD 変更を伴う Controller PR** を、共有ステージングクラスタを複製せずに **API 依存の境界だけ切り出して（slice して）** 並行 E2E 検証するための CLI / 基盤リファレンス実装です。

- **System Namespace** と **複数 Tenant Namespace** を分離した本番と同じ構成を維持
- **Controller 自身が動的に作成・削除するランタイム Namespace**（`ResourceQuota` / `Deployment` / `Service` を内包）を `ValidatingAdmissionPolicy` で prefix フェンシング
- **KEP-3659 ApplySet** 準拠の親・メンバー管理により、スライス単位の更新・自動 prune・2 段階削除を実現

## アーキテクチャ

```text
共有ステージングクラスタ
├── apislice-system            # 各スライスの ApplySet 親 ConfigMap / 診断記録
├── staging-system             # 複製しない共有 staging-policy-controller
│
├── app-system                 # main (workloads.example.io/v1alpha1)
├── team-alpha / team-beta     # main 用テナント Namespace
├── payments-rt                # main Controller が動的作成したランタイム Namespace
│
├── as-pr-a-system             # PR-A (pr-a.workloads.example.io/v1alpha1)
├── as-pr-a-team-alpha         # PR-A 用テナント Namespace（ApplySet メンバー）
├── as-pr-a-team-beta          # PR-A 用テナント Namespace（ApplySet メンバー）
├── as-pr-a-payments-rt        # PR-A Controller が動的作成したランタイム Namespace
└── as-pr-a-rt-team-beta-bill  # PR-A Controller が別テナント CR から作成したランタイム Namespace
```

※ `apiVersion` の Version だけを変える（`hoge/v1` → `hoge/pr-v123`）と同一 CRD / etcd 空間に同居して `main` Controller と衝突するため、`apislice` では **API Group を分離**（`pr-a.workloads.example.io/v1alpha1`）します。

## 設計の要点

1. **API 依存の書き換えと二重監査**
   - Go AST + kubebuilder marker の書き換えと `controller-gen` 再生成（[`internal/rewrite/rewrite.go`](internal/rewrite/rewrite.go)）
   - 意図しない差分を検知する `DiffAudit` と、独立して元 group の残留を検査する `ResidualAudit`（[`internal/rewrite/audit.go`](internal/rewrite/audit.go)）
2. **マルチテナント Namespace 構成 ＋ コントローラー作成ランタイム Namespace**
   - `examples/app-operator` の `AppWorkloadReconciler`（[`appworkload_controller.go`](examples/app-operator/internal/controller/appworkload_controller.go)）は、CR ごとにランタイム Namespace、`ResourceQuota`、`Deployment`、`Service`、および ownerReference を持たない模擬外部資源 `ConfigMap/ext-<name>` を作成します。
   - Cross-scope / cross-namespace な `OwnerReference` は使わず、ラベル所有と group スコープ finalizer による削除制御を行います。
3. **プラットフォーム側の Admission Guardrail（[`platform-namespace.yaml`](deploy/staging/platform-namespace.yaml)）**
   - `apislice-routing-label-guard`: `apislice.sh05.dev/preview-id` ラベルの改ざんを防止（preview controller が自身の `as-<id>-*` ランタイム NS を作る場合のみ許可）
   - `apislice-namespace-fencing`: preview controller による Namespace の `CREATE / UPDATE / DELETE` を自身の `as-<id>-*`（`as-<id>-system` 除外）かつ `created-by=preview-controller` のみに限定
   - `apislice-workload-fencing`: `deployments` / `services` / `configmaps` / `resourcequotas` の変更を自身の `as-<id>-*` Namespace 配下に限定
   - `ClusterRole` も厳格な allowlist で検証（CRD / Webhook / RBAC / `secrets` / `*` / 元 group を禁止: [`internal/guardrail/validate.go`](internal/guardrail/validate.go)）
4. **複製しない実ステージング周辺との連携**
   - [`deploy/staging/staging-vap.yaml`](deploy/staging/staging-vap.yaml): 動的作成されたランタイム Namespace 内の `Deployment` を検証（`:forbidden` 拒否、`runAsNonRoot: true` 必須、`staging.example.io/managed-by` 必須）
   - [`cmd/staging-policy-controller/main.go`](cmd/staging-policy-controller/main.go): ランタイム Namespace 内の `Service`（`staging.example.io/expose=true`）に対して `NetworkPolicy` を生成・注釈
5. **KEP-3659 ApplySet と 2 段階削除**
   - 親 ConfigMap（`apislice-system/apislice-<id>`）に標準ラベル・アノテーション（`applyset.kubernetes.io/id`, `tooling`, `contains-group-kinds`, `additional-namespaces`）を付与（[`internal/applyset/applyset.go`](internal/applyset/applyset.go)）
   - 再 `apply` 時に外されたメンバー（例: 削減されたテナント Namespace）を自動 prune（ライブ CR が残っていれば拒否）
   - `delete` 順序（[`internal/kube/delete.go`](internal/kube/delete.go)）:
     1. 全 Namespace の PR CR を削除（Controller / Webhook / RBAC / CRD / TenantNS は維持）
     2. CR 残数 **かつ** Controller 作成ランタイム Namespace 残数が 0 になるまで待機（タイムアウト時は `DeleteStalled` と残留 CR・残留ランタイム NS・Controller Pod 健全性を保存し、ApplySet メンバーを残して非ゼロ終了）
     3. `ValidatingWebhookConfiguration` → Controller / Service / Secret / RBAC → CRD（`NotFound` 待機）→ Tenant NS 群 + System NS（`NotFound` 待機）→ ApplySet 親 ConfigMap を撤去

## コマンド

```bash
# ユニットテスト・ビルド（クラスタ不要）
make test && make build

# 分離 kind クラスタ (apislice-e2e / .tmp/kind-kubeconfig.yaml) で E2E 実行
make e2e
make kind-down
```

```bash
# CLI 使用例
./bin/apislice render --id pr-a --source examples/app-operator --out .tmp/render-pr-a --tenant-namespaces team-alpha,team-beta
./bin/apislice apply  --id pr-a --source /path/to/pr-a --image example.local/app-operator:pr-a --tenant-namespaces team-alpha,team-beta --kind-cluster apislice-e2e --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
./bin/apislice wait   --id pr-a --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
./bin/apislice status --id pr-a --json --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
./bin/apislice delete --id pr-a --timeout 120s --kubeconfig .tmp/kind-kubeconfig.yaml --context kind-apislice-e2e
```

## 非対象（現段階の Non-goals）

- Conversion webhook / storage version migration
- 任意の Kustomize build の自動分割・汎用依存発見
- 信頼できない PR コードのサンドボックス実行（`outOfScope` にも明示）
