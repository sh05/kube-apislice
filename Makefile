SHELL := /bin/bash
KIND_CLUSTER ?= apislice-e2e
KUBECONFIG_E2E ?= $(CURDIR)/.tmp/kind-kubeconfig.yaml
CONTEXT_E2E := kind-$(KIND_CLUSTER)
CONTROLLER_GEN := $(CURDIR)/bin/controller-gen
VERSION ?= dev
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X github.com/sh05/kube-apislice/internal/version.Version=$(VERSION) \
	-X github.com/sh05/kube-apislice/internal/version.Commit=$(COMMIT) \
	-X github.com/sh05/kube-apislice/internal/version.Date=$(DATE)

.PHONY: tools build test tidy lint vulncheck kind-up kind-down e2e

tools:
	@mkdir -p bin
	@test -x $(CONTROLLER_GEN) || GOBIN=$(CURDIR)/bin go install sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0

build:
	@mkdir -p bin
	go build -ldflags "$(LDFLAGS)" -o bin/apislice ./cmd/apislice
	go build -ldflags "$(LDFLAGS)" -o bin/apislice-operator ./cmd/apislice-operator
	go build -o /dev/null ./cmd/staging-policy-controller
	cd examples/app-operator && go build -o /dev/null ./...
	cd examples/vanilla-operator && go build -o /dev/null ./...

tidy:
	go mod tidy
	cd examples/app-operator && go mod tidy
	cd examples/vanilla-operator && go mod tidy

lint:
	go vet ./api/... ./internal/... ./cmd/...
	go vet -tags=e2e ./e2e/...
	cd examples/app-operator && go vet ./...
	cd examples/vanilla-operator && go vet ./...
	golangci-lint run --build-tags=e2e ./api/... ./internal/... ./cmd/... ./e2e/...
	cd examples/vanilla-operator && golangci-lint run --config ../../.golangci.yml ./...

test: tools
	go test -race -v ./api/... ./internal/... ./cmd/...
	cd examples/app-operator && go test -race ./...
	cd examples/vanilla-operator && go test -race ./...

vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...
	cd examples/app-operator && go run golang.org/x/vuln/cmd/govulncheck@latest ./...
	cd examples/vanilla-operator && go run golang.org/x/vuln/cmd/govulncheck@latest ./...

kind-up:
	@mkdir -p .tmp
	@if ! kind get clusters | grep -qx "$(KIND_CLUSTER)"; then \
		kind create cluster --name "$(KIND_CLUSTER)" --kubeconfig "$(KUBECONFIG_E2E)"; \
	else \
		kind export kubeconfig --name "$(KIND_CLUSTER)" --kubeconfig "$(KUBECONFIG_E2E)"; \
	fi
	@kubectl --kubeconfig "$(KUBECONFIG_E2E)" --context "$(CONTEXT_E2E)" wait --for=condition=Ready node --all --timeout=120s

kind-down:
	@kind delete cluster --name "$(KIND_CLUSTER)" || true
	@rm -f "$(KUBECONFIG_E2E)"

e2e: tools build kind-up
	APISLICE_KUBECONFIG="$(KUBECONFIG_E2E)" \
	APISLICE_CONTEXT="$(CONTEXT_E2E)" \
	APISLICE_KIND_CLUSTER="$(KIND_CLUSTER)" \
	go test -v -timeout 15m -tags=e2e ./e2e/...
