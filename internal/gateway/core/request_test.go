package core

import (
	"bytes"
	"errors"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wzxsdf/seakeep/internal/protocol/anthropic"
	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m) // 与 cli/sse 包同一模式：测试不留 goroutine
}

// newBytes 生成 n 字节的伪随机内容（固定种子；testutil 迁移挂账 T3.1）。
func newBytes(t *testing.T, n int, seed int64) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.New(rand.NewSource(seed)).Read(b); err != nil {
		t.Fatalf("生成随机内容失败: %v", err)
	}
	return b
}

func TestReadRequest_LimitsBoundary(t *testing.T) {
	cases := []struct {
		name    string
		bodyLen int
		limit   int64
		wantErr error
	}{
		{"恰好等于上限放行", 64, 64, nil},
		{"超限一字节拒绝", 65, 64, ErrBodyTooLarge},
		{"空体放行", 0, 64, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(newBytes(t, tc.bodyLen, 1)))
			req, err := ReadRequest(r, tc.limit)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want ErrBodyTooLarge", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadRequest 意外失败: %v", err)
			}
			if !bytes.Equal(req.Body, newBytes(t, tc.bodyLen, 1)) {
				t.Fatal("请求体字节被改动（C9 的前提：Body 是原样字节）")
			}
		})
	}
}

func TestReadRequest_SnapshotImmutable(t *testing.T) {
	const body = `{"model":"claude-sonnet-4-5","stream":true,"max_tokens":64,
"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`
	r := httptest.NewRequest(http.MethodPost, "/v1/messages?beta=true", strings.NewReader(body))
	r.Header.Set("Anthropic-Version", "2023-06-01")
	r.Header.Add("Anthropic-Beta", "prompt-caching-2024-07-31")
	r.Header.Set("Authorization", "Bearer sk-ant-fake")

	req, err := ReadRequest(r, DefaultMaxRequestBody)
	if err != nil {
		t.Fatalf("ReadRequest: %v", err)
	}

	// 读取后再改原请求：快照必须纹丝不动（「不可变 Request」的字面含义）。
	r.Header.Set("Anthropic-Beta", "injected")
	r.Header.Del("Authorization")
	r.Header.Set("X-Injected", "later")

	if got := req.Header.Get("Authorization"); got != "Bearer sk-ant-fake" {
		t.Fatalf("Authorization = %q，被读取后的改动影响", got)
	}
	if got := req.Header.Values("Anthropic-Beta"); len(got) != 1 || got[0] != "prompt-caching-2024-07-31" {
		t.Fatalf("Anthropic-Beta = %v，快照被污染", got)
	}
	if req.Header.Get("X-Injected") != "" {
		t.Fatal("快照里出现了读取之后注入的头")
	}
	if req.Meta.Model != "claude-sonnet-4-5" || !req.Meta.Stream {
		t.Fatalf("Meta 解析不符: %+v", req.Meta)
	}
	if req.MetaErr != nil {
		t.Fatalf("合法 body 的 MetaErr = %v", req.MetaErr)
	}
	if req.Path != "/v1/messages" || req.RawQuery != "beta=true" {
		t.Fatalf("path/query = %q / %q，未按收到时快照", req.Path, req.RawQuery)
	}
	if req.Method != http.MethodPost {
		t.Fatalf("Method = %q", req.Method)
	}
}

func TestReadRequest_InvalidJSONRecordedNotFatal(t *testing.T) {
	// C9/C13 的前提：解析失败不影响字节转发，只影响遥测摘要（request.go 同口径）。
	const body = "这不是 JSON {{"
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req, err := ReadRequest(r, DefaultMaxRequestBody)
	if err != nil {
		t.Fatalf("非法 body 不该在读取阶段失败: %v", err)
	}
	if !errors.Is(req.MetaErr, anthropic.ErrInvalidBody) {
		t.Fatalf("MetaErr = %v, want ErrInvalidBody", req.MetaErr)
	}
	if string(req.Body) != body {
		t.Fatalf("body = %q，被改动", req.Body)
	}
}
