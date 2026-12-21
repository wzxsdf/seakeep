// Package cachehealth 负责缓存健康的判定与口径（01 §8.3、02 T2.5；T2.5a 落地）。
//
// 职责：相邻轮的**分层 diff**——同一会话相邻两次请求，比较 system 块哈希序列、
// tools 定义哈希序列、messages 逐条哈希（原始 JSON 切片的 SHA-256 截短，ADR-0009
// 明文结账「结构哈希不是内容」）——判定变化层（system / tools / conversation_prefix /
// append_only，02 口径四类），以及命中率口径（拍板口径 1：分子 = 缓存读，分母 =
// 未缓存输入 + 缓存读 + 两类缓存写；只统计拿到上游 usage 的请求；输出不进分母）。
//
// 缓存归因只有网关能做：它能看到连续两轮的请求体，而客户端看不到自己的变化、
// API 也不会告知。本包是纯函数零依赖（不 import protocol / telemetry / store——
// 调用方各自映射 Turn / Sums），测试不需要库也不需要网络。
//
// 诚实边界：哈希序列封顶保留前缀（protocol.MaxLayerFacts=256），判定只覆盖已存
// 哈希，尾部不可知如实标注（TailUnverified / Incomparable）；「无信息」（空序列）
// 绝不解读为「无变化」。序列缩短（含上下文压缩裁剪）按「不再纯追加」归入
// PrefixChanged。TTL 归因提示（append_only 却大量缓存写 + 间隔超过 TTL → 疑似
// 过期）归 T2.5b，本包暂不判定。归因结论与 usage 表现的对照是 T2.5b 的 E5 报告。
package cachehealth
