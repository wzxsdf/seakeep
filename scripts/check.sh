#!/usr/bin/env bash
# 质量门禁：提交前必须全绿。make check 与 CI 跑同一个脚本，保证「本地 == CI」。
# 任一步失败即非零退出；golangci-lint 未安装时降级为显式 SKIP（CI 上强制安装）。
set -u
fail=0

step() { printf '\n== %s ==\n' "$1"; }
record() {
  if [ "$1" -ne 0 ]; then printf '[FAIL] %s\n' "$2"; fail=1
  else printf '[ OK ] %s\n' "$2"; fi
}

step "1/6 gofmt"
unformatted="$(gofmt -l .)"
[ -z "$unformatted" ]; record $? "gofmt${unformatted:+（未格式化: $unformatted）}"

step "2/6 go vet"
go vet ./...; record $? "go vet ./..."

step "3/6 golangci-lint"
if command -v golangci-lint >/dev/null 2>&1; then
  golangci-lint run; record $? "golangci-lint run"
else
  printf '[SKIP] 未安装 golangci-lint；CI 会强制执行。本地安装：go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest\n'
fi

step "4/6 go test -race（含 goleak 断言）"
go test -race -count=1 ./...; record $? "go test -race -count=1 ./..."

step "5/6 三平台交叉编译（CGO_ENABLED=0，modernc.org/sqlite 为纯 Go）"
tmp="$(mktemp -d)"
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -o "$tmp/seakeep-linux-amd64"       ./cmd/seakeep; r1=$?
GOOS=darwin  GOARCH=arm64 CGO_ENABLED=0 go build -o "$tmp/seakeep-darwin-arm64"      ./cmd/seakeep; r2=$?
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -o "$tmp/seakeep-windows-amd64.exe" ./cmd/seakeep; r3=$?
rm -rf "$tmp"
[ "$r1" -eq 0 ] && [ "$r2" -eq 0 ] && [ "$r3" -eq 0 ]; record $? "GOOS=linux/darwin/windows"

step "6/6 文档一致性（死链/锚点、ADR 索引、契约覆盖）"
go run ./tools/doccheck; record $? "doccheck"

printf '\n'
if [ "$fail" -ne 0 ]; then echo 'check: FAIL'; exit 1; fi
echo 'check: all green'
