# mock 录制导出格式（v1）

`seakeep mock --script <yaml>` 在脚本的 `record.out` 指定的文件里，把收到的每个请求
写成**一行 JSON**（JSONL）。本格式是 `agent --replay`（M5）与 `lab`（M3+）共同遵守的
契约；变更必须同步本文件并经人确认。

## 一行的形状

```json
{"time":"2026-12-09T12:00:00.123456789Z","method":"POST","path":"/v1/messages","query":"beta=true",
 "headers":{"content_type":"application/json","user_agent":"claude-cli/1.0","anthropic_version":"2023-06-01","traceparent":"00-...-01"},
 "body":"{\"model\":\"claude-sonnet-4-5\",\"max_tokens\":64,...}","body_encoding":"utf8","body_bytes":123}
```

| 字段 | 含义 |
| - | - |
| `time` | 请求到达时刻，UTC，RFC3339Nano。**录制文件含真实时间，不属于确定性范围**；验收 2 的「逐字节相同」只约束 mock 的响应字节 |
| `method` / `path` / `query` | HTTP 请求行 |
| `headers` | 白名单头（见下），键名为小写下划线形式 |
| `body` | 请求体原文；UTF-8 合法时原样（`utf8`），否则 base64（`base64`） |
| `body_bytes` | 请求体字节数 |

## 头白名单（密钥不落地）

只记录以下头（存在才写）；其余一律丢弃，因此 `x-api-key`、`authorization`、`cookie`
等不可能出现在录制文件里：

| HTTP 头 | JSON 键 |
| - | - |
| `Content-Type` | `content_type` |
| `User-Agent` | `user_agent` |
| `Anthropic-Version` | `anthropic_version` |
| `Request-Id` | `request_id` |
| `X-Client-Request-Id` | `client_request_id` |
| `Traceparent` | `traceparent`（M4 链路关联要用，无敏感内容） |

## 其它约定

- 写失败不阻塞响应：该行丢弃并计数（`Recorder.Dropped()`），遵循「遥测不影响请求」契约。
- 请求先录制后应答；录制顺序即到达顺序。
- 录制文件以 `O_TRUNC` 打开：mock 每次启动清空同路径的上次录制，不做追加——
  需要保留历史时，在脚本里换文件名或启动前轮转。
- 回放方（`agent --replay` / `lab`）应按 `path` + `body` 里的 `model` 路由，
  `time` 仅用于展示与排序，不参与复现。
