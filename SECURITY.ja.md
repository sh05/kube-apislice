# セキュリティポリシー

[English](SECURITY.md) | 日本語

## サポート対象バージョン

セキュリティ修正は最新マイナーリリース系列および `main` ブランチを対象に提供されます。

| バージョン | サポート状況 |
| --- | --- |
| `main` | 対象 |
| 最新リリース | 対象 |
| それ以前のリリース | 対象外 |

## 脆弱性の報告方法

セキュリティ脆弱性は公開の GitHub Issue、Pull Request、または Discussions には **絶対に投稿しないでください**。

**[GitHub Private Vulnerability Reporting](https://github.com/sh05/kube-apislice/security/advisories/new)**（[Security Advisories](https://github.com/sh05/kube-apislice/security/advisories) → Report a vulnerability）から非公開で報告してください。可能であれば以下の情報を含めてください:

- 影響を受けるコンポーネントおよびバージョン／コミット
- 再現手順または PoC
- 想定されるセキュリティ境界への影響（RBAC バイパス、VAP バイパス、guardrail 回避、削除時の早期撤去など）
- 推奨される緩和策・修正案（ある場合）

## 対応プロセスと目標タイムライン

- **初回受領確認**: 3 営業日以内
- **トリアージと状況共有**: 7 日以内
- **修正と公開**: 非公開で修正を協調実施し、検証完了後にセキュリティリリースおよびアドバイザリを公開

## セキュリティ境界とスコープ

`kube-apislice` は共有マルチテナントステージングクラスタ向けに以下の多層防御を提供します:

1. 適用前の静的 guardrail（`internal/guardrail`）: 厳格な RBAC allowlist（`extraAllowedResources` は禁止 API Group、`group` モード時の `baseGroup`、`secrets`、`*` を上書き不可）、Webhook 制約、conversion webhook 制約、PSA `restricted` ワークロードハードニング、`apislice-apiproxy` サイドカー閉じ込め、および `shard` モード保護を強制します。
2. 5 種のプラットフォーム `ValidatingAdmissionPolicy`（[`deploy/base/vaps.yaml`](deploy/base/vaps.yaml)）: `apislice-routing-label-guard`、`apislice-namespace-fencing`、`apislice-workload-fencing`、`apislice-platform-gc-guard`、`apislice-state-guard`。
3. `apislice-operator` によるゼロトラスト再検証: クラスタリソース作成前の guardrail 再検査、CI の `spec.apiProxy.image` 上書きを制限する `--allowed-proxy-images` 強制、およびプラットフォーム Namespace 内の `previewslices` / `configmaps` のみに限定された低権限 CI 投入。

信頼境界の詳細分析と 13 シナリオの攻撃マトリクス（Kubernetes の VAP 自己評価免除を含む）については [`docs/threat-model.ja.md`](docs/threat-model.ja.md) を参照してください。

**明示的な非対象（Out of Scope）**: 共有クラスタ上の API Group 分離は、**信頼できない PR コード実行用のセキュリティサンドボックスではありません**。プレビュー Controller Pod 内での任意コード実行はホストカーネル、クラスタネットワーク、API Server 攻撃面を共有します。信頼できないワークロードには専用の一時クラスタを利用してください。

## リリースの検証方法

リリースバイナリには `checksums.txt` が同梱され、バイナリ・コンテナイメージの両方に `actions/attest@v4` で生成された SLSA ビルド来歴証明が付与されます:

```bash
# ダウンロードしたリリースバイナリの SHA-256 チェックサム検証
sha256sum -c checksums.txt

# バイナリまたはコンテナイメージの SLSA 来歴証明検証
gh attestation verify apislice-linux-amd64 --repo sh05/kube-apislice
gh attestation verify oci://ghcr.io/sh05/kube-apislice:<version> --repo sh05/kube-apislice
```
