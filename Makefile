# 로컬 개발 환경(dev/compose.yaml)의 PostgreSQL을 기본 테스트 DB로 쓴다.
test: export LIFTOFF_TEST_DATABASE_URL ?= postgres://liftoff:liftoff@127.0.0.1:15432/liftoff?sslmode=disable

# CI(.github/workflows/checks.yml의 lint job)와 같은 golangci-lint 버전.
GOLANGCI_LINT_VERSION ?= v2.15.0
E2E_BIN_DIR := $(CURDIR)/bin/e2e

.PHONY: dev-up dev-down build test e2e e2e-proxyfacts e2e-faults lint image web-dev web-check

dev-up: ## PostgreSQL과 kamal-proxy를 띄운다
	docker compose -f dev/compose.yaml up -d --wait

dev-down:
	docker compose -f dev/compose.yaml down

build:
	go build ./...

test: ## go vet과 단위 테스트. 테스트 하나: make test RUN=TestName PKG=./internal/api/
	go vet -tags liftoff_test ./...
	go test -tags liftoff_test -race $(if $(RUN),-run '$(RUN)') $(or $(PKG),./...)

e2e: ## 실행마다 PostgreSQL과 kamal-proxy를 띄우는 시험. 일부만: make e2e RUN='Isolation'
	go vet -tags e2e ./test/e2e/
	mkdir -p "$(E2E_BIN_DIR)"
	go build -tags liftoff_test -o "$(E2E_BIN_DIR)/" ./cmd/...
	LIFTOFF_E2E_BIN_DIR="$(E2E_BIN_DIR)" go test -tags e2e -count=1 -timeout 60m $(if $(VERBOSE),-v) $(if $(RUN),-run '$(RUN)') ./test/e2e/

e2e-proxyfacts: ## 기본 e2e에서 건너뛰는 kamal-proxy·Docker 동작 확인. 돌릴 때는 test/e2e/proxyfacts_test.go 주석에 있다
	LIFTOFF_E2E_PROXY_FACTS=1 $(MAKE) e2e RUN='^TestProxyFacts'

e2e-faults: ## 서버 두 대에 무작위 고장을 내는 시험(5분 이내). 같은 순서로 다시: make e2e-faults SEED=1. 돌릴 때는 test/e2e/faults_test.go 주석에 있다
	LIFTOFF_E2E_FAULTS=1 LIFTOFF_E2E_SEED=$(SEED) $(MAKE) e2e VERBOSE=1 RUN='^TestRandomFaults$$'

lint: ## CI와 같은 버전의 golangci-lint를 Docker로 실행한다(.golangci.yml)
	docker run --rm -v "$(CURDIR)":/app -w /app -v liftoff-golangci-cache:/root/.cache \
		golangci/golangci-lint:$(GOLANGCI_LINT_VERSION) golangci-lint run

image: ## 서버·에이전트 이미지를 로컬 Docker에 빌드한다(liftoff-server:dev, liftoff-agent:dev)
	docker buildx build --target server -t liftoff-server:dev --load .
	docker buildx build --target agent -t liftoff-agent:dev --load .

# 패키지의 설치 스크립트는 실행하지 않는다.
web/node_modules/.package-lock.json: web/package.json web/package-lock.json
	cd web && npm ci --ignore-scripts
	@touch $@

web-dev: web/node_modules/.package-lock.json ## 화면 개발 서버(http://localhost:5173). /api는 로컬 서버로 넘긴다
	cd web && npm run dev

web-check: web/node_modules/.package-lock.json ## 화면의 형식·타입 검사, 시험, 빌드
	cd web && npm run lint && npm run typecheck && npm test && npm run build
