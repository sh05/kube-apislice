# Contributing to kube-apislice

English | [日本語](CONTRIBUTING.ja.md)

Thank you for contributing to `kube-apislice`! Please review these rules and workflows before opening a Pull Request.
For a guided tour of the codebase architecture and package layout, see [docs/codebase-guide.md](docs/codebase-guide.md) ([日本語](docs/codebase-guide.ja.md)).

## Safety Rules

- **Never modify or reference your local `~/.kube/config` or existing `kubectl` contexts (production or dev clusters).**
- E2E tests must always run against the isolated temporary `kind` cluster (`apislice-e2e` / `.tmp/kind-kubeconfig.yaml`) and clean up via `make kind-down`.

## Local Development & Verification

Prerequisites: Go `1.27` (fetched automatically via `toolchain` in `go.mod`), `golangci-lint v2.15.0`, Docker, `kind`, `kubectl`, `kustomize`, and `helm`.

The repository contains **3 Go modules**:
- Root module (`.`): `api/`, `internal/`, `cmd/`, `e2e/`
- `examples/app-operator`
- `examples/vanilla-operator`

```bash
# Update go.mod / go.sum across all 3 modules (separated from `make test`)
make tidy

# Static analysis across all 3 modules + e2e (with -tags=e2e)
make lint

# Race-enabled unit tests across all 3 modules (no cluster required)
make test

# Build CLI, operator, staging controller, and both example operators
make build

# Reachable vulnerability scan across all 3 Go modules
make vulncheck

# Run full E2E suite (Proofs #1-#11) on isolated kind cluster and clean up
make e2e
make kind-down
```

## Guidelines

- Keep `examples/app-operator/*.go` compatible with `e2e/fixtures/pr-*.patch`.
- **Bilingual Documentation Parity**: Every standalone Markdown document has an English (`*.md`) and a Japanese (`*.ja.md`) counterpart with bidirectional language switcher links at the top. When modifying any standalone doc (`README.md`, `docs/onboarding.md`, `docs/threat-model.md`, `docs/codebase-guide.md`, `SECURITY.md`, `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md`), update both versions in the same PR. Automated drift tests in `internal/report/manifests_test.go` enforce link and invariant parity.
- Report security vulnerabilities privately via [SECURITY.md](SECURITY.md), never in public issues.

## PR Checklist

- [ ] `make lint && make test && make build && make vulncheck` pass
- [ ] For runtime, guardrail, or operator changes, `make e2e && make kind-down` pass on the isolated `kind` cluster (`~/.kube/config` untouched)
- [ ] Both English and Japanese (`*.ja.md`) docs are updated when CLI flags, contracts, architecture, or policies change
- [ ] No temporary artifacts (`.tmp/`, `bin/`, `examples/vanilla-operator/bin/`) or personal configs are committed
