# Contributing to kube-apislice

`kube-apislice` へのコントリビューションありがとうございます！Pull Request を出す前に、以下のルール・手順を確認してください。

## 重要ルール（安全運用）
- **ローカルの `~/.kube/config` や既存 `kubectl` context（本番・開発クラスタ）は絶対に変更・参照しないでください。**
- E2E テストは必ず分離した一時 `kind` クラスタ（`apislice-e2e` / `.tmp/kind-kubeconfig.yaml`）を使い、完了後に `make kind-down` で後始末します。

## ローカル開発・検証手順

前提ツール: Go `1.27`（`go.mod` の `toolchain` により自動取得可）、`golangci-lint v2`、Docker、`kind`、`kubectl`、`kustomize`。

```bash
# 静的解析（go vet + golangci-lint）
make lint

# ユニットテスト（クラスタ不要）
make test

# 全バイナリビルド
make build

# 脆弱性スキャン（ルート + examples/app-operator）
make vulncheck

# 分離 kind クラスタでの E2E 実行と後始末
make e2e
make kind-down
```

## 注意事項
- `examples/app-operator/` の Go コードを変更する場合は、`e2e/fixtures/pr-*.patch` との互換性を崩さないよう注意してください。
- セキュリティ脆弱性を発見した場合は、公開 Issue ではなく [SECURITY.md](SECURITY.md) に記載の **GitHub Private Vulnerability Reporting** から報告してください。

## PR チェックリスト
- [ ] `make lint && make test && make build && make vulncheck` がすべて通っている
- [ ] 挙動変更や CRD / ガードレール変更がある場合、ユニットテストおよび必要に応じた E2E（`make e2e && make kind-down`）を通している
- [ ] CLI フラグや契約を変更した場合、`README.md` を更新している
- [ ] 一時ファイル（`.tmp/` 等）や個人環境設定が含まれていない

---

## English Summary

Thank you for contributing to `kube-apislice`!

- **Never touch `~/.kube/config` or existing `kubectl` contexts.** Always run E2E tests against the isolated `kind` cluster (`make e2e`) and clean up with `make kind-down`.
- Before opening a PR, run `make lint && make test && make build && make vulncheck` (and `make e2e && make kind-down` when changing runtime/guardrail/operator behavior).
- Keep `examples/app-operator/` compatible with `e2e/fixtures/pr-*.patch`.
- Report security issues privately via [SECURITY.md](SECURITY.md), never in public issues.
