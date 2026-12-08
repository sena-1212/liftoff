# 로컬 개발 환경(dev/compose.yaml)의 PostgreSQL을 기본 테스트 DB로 쓴다.
export LIFTOFF_TEST_DATABASE_URL ?= postgres://liftoff:liftoff@127.0.0.1:15432/liftoff?sslmode=disable

# CI(.github/workflows/checks.yml의 lint job)와 같은 golangci-lint 버전.
GOLANGCI_LINT_VERSION ?= v2.15.0

.PHONY: dev-up dev-down build test e2e lint image

dev-up: ## PostgreSQL과 kamal-proxy를 띄운다
	docker compose -f dev/compose.yaml up -d --wait

dev-down:
	docker compose -f dev/compose.yaml down

build:
	go build ./...

test: ## go vet과 단위 테스트. 테스트 하나: make test RUN=TestName PKG=./internal/api/
	go vet ./...
	go test -race $(if $(RUN),-run '$(RUN)') $(or $(PKG),./...)

e2e: ## 실제 Docker와 kamal-proxy를 쓰는 시험. 일부만: make e2e RUN='ProxyFacts'
	go vet -tags e2e ./test/e2e/
	go test -tags e2e -count=1 -timeout 30m $(if $(RUN),-run '$(RUN)') ./test/e2e/

lint: ## CI와 같은 버전의 golangci-lint를 Docker로 실행한다(.golangci.yml)
	docker run --rm -v "$(CURDIR)":/app -w /app -v liftoff-golangci-cache:/root/.cache \
		golangci/golangci-lint:$(GOLANGCI_LINT_VERSION) golangci-lint run

image: ## 서버·에이전트 이미지를 로컬 Docker에 빌드한다(liftoff-server:dev, liftoff-agent:dev)
	docker buildx build --target server -t liftoff-server:dev --load .
	docker buildx build --target agent -t liftoff-agent:dev --load .
