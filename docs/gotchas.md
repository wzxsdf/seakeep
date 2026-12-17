# gotchas.md · 踩坑录

> 规则（AGENTS.md）：只记录**真实遇到**的坑，不许编造。
> 格式：日期 · 现象 · 根因 · 处置 · 以后怎么办。

| 日期 | 现象 | 根因 | 处置 · 以后怎么办 |
| - | - | --- | --- |
| 2026-12-09 | 新装 Go 1.27.5 后 `go run` 报 `GetFileAttributesEx D:\GoCache\tmp: The system cannot find the file specified` | 机器残留旧环境变量 `GOTMPDIR/GOMODCACHE/GOCACHE/GOPATH` 指向 `D:\GoCache\*`，但 `tmp` 子目录从未创建（疑似当年为 GoLand 配置后卸载了 Go） | `mkdir -p D:\GoCache\tmp`，尊重原意图（缓存放 D 盘）；以后在换新机器时先检查 `go env` 与系统变量的组合 |
| 2026-12-09 | `go install golangci-lint@latest` 失败：校验模块时对 `sum.golang.google.cn` 的连接被反复 RST（模块本体经 goproxy.cn 下载正常） | `GOSUMDB=sum.golang.google.cn` 需要直连该镜像拉取校验数据，本机网络对它不稳定；而 goproxy.cn 本身支持代理 `sum.golang.org` 的校验数据 | `go env -w GOSUMDB=sum.golang.org`（校验数据走 goproxy.cn 的 `/sumdb/` 端点），保留完整性校验；02 的 T0.1 说明已同步更正。以后遇到「下载成功但 verify 失败」先查 SUMDB 路由，不要关校验 |
| 2026-12-09 | `go test -race` 的测试二进制无法启动，退出码 `0xc0000139`（入口点未找到） | 本机旧 MinGW（gcc 8.1.0，2018 年 posix-sjlj）与新 Go 的 race 运行时不兼容 | 换新版 MinGW-w64 UCRT（winlibs gcc 16.2.0 → `D:\mingw64-ucrt`），Git Bash 里经 `~/.bashrc` 前置生效。`-race` 在 Windows 上依赖 cgo 工具链，「纯 Go 项目就不需要 gcc」的想法不成立 |
| 2026-12-09 | 换 winlibs gcc 16.2.0 后 ld 仍报 `cannot find crt2.o / crtbegin.o`，但文件明明存在 | MinGW 安装在含中文的路径（`C:\Users\魏子轩\sdk\...`），GNU ld 对非 ASCII 路径处理失败 | 工具链一律装在纯 ASCII 路径（`D:\mingw64-ucrt`），移过去后立即恢复正常。以后给 Windows 装任何 GNU 工具链先看路径 |
| 2026-12-09 | GitHub CI 首跑：windows runner 上 `gofmt -l` 把**每一个** .go 文件都判为未格式化（本机与 macos 都正常） | runner 检出时 `core.autocrlf=true` 把文本文件转成 CRLF，gofmt 要求 LF；本机没事是因为设过 `core.autocrlf=false`——不能指望每个环境都设 | 新增 `.gitattributes` 强制代码文件 `eol=lf`，让仓库自带行尾规则而不是依赖各机器配置。**仓库里的跨平台约定必须写在仓库里** |
| 2026-12-09 | golangci-lint-action `version: latest` 装了 v1.64.8 且 exit 3；改成 `v2.15.0` 后又报 `invalid version string` | `latest` 被解析到 v1 的最新 release；且 action **v6 不支持 golangci-lint v2**，错误信息明确指路 v7 | 升 `golangci/golangci-lint-action@v7` + 固定 `version: v2.15.0` 后全绿。教训：action 主版本要和工具大版本配套，`latest` 是三义性的 |
| 2026-12-13 | T1.6 会话里 `-race` 又报 `0xc0000139`——旧坑复发；`which gcc` 解析到 `/d/mingw64/bin` 的 gcc 8.1.0 | `~/.bashrc` 的 PATH 前置**不是所有 shell 都生效**（本次工具调起的非交互 shell 没吃到；PATH 里旧 MinGW 路径仍在前面） | 每个 shell 里显式 `export PATH="/d/mingw64-ucrt/bin:$PATH"` 再跑 `make check`/race 测试；判断依据用 `which gcc`（要看到 ucrt 16.2.0），不要假设 profile 已生效。2026-12-09 的修复手段在非 login shell 下不可靠 |
| 2026-12-13 | 连续三个 PR 的落账证据数字与实测不符：T1.2 子用例计数、T1.6「注入期间其余测试不受累」（实为两层同红）、T1.7 红阶段「6 败」（实为 7）与「~190 行」（实为 281 insertions）——全部被审查者实测纠正 | 数字来自计划期估算或记忆，落账时没有用**当次命令的原始输出**复核；「证据而非断言」（手册 §1.4）对实现者自己同样约束 | 元规则：证据数字必须**复制粘贴自当次命令输出**，不许手抄或估算；落账前 grep 复核一遍。给审查者的提示：数字类声明（行数、计数、红绿名单）优先实测——这是本仓库已连续三次跌倒的地方 |
| 2026-12-14 | 测试里用零值 `expfmt.TextParser{}` 解析 promhttp 文本输出，解析器自身 panic：`IsValidMetricName` 空指针（prometheus/common v0.72.0） | common v0.72 起 `TextParser` 零值的名称校验方案为 nil，直接解析即崩——不再是「构造即用」的类型 | 用 `expfmt.NewTextParser(model.NameValidationScheme)` 显式传校验方案（与 promhttp 暴露侧同款）。以后升级 prometheus 系依赖时，凡「零值可用」的解析器先查 changelog |
| 2026-12-15 | T2.1 审查 minor-1/2：PR 声明 cli 覆盖率 92.1%（实为 74.7%，抄串 core 数字）、实现行数「+540/−52」（任何口径都不成立，实测 +504/−47） | 2026-12-13 刚立的元规则（证据数字复制粘贴自当次输出、落账前 grep 复核）在**同批次工作里又犯**——写 PR 正文时从记忆取数而不是回到终端输出取数 | 元规则升级为**硬动作**：PR/任务包里每个数字落笔前，必须在同一会话重跑取数命令并把输出贴进草稿再引用；覆盖率类数字特别危险（同命令多个包各有一个数字，极易串行） |
| 2026-12-17 | T2.3 审查 critical-1：cli 测试包级 `var cliNow = time.Now()`——每日 00:00–03:00（宿主时区）make check 必红（事件锚点 -1h/-30m 落进「昨天」，days:1 窗口 0 行），审查者 00:06 连续三次独立复现 | 「时间与随机数必须注入」的规则又凭「测试跑在白天」的侥幸绕过了——同仓库第三次跌进挂钟坑（T1.5、T2.1 critical 同类）；讽刺的是同 PR 的 store 侧测试用了固定时钟（带注释），cli 侧没照抄隔壁的正确手法 | 测试锚点一律**固定时刻**（`time.Date(...)` + 注释说明来历），真实时间只出现在生产装配层；复审手段：挂钟类测试在 00:00–03:00 或 CI UTC 相位必红——看到「窗口/今日/按日」语义的测试先查时钟来源再跑 |
