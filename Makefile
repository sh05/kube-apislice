SHELL := /bin/zsh
KIND_CLUSTER ?= apislice-e2e
KUBECONFIG_E2E ?= $(CURDIR)/.tmp/kind-kubeconfig.yaml
CONTEXT_E2E := kind-$(KIND_CLUSTER)
CONTROLLER_GEN := $(CURDIR)/bin/controller-gen

.PHONY: tools build test kind-up kind-down e2e

tools:
	@mkdir -p bin
	@test -x $(CONTROLLER_GEN) || GOBIN=$(CURDIR)/bin go install sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0

build:
	@mkdir -p bin
	go build -o bin/apislice ./cmd/apislice
	go build -o /dev/null ./cmd/staging-policy-controller
	cd examples/app-operator && go build -o /dev/null ./...

test: tools
	go mod tidy
	go test -v ./internal/... ./cmd/...
	cd examples/app-operator && go test ./...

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
