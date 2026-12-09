# Seakeep 开发命令。质量门禁唯一入口是 make check。
# Windows：在 Git Bash 里运行（make、bash 均已具备）；CI 三平台跑同一套脚本。

GO      ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  = -ldflags "-X github.com/wzxsdf/seakeep/internal/cli.version=$(VERSION)"

.PHONY: check test bench build run check-docs help

check: ## 提交前必须全绿：格式、vet、lint、race 测试、三平台构建、文档一致性
	bash scripts/check.sh

test: ## go test -race -count=1 ./...
	$(GO) test -race -count=1 ./...

bench: ## 基准测试（与基线比较用 benchstat）
	$(GO) test -bench=. -benchmem -run='^$$' ./...

build: ## 产出 bin/seakeep（版本经 -ldflags -X 注入）
	@mkdir -p bin
	$(GO) build $(LDFLAGS) -o bin/seakeep$(shell $(GO) env GOEXE) ./cmd/seakeep

run: ## 本地启动 serve（T1.4 之前为未实现桩，预期报错退出）
	$(GO) run ./cmd/seakeep serve

check-docs: ## 死链、ADR 索引、契约覆盖表与测试名一致性
	$(GO) run ./tools/doccheck

help: ## 显示各目标说明
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  %-10s %s\n",$$1,$$2}'
