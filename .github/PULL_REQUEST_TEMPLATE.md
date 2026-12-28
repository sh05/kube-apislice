## 概要

<!-- 変更の目的と内容を簡潔に記載してください -->

## 変更種別
- [ ] bug fix
- [ ] enhancement / feature
- [ ] security / dependency update
- [ ] docs / CI

## 確認チェックリスト
- [ ] `make lint` が通過している
- [ ] `make test` が通過している
- [ ] `make build` が通過している
- [ ] `make vulncheck` が通過している
- [ ] ランタイム・ガードレール・Operator の挙動変更がある場合、分離 `kind` クラスタで `make e2e && make kind-down` を確認した（`~/.kube/config` 未変更）
- [ ] 必要に応じて `README.md` を更新した
