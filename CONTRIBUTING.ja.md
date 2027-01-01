# kube-apislice へのコントリビューションガイド

[English](CONTRIBUTING.md) | 日本語

`kube-apislice` へのコントリビューションありがとうございます！Pull Request を作成する前に、以下のルールと手順を確認してください。
リポジトリ全体の構造とコードの読み方は [docs/codebase-guide.ja.md](docs/codebase-guide.ja.md)（[English](docs/codebase-guide.md)）を参照してください。

## 重要ルール（安全運用）

- **ローカルの `~/.kube/config` や既存 `kubectl` context（本番・開発クラスタ）は絶対に変更・参照しないでください。**
- E2E テストは必ず分離した一時 `kind` クラスタ（`apislice-e2e` / `.tmp/kind-kubeconfig.yaml`）を使い、完了後に `make kind-down` で後始末します。

## ローカル開発・検証手順

前提ツール: Go `1.27`（`go.mod` の `toolchain` により自動取得可）、`golangci-lint v2.15.0`、Docker、`kind`、`kubectl`、`kustomize`、`helm`。

本リポジトリには **3 つの Go モジュール** があります:
- ルートモジュール（`.`）: `api/`、`internal/`、`cmd/`、`e2e/`
- `examples/app-operator`
- `examples/vanilla-operator`

```bash
# 全 3 モジュールの go.mod / go.sum を整理（`make test` から分離済み）
make tidy

# 全 3 モジュールおよび e2e（-tags=e2e）の静的解析（go vet + golangci-lint）
make lint

# 全 3 モジュールのユニットテスト（-race、クラスタ不要）
make test

# CLI・Operator・共有 staging Controller・両サンプル Operator のビルド
make build

# 全 3 モジュールの脆弱性スキャン（govulncheck）
make vulncheck

# 分離 kind クラスタでの E2E 実行（Proof #1〜#11）と後始末
make e2e
make kind-down
```

## 注意事項

- `examples/app-operator/*.go` を変更する場合は、`e2e/fixtures/pr-*.patch` との互換性を崩さないよう注意してください。
- **日英バイリンガルドキュメント同期**: 独立した Markdown ドキュメントには、英語版（`*.md`）と日本語版（`*.ja.md`）の両方を用意し、先頭に相互切り替えリンクを配置します。ドキュメント（`README`、`docs/onboarding`、`docs/threat-model`、`docs/codebase-guide`、`SECURITY`、`CONTRIBUTING`、`CODE_OF_CONDUCT`）を変更する際は、同一 PR 内で日英両方を更新してください。`internal/report/manifests_test.go` のドリフトテストがリンクと重要要件の一致を自動検証します。
- セキュリティ脆弱性を発見した場合は、公開 Issue ではなく [SECURITY.ja.md](SECURITY.ja.md)（[English](SECURITY.md)）に記載の **GitHub Private Vulnerability Reporting** から報告してください。

## PR チェックリスト

- [ ] `make lint && make test && make build && make vulncheck` がすべて通過している
- [ ] ランタイム・ガードレール・Operator の挙動変更がある場合、分離 `kind` クラスタで `make e2e && make kind-down` を通過している（`~/.kube/config` 未変更）
- [ ] CLI フラグ・契約・構成・ポリシー変更時に、英語版・日本語版（`*.ja.md`）の両方を更新している
- [ ] 一時ファイル（`.tmp/`、`bin/`、`examples/vanilla-operator/bin/`）や個人環境設定が含まれていない
