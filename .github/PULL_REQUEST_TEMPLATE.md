## 概要 / Summary

<!-- 変更の目的と内容を簡潔に記載してください / Briefly describe the purpose and contents of this change -->

## 変更種別 / Type of Change
- [ ] bug fix
- [ ] enhancement / feature
- [ ] security / dependency update
- [ ] docs / CI / refactor

## 確認チェックリスト / Verification Checklist
- [ ] `make lint` が通過している / `make lint` passes
- [ ] `make test` が通過している / `make test` passes
- [ ] `make build` が通過している / `make build` passes
- [ ] `make vulncheck` が通過している / `make vulncheck` passes
- [ ] ランタイム・ガードレール・Operator の挙動変更がある場合、分離 `kind` クラスタで `make e2e && make kind-down` を確認した（`~/.kube/config` 未変更） / Verified `make e2e && make kind-down` on isolated `kind` cluster if runtime/guardrail/operator behavior changed (`~/.kube/config` untouched)
- [ ] ドキュメント変更時に英語版（`*.md`）と日本語版（`*.ja.md`）の両方を同期更新した / Updated both English (`*.md`) and Japanese (`*.ja.md`) docs when applicable
