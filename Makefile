# 로컬 개발 환경(dev/compose.yaml)의 PostgreSQL을 기본 테스트 DB로 쓴다.
export LIFTOFF_TEST_DATABASE_URL ?= postgres://liftoff:liftoff@127.0.0.1:15432/liftoff?sslmode=disable

.PHONY: dev-up dev-down build test e2e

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
