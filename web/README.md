# web/

T4.3（Web UI v1）实现时填充。约定（设计 §8.6）：

- `html/template` + 原生 JS + 内嵌 uPlot/SVG；**无 CDN、无构建链**；
- 所有输出经模板转义（AGENTS.md 安全：XSS 防护）；
- 通过 `embed` 打进单二进制，三个页面：总览、会话时间线、请求详情。

在此之前此目录为空是预期状态。
