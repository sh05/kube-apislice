# 既存 Operator への `kube-apislice` 導入ガイド

[English](onboarding.md) | 日本語

既存の Kubebuilder / Operator SDK プロジェクトへ、約 5 分で PR プレビュー用の隔離 API Group スライスを導入する手順を説明します。

---

## 1. 前提条件

- Go `1.27`（`GOTOOLCHAIN=auto` によりパッチ済みツールチェインを自動取得可能）
- `kustomize` v5+（または `kubectl kustomize`）
- `controller-gen` v0.23+（`--mode=group` の API 書き換えで必須）
- 5 種のプラットフォーム `ValidatingAdmissionPolicy`（[`deploy/base/vaps.yaml`](../deploy/base/vaps.yaml): `apislice-routing-label-guard`、`apislice-namespace-fencing`、`apislice-workload-fencing`、`apislice-platform-gc-guard`、`apislice-state-guard`）を導入した共有マルチテナント Kubernetes クラスタ（`>= 1.30`、`ValidatingAdmissionPolicy` v1 GA 対応）

```bash
# Helm Chart で導入（createNamespace のデフォルトは false のため初回は --create-namespace を付与）
helm upgrade --install kube-apislice oci://ghcr.io/sh05/kube-apislice/charts/kube-apislice \
  --version 0.1.0 --namespace apislice-system --create-namespace \
  --set operator.allowedProxyImages[0]=ghcr.io/sh05/kube-apislice:

# または本番向け統合 Kustomize スタックを導入（staging デモ資源・重複定義なし）
kubectl apply -k github.com/sh05/kube-apislice/deploy?ref=v0.1.0
```

> **ヒント**: 本番クラスタでは絶対にテストしないでください。常に `--kubeconfig` と `--context` を明示してください。カスタム Namespace にインストールする場合は `--platform-namespace <ns>`（または環境変数 `APISLICE_NAMESPACE`）を指定します。

---

## 2. `apislice init` で `apislice.yaml` を生成（プロダクションコード変更ゼロ）

`apislice init --source .` を実行すると、`config/crd/bases`・`config/rbac/role.yaml`・`config/manager/manager.yaml`・`config/samples`・API Group を参照する Go ファイルを自動検出し、JSON Schema 補完コメント付きの `apislice.yaml` を生成します。デフォルトが `defaultMode: group` のため、**プロダクション Go コードを一切変更せず**（Webhook なし / CEL のみの Operator を含む）導入できます。

```bash
# 標準出力にプレビュー、または ./apislice.yaml を直接生成
apislice init --source . --out -
apislice init --source .
```

生成される設定契約の例:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/sh05/kube-apislice/main/schemas/apislice.schema.json
apiVersion: apislice.sh05.dev/v1alpha1
kind: SliceConfig
name: my-operator
defaultMode: group
baseGroup: widgets.example.io

crds:
  - kind: Widget
    # group: net.example.io  # 任意: 複数 API Group Operator で baseGroup を上書き
    plural: widgets
    versions:
      - v1alpha1
    storageVersion: v1alpha1
    probeSpec:
      replicas: 1
      image: example.local/demo-app:v1

# 任意: as-<id>-* 配下のオブジェクト名・ポート・引数・追加ラベルをカスタマイズ
# デフォルトでは APISLICE_* 環境変数のみを注入し、独自 CLI フラグを強制しません
operator:
  serviceAccountName: my-operator
  deploymentName: my-operator
  webhookServiceName: my-operator-webhook
  webhookTLSSecretName: my-operator-webhook-tls
  # webhookCertDir: /tmp/k8s-webhook-server/serving-certs
  # webhookPort: 9443
  # healthPort: 8081
  # args: []
  # extraNamespaceLabels: {}
  # extraPodLabels: {}

# 任意: Controller が必要とする非禁止 RBAC リソースを追加許可
# Read-Only 対象クラスタグループ／リソース（storage.k8s.io, scheduling.k8s.io, node.k8s.io,
# apiextensions.k8s.io, core nodes/persistentvolumes）は readOnly: true（get/list/watch のみ）必須。
# PreviewSlice Operator 利用時は --allowed-extra-resources=<group>:<resource>[:readonly] でも許可が必要。
# （常時禁止グループ、group モード時の baseGroup、secrets、'*' は Read-Only でも上書き不可）
extraAllowedResources: []

kustomize:
  overlay: config/apislice
  crdBasesDir: config/crd/bases
  rbacFile: config/rbac/role.yaml
  webhookFile: config/webhook/manifests.yaml
  samplesDir: config/samples

goReferenceFiles:
  - api/v1alpha1/groupversion_info.go
  - internal/webhook/widget_webhook.go

manifestDirs:
  - config/crd/bases
  - config/rbac
  - config/webhook
  - config/samples

apiDiffPaths:
  - api/
  - config/crd/
```

Conversion Webhook を持つマルチバージョン CRD の場合は、全バージョンを列挙し、`storageVersion` にハブバージョン、`conversion: true` を設定してください（必要に応じて `versionProbeSpecs` でバージョンごとのプローブ spec を定義できます）。

---

## 3. 任意: ラベル Sharding（`--mode=shard` / `--mode=auto`）

PR に **API / CRD 差分がない場合**、共有ベース CRD のまま軽量なラベル sharding モードを利用できます。**プロダクション Go コードを 1 行も変更したくない場合は Option A（`apiProxy` ネイティブサイドカー）** を推奨します。

### Option A: プロダクションコード変更ゼロ（`apislice apiproxy` ネイティブサイドカー）

`apislice.yaml` で `apiProxy.enabled: true` を設定します（[`examples/vanilla-operator/`](../examples/vanilla-operator/) を参照）。

```yaml
apiProxy:
  enabled: true
  # image: ghcr.io/sh05/kube-apislice:v0.1.0
  # port: 16443
  # rewriteNamespaces: false
```

本番マニフェストや Go コードには触れず、**staging の `main`** Deployment に対してのみ `apislice inject-proxy` を実行し、`apislice-apiproxy --mode=main` サイドカーと Webhook の `objectSelector` 除外を注入します。

```bash
apislice inject-proxy \
  --input config/manager/manager.yaml \
  --namespace my-operator-system \
  --group widgets.example.io \
  --proxy-image ghcr.io/sh05/kube-apislice:v0.1.0 \
  --output staging/manager-with-proxy.yaml
```

`--mode=group`（`rewriteNamespaces: false`）ではサイドカーは一切注入されません（オーバーヘッドゼロ）。`--mode=shard` では、スライス専用の localhost CA/TLS Secret とともに PSA `restricted` 準拠のネイティブサイドカーが `127.0.0.1:16443` に注入され、標準の `client-go` / `controller-runtime` が自身のシャード対象 CR のみを watch / reconcile します。`apislice-operator` 利用時は、CI が指定する `spec.apiProxy.image` は `--allowed-proxy-images`（Helm `operator.allowedProxyImages`）または Operator の `--proxy-image` と一致する必要があります。

### Option B: Staging 限定 Kill-Switch 付きコード内ガード

サイドカーを使わずに運用する場合は、staging overlay でのみ有効化する `APISLICE_SHARDING_ENABLED=true` の **kill-switch** と、staging 限定の `main` Webhook `objectSelector` パッチを適用します。

1. **Kill-switch 付き Reconciler ガード**（本番ではデフォルト無効、`APISLICE_SHARDING_ENABLED != "true"` 時はオーバーヘッドゼロ）:

```go
func ShouldReconcileCR(previewID string, shardMode bool, managedNamespacePrefix, crNamespace string, crLabels map[string]string) bool {
	if previewID == "" {
		if crLabels != nil && crLabels["apislice.sh05.dev/preview-id"] != "" {
			return false
		}
		if strings.HasPrefix(crNamespace, "as-") {
			return false
		}
		return true
	}
	if shardMode {
		if crLabels == nil || crLabels["apislice.sh05.dev/preview-id"] != previewID {
			return false
		}
		if managedNamespacePrefix != "" && !strings.HasPrefix(crNamespace, managedNamespacePrefix) {
			return false
		}
		return true
	}
	return true
}
```

2. **Staging 限定の `main` Webhook `objectSelector` パッチ**（本番には適用しない）:

```yaml
spec:
  webhooks:
    - name: vwidget.widgets.example.io
      objectSelector:
        matchExpressions:
          - key: apislice.sh05.dev/preview-id
            operator: DoesNotExist
```

3. **Controller-runtime `Predicate` + Cache selector**: `os.Getenv("APISLICE_SHARDING_ENABLED") == "true"` のときのみ、`main` 側で `apislice.sh05.dev/preview-id` 付きオブジェクトを除外します。

完全なリファレンス実装とユニットテストは [`examples/app-operator/internal/controller/shard.go`](../examples/app-operator/internal/controller/shard.go) を参照してください。

### Option C: `manifest-only` モード（マニフェストリポジトリ分離 / Hub-Spoke / 事前ビルド済み注入可能 Operator）

マニフェストが別リポジトリに分かれている場合や、Operator バイナリが実行時に `APISLICE_TARGET_GROUPS` を受け取る場合（Go AST 書き換え・`controller-gen` 不要）は、`apislice.yaml` に `rewriteStrategy: manifest-only` を設定し `--manifest-source` を指定します。

```yaml
apiVersion: apislice.sh05.dev/v1alpha1
kind: SliceConfig
name: spoke-operator
defaultMode: group
rewriteStrategy: manifest-only
# manifestSource: ../manifests-repo  # 任意: apislice.yaml からの相対パスデフォルト
baseGroup: apps.spoke.example.io
crds:
  - kind: SpokeApp
    plural: spokeapps
    versions: [v1alpha1]
  - group: net.spoke.example.io
    kind: SpokeRoute
    plural: spokeroutes
    versions: [v1alpha1]
```

```bash
# 事前ビルド済みイメージで展開（Go AST 書き換え・controller-gen・docker build をスキップ）
apislice apply --id pr-123 \
  --source ./contract \
  --manifest-source ./manifests-repo \
  --image ghcr.io/org/spoke-operator:pr-123 \
  --kubeconfig /path/to/staging-kubeconfig.yaml --context staging-ctx

# 複数ドキュメント CR YAML をオフライン変換（group 時は apiVersion 書き換え、shard 時はラベル付与）
apislice transform-cr --id pr-123 --source ./contract --prefix-namespaces --input raw-crs.yaml --output slice-crs.yaml
```

`manifest-only` モードでは CRD・ClusterRole・Webhook の `name` / `rules[*].apiGroups`・サンプル CR を書き換えつつ **Webhook の `clientConfig.service.path` を保持** するため、事前ビルド済みハンドラをそのまま活かせます。描画済みマニフェストのそれ以外の行は引き続き `ResidualAuditWithOptions` で元グループ残留ゼロを検証します。

---

## 4. `apislice doctor` で前提条件を検証

各コマンドの `--source` のデフォルトは `.`（カレントディレクトリ）です。クラスタへ適用する前に、オフラインまたは staging クラスタ向けに `apislice doctor` を実行します。

```bash
# オフライン検査（設定契約 + ローカルツール）
apislice doctor

# クラスタ接続・5 種のプラットフォーム VAP・任意の cert-manager ClusterIssuer を含めた完全検査
apislice doctor \
  --platform-namespace apislice-system \
  --cert-issuer ClusterIssuer/staging-ca \
  --kubeconfig /path/to/staging-kubeconfig.yaml \
  --context staging-ctx

# 適用前のオフライン dry-run プラン表示
apislice diff --id pr-123 --mode auto --base-ref origin/main --markdown
```

期待される結果: `apislice doctor: OK`（CLI のみで運用している場合、`apislice-operator` 未導入は `WARN` として表示されます）。

---

## 5. CI 連携（直接 CLI または低権限 Operator モード）

### Option A: 再利用可能 GitHub Actions ワークフロー

```yaml
jobs:
  preview-up:
    if: github.event.action != 'closed'
    uses: sh05/kube-apislice/.github/workflows/apislice-preview.yaml@main
    with:
      action: apply
      preview-id: pr-${{ github.event.number }}
      source-dir: .
      platform-namespace: apislice-system
      image: ghcr.io/org/my-operator:pr-${{ github.event.number }}
      # 未改造の Operator が動作するようデフォルトは `group`
      # CI の group モードでは書き換え済みソースからイメージをビルド・push するよう skip-build: false, push-image: true を設定
      mode: group
      skip-build: false
      push-image: true
      base-ref: origin/main
      ttl: 24h
      # 任意: リリースバイナリ固定、PreviewSlice CR 提出（wait/status で --from-previewslice を自動使用）、apiProxy / cert-manager / PSA / NetworkPolicy
      # apislice-version: v0.1.0
      # use-operator: true
      # api-proxy: true
      # proxy-image: ghcr.io/sh05/kube-apislice:v0.1.0
      # proxy-port: "16443"
      # proxy-rewrite-namespaces: false
      # cert-issuer: ClusterIssuer/staging-ca
      # enforce-psa-restricted: true
      # network-policy: true
      # include-events: true
    secrets:
      KUBECONFIG_B64: ${{ secrets.STAGING_KUBECONFIG_B64 }}

  preview-down:
    if: github.event.action == 'closed'
    uses: sh05/kube-apislice/.github/workflows/apislice-preview.yaml@main
    with:
      action: delete
      preview-id: pr-${{ github.event.number }}
      platform-namespace: apislice-system
    secrets:
      KUBECONFIG_B64: ${{ secrets.STAGING_KUBECONFIG_B64 }}
```

### Option B: GitOps / Platform Operator モード（`PreviewSlice` CRD）

プラットフォーム管理者が一度だけスタックを導入します（Helm Chart または Kustomize）。

```bash
# GHCR OCI の Helm Chart（operator.leaderElect=true / operator.allowedProxyImages / operator.serviceMonitor.enabled=true に対応）
helm upgrade --install kube-apislice oci://ghcr.io/sh05/kube-apislice/charts/kube-apislice \
  --version 0.1.0 --namespace apislice-system --create-namespace

# または本番向け統合 Kustomize スタック（base + GC CronJob + Operator + CI submitter RBAC）
kubectl apply -k github.com/sh05/kube-apislice/deploy?ref=v0.1.0

# または個別バンドル（いずれも ../base を冪等に含む）
kubectl apply -k github.com/sh05/kube-apislice/deploy/operator?ref=v0.1.0
kubectl apply -k github.com/sh05/kube-apislice/deploy/platform?ref=v0.1.0
```

CI 側では、プラットフォーム Namespace 内の `previewslices` と `configmaps` のみに権限を限定した低権限 ServiceAccount（`apislice-ci-submitter`）でスライスを投入します。

```bash
apislice render --id pr-123 --mode auto \
  --platform-namespace apislice-system \
  --image ghcr.io/org/my-operator:pr-123 \
  --emit-cr --out .tmp/op-render
kubectl -n apislice-system apply --server-side --force-conflicts -f .tmp/op-render/previewslice.yaml
apislice wait --id pr-123 --from-previewslice --platform-namespace apislice-system
apislice status --id pr-123 --from-previewslice --events --markdown
```

Operator はクラスタ内で guardrail を再検証してからリソースを作成し、TLS Secret の自動生成・ローテーション（または `--cert-issuer` / `spec.certIssuerRef` 指定時の `cert-manager` `ClusterIssuer` 委譲）、TTL 期限切れ回収、および `DeleteStalled` 時の全 CR・ランタイム NS 消滅までの自動リキューを実行します。

脅威境界と本番緩和策については [`docs/threat-model.ja.md`](threat-model.ja.md) を参照してください。CLI 配布テンプレートは [`packaging/krew/apislice.yaml`](../packaging/krew/apislice.yaml) および [`packaging/homebrew/apislice.rb`](../packaging/homebrew/apislice.rb) にあります。

---

## 6. Day-2 運用チェックリスト

- **延長・確認**: `apislice extend --id pr-123 --ttl 48h` で稼働中スライスの TTL を延長できます（低権限 CI submitter から `PreviewRecord` 更新が `Forbidden` になっても `PreviewSlice.spec.ttl` 同期で成功します）。状態確認は `apislice status --id pr-123 --events`（または `--from-previewslice --events`）、ログ確認は `apislice logs --id pr-123 --container manager`（または `--container apislice-apiproxy` / `--container all`）を使用します。
- **スライスのハードニングと影響範囲制御**: `--enforce-psa-restricted` と `--network-policy`（または `apislice.yaml` の `security`）を有効化すると、Pod Security Admission `restricted` ラベルの付与と `as-<id>-system` 内の `apislice-system-isolation` `NetworkPolicy` 合成が行われます。同時稼働数と許可プロキシイメージは `--max-active-slices`（Helm `operator.maxActiveSlices`）と `--allowed-proxy-images`（Helm `operator.allowedProxyImages`）で制御します。
- **ガベージコレクション**: `deploy/platform/gc-cronjob.yaml` は期限切れ・`DeleteStalled` スライス（`PreviewRecord` ConfigMap が存在しない期限切れの孤立 `Failed`/`Pending` `PreviewSlice` CR を含む）を定期回収し、`PreviewSlice` 管理下のスライスは CR 削除へ委譲します。`--metrics-file`（Prometheus textfile collector 用にモード `0644` で出力）および `--webhook-url` アラート通知に対応します。
- **Helm Chart ハードニング**: `charts/kube-apislice` には `values.schema.json`、`NOTES.txt`、任意の `operator.podDisruptionBudget`（`minAvailable: 1` 利用時は `replicas >= 2` を推奨、単一レプリカでは `maxUnavailable` を使用）、および任意の `operator.networkPolicy` が含まれます。
- **メトリクス・Events・アラート**: `apislice-operator` は `BundleConfigMap` 更新を Watch して即時 reconcile し、`events.k8s.io/v1` Events（`Applied`、`Ready`、`GuardrailRejected`、`QuotaExceeded`、`ApplyError`、`DeleteStalled`、`TTLExpired`、`Deleted`）を発行し、`appliedDigest` で定常時の不要書き込みを抑止し、`:8080/metrics` で Prometheus メトリクスを公開します（`apislice_operator_reconcile_total`、`apislice_operator_guardrail_rejections_total`、`apislice_operator_quota_rejections_total`、`apislice_operator_active_slices`、`apislice_operator_slice_phase`、`apislice_operator_cert_expiry_timestamp_seconds`）。Helm で `operator.prometheusRule.enabled=true` を有効化し、[`deploy/monitoring/grafana-dashboard.json`](../deploy/monitoring/grafana-dashboard.json) を Grafana にインポートしてください。
- **ドライラン描画**: ローカルで `apislice render --id pr-test --out .tmp/render` を実行し、クラスタへ触れる前に書き換え後の API Group、監査レポート（`diff-audit.json`、`residual-audit.json`）、および生成マニフェストを確認できます。
