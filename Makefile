SHELL := /bin/bash
.DEFAULT_GOAL := help

.PHONY: help ci fmt test cover lint build docker-build smoke mod-check fmt-check workflows openspec

help: ## Show targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | sed 's/:.*## /\t/' | column -t -s $$'\t'

ci: mod-check fmt-check lint cover workflows smoke ## Run all CI checks (same scripts as ci.yml)

mod-check: ## Verify go.mod/go.sum tidiness without modifying files
	@scripts/ci/check-mod.sh

fmt-check: ## Fail if any Go file is not gofmt-formatted
	@scripts/ci/check-fmt.sh

fmt: ## Format all Go files
	gofmt -w .

lint: ## Run go vet, golangci-lint and go build
	@scripts/ci/lint.sh

test: ## Run all tests with the race detector
	go test -count=1 -race ./...

cover: ## Run race tests with coverage and the 90% gate
	@scripts/ci/test-cover.sh
	@go run github.com/vladopajic/go-test-coverage/v2@v2.23.1 --config=.testcoverage.yml

workflows: ## Validate workflows with actionlint, Compose config, workflow tests and strict OpenSpec validation
	@scripts/ci/workflows.sh

openspec: ## Strictly validate active OpenSpec changes
	@scripts/ci/openspec.sh

build: ## Build the local model-sync binary
	mkdir -p bin
	go build -o bin/model-sync ./cmd/model-sync

docker-build: ## Build the local Docker image
	docker build -t model-sync:local .

smoke: ## Build the image and run the dry-run container smoke test against a local fixture
	@scripts/ci/smoke.sh
