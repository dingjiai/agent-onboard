# `agent-onboard` 第一性原理与对抗式全仓审计报告（2026-12）

> [!NOTE]
> **历史归档快照（2026-12-13 · 基线 `5b515e6`）**：本文件仅保留全仓审计原始基线记录，不反映当前代码体量与已收口阶段；现行规范与最新进度请以 [HANDOFF.md](../../HANDOFF.md)、[产品共识](../product-decisions.md) 与 [工程路线图](../engineering-roadmap.md) 为准。

> **审计基线**：HEAD `5b515e6`（`2026-12-07` 至 `2026-12-13` 共 180 次提交）
> **审计方法**：全仓静态量化分析 + 5 个领域独立深度审计 + 6 份跨组对抗式源码逐行核验（只读，未修改任何代码、测试或脚本）。所有收录的缺陷与重构方案均已对照源码 `file:line`、生产调用链、仓库铁律（`AGENTS.md` / `.agents/rules/*.md`）以及外部权威规范（OpenAI Codex CLI、Anthropic Claude Code、Google Gemini API、`farion1231/cc-switch`）完成二次核实；被证伪或存在破坏风险的建议已单独归入第 6 章，防止误改。

---

## 1. 结论摘要与量化度量基线

### 1.1 核心判断

`agent-onboard` 在 7 天 180 次高频迭代中迅速完成了跨平台单文件、无管理员权限、双轨认证与 WebView2 工作台的核心能力，但“轻量、直白、零隐藏副作用”的初衷已被高速迭代期的补丁堆叠严重稀释：

1. **体量与定位失衡**：服务于 3–4 个固定 AI 编程助手的引导工具，已膨胀至 **280 个跟踪文件 / 87,687 LOC**（含 **41,616 LOC Go 生产代码**、**33,376 LOC Go 测试代码**、**4,792 LOC 一方前端**、**5,910 LOC 脚本**）。
2. **高频 Bug 温床高度集中**：近 1/3 的提交（59/180 = 32.8%）是 `fix`，`fix + refactor` 占 51.7%。复杂度与缺陷集中于少数巨型文件：`app.js`（2,617L / 333 `if`）、`gui/server.go`（1,522L）、`provider/client.go`（1,433L）、`msstore/installer.go`（1,333L）、`inspect/inspect.go`（1,128L）、`scripts/install.ps1`（1,044L / 243 `if`）以及 `verify/audit*`（1,913L 生产代码 + 15.7 KB JSON）。
3. **关键架构防线出现缺口**：
   - 铁律 #6（纯启动器）在 CLI/GUI/菜单三条启动路径上均被突破（启动前悄悄写预设或切换认证）。
   - `arch_boundary_test.go` 仅扫直接 `import` 且未覆盖 `internal/agents/...`，导致 `catalog` 经 `selfupdate` 和 `netutil` 两条传递链击穿 R6 纯跨平台边界，`antigravity` 跨边界直接导入 `internal/install`。
   - `engine.Engine` 已被顶死在棘轮上限（`43/43` 字段、`39/39` 导出字段，其中 **35 个零生产调用**），`internal/engine/` 囤积了 19 个测试文件 / **8,869 LOC**（全仓 26.6% 的 Go 测试）。
4. **对抗式核验总体计数**：
   - 经过去重与交叉核验，确认 **7 项 P0 严重缺陷**、**28 项 P1 真实 Bug/高危隐患**、**6 项架构铁律违背/规则冲突**；同时在复核中拦截了 **4 项误报（❌）**（含 1 项若照改会直接打坏微软商店版 Windows Terminal 的危险建议）及 **20+ 项需降级或补齐前置约束（⚠️）** 的条目。
5. **诚实可落地的净精简收益**（已扣除误报与不可强删耦合项）：
   - **基线方案（保留“模型防掺水审计工作台”）**：净减 **~4,000–5,000 Go 生产 LOC（-10%~12%）** + **~750 前端 LOC** + **~1,100–1,550 脚本 LOC** + **~3,000+ Go 测试 LOC**，合计 **~8,850–10,300 LOC**（并移除 20.9 KB 内嵌 `codex_prompt.md`）。
   - **若产品决策移除/外置“模型防掺水审计工作台”**：额外再减 **~2,063 Go 生产 LOC**（含 `verify/audit*`、`netprobe/audit.go`、GUI `/api/audit` 与 WebView 三模式窗口）+ **~408 前端 LOC + ~95 条 i18n + 934 测试 LOC + 15.7 KB JSON**，总减重达 **~12,250–13,800 LOC（全仓 -14%~16%）**。

### 1.2 全仓代码规模分布

| 类别 | 文件数 | LOC | 占比 | 体积 (KB) | 关键信号 |
| --- | ---: | ---: | ---: | ---: | --- |
| **Go 生产代码**（非 `*_test.go`） | 149 | 41,616 | 47.46% | 1,395.9 | 31 个生产包，1,484 个函数，5,481 处 `if/switch`（13.17/100L） |
| **Go 单元测试**（`*_test.go`） | 97 | 33,376 | 38.06% | 1,213.5 | 测产比 0.80x；`internal/engine/` 独占 8,869L（4.06x） |
| **一方前端 — GUI**（`app.js`/`i18n.js`/`index.html`/`app.css`） | 4 | 3,831 | 4.37% | 197.8 | `app.js` 单文件 2,617L（108.2 KB），0 `switch` / 333 `if` |
| **一方前端 — Web**（`web/index.template.html`/`worker.js`） | 2 | 961 | 1.10% | 44.9 | 官网引导页 + Cloudflare Worker |
| **第三方压缩前端**（`basecoat.min.css`） | 1 | 440 | 0.50% | 9.5 | 内嵌样式框架 |
| **交付测试脚本**（`vm-e2e.ps1`/`test-delivery.ps1`） | 2 | 3,613 | 4.12% | 199.1 | `vm-e2e.ps1` 2,184L（126.8 KB） |
| **生产/发布脚本**（`install.ps1`/`install.sh`/构建发布） | 5 | 2,297 | 2.62% | 100.5 | `install.ps1` 1,044L（48.3 KB，243 处 `if/elseif`） |
| **文档 / Markdown**（含 `codex_prompt.md`） | 7 | 789 | 0.90% | 72.0 | `codex_prompt.md` 占 275L / 20.4 KB |
| **数据 / 配置 / CI**（YAML / JSON / TOML） | 5 | 701 | 0.80% | 43.7 | `release.yml` 490L；`audit_bank.json` 33L / 15.7 KB |
| **其他**（`go.mod`/`go.sum`/`.ico`/`.svg`/`LICENSE` 等） | 8 | 63 | 0.07% | 45.2 | `go.mod` 严格维持 4 个直接依赖 |
| **全仓跟踪文件合计** | **280** | **87,687** | **100.00%** | **3,322.1** | **~49.0k 生产/资产 LOC + ~37.0k 测试 LOC** |

### 1.3 复杂度与 AI 迭代热点

- **Top 10 最大生产文件**：`app.js` (2,617L)、`gui/server.go` (1,522L)、`provider/client.go` (1,433L)、`msstore/installer.go` (1,333L)、`inspect/inspect.go` (1,128L)、`scripts/install.ps1` (1,044L)、`verify/audit.go` (916L)、`codex/config.go` (914L)、`claude/config.go` (910L)、`engine/engine.go` (816L)。
- **最高圈复杂度 / 最深嵌套 Go 生产函数**（全仓 17 个函数超过 150 行）：
  - `setup/install.go:337` `installNpmTargetLocked`：**cyclo=112**，315 LOC，67 `if`
  - `provider/client.go:1012` `probeAnthropicDualAuth`：**cyclo=95**，373 LOC，depth=6
  - `inspect/doctor.go:77` `CollectDoctorWithProbes`：**cyclo=82**，271 LOC，depth=6
  - `cmd/agent-onboard/main.go:140` `runWithDeps`：**cyclo=67**，178 LOC
  - `config/defaults.go:217` `SyncPresetsInMap`：**cyclo=63**，216 LOC，**depth=7**
  - `config/backup.go:540` `RestoreFiles`：cyclo=50，180 LOC，**depth=9**
- **Bug 磁铁文件（`fix` 提交占比最高）**：`.github/workflows/ci.yml`（6/10 = 60%）、`scripts/install.ps1`（11/19 = 58%）、`msstore/installer.go`（6/12 = 50%）、`verify/verify.go`（8/20 = 40%）、`provider/client.go`（9/24 = 38%）、`scripts/vm-e2e.ps1`（8/22 = 36%）、`detect/detect.go`（8/24 = 33%）、`gui/assets/index.html`（14/49 = 29%）、`gui/server.go`（10/37 = 27%）。
- **静态卫生基线**：`internal/` 共 1,090 个导出符号，其中 **287 个非方法导出符号在生产代码中无任何外部包调用者**，7 个完全死导出（`catalog.CompareVersion`、`catalog.TargetRecipesForOS`、及 `engine.go:35,40,43,45,55` 处 5 个废弃兼容别名）。

---

## 2. 已核实 P0 / P1 真实 Bug 与安全隐患清单

> 仅收录经 Phase 2 对抗式源码复核确认的真实缺陷；跨报告重复项已去重合并。

### 2.1 P0 级（严重数据丢失 / 运行时 Panic / 核心安装失效 / 零残留破坏）

| 编号 | 位置（`file:line`） | 核验 | 触发条件与影响 | 最小修复方向 |
|---|---|---|---|---|
| **P0-1** | `internal/agents/codex/config.go:789-800` | ✅ | **切换官方账号无条件屠杀用户所有其他 Provider**：`PrepareOfficialLogin()` 遍历 `doc["model_providers"]` 删除所有 `k != "openai"` 的表，用户手写的 `azure`/`ollama`/`openrouter`/公司网关全部蒸发（保险箱仅存单槽位无法找回）。 | 仅删除顶层 `model_provider` 与本工具托管的 `model_providers.custom` 节，严禁触碰其他自定义 provider 表。 |
| **P0-2** | `internal/agents/antigravity/config.go:505-514,562-585` | ✅ | **`Restore()` 反向重建 `env_baseline.json` 破坏零残留**：若用户初始已有含非空 `GEMINI_API_KEY` 的 `.agent-onboard.env`，`RestoreFiles` 删除 `backup-agent-onboard/` 并还原旧文件后，`syncBaselineEnv` 第 568 行**未检查 `isRestore`**，重新创建 `backup-agent-onboard/env_baseline.json` 并重写注册表。 | `syncBaselineEnv` 显式按 `isRestore` 分流：还原路径只恢复预读基线，绝不新建备份目录或 `env_baseline.json`。 |
| **P0-3** | `internal/agents/antigravity/config.go:470,502`<br>`platform_windows.go:10` / `platform_unix.go:14` | ✅ | **Antigravity 配置写入跨边界导入 `install`、全局明文投影且失败不回滚**：`Write()`/`PrepareOfficialLogin()` 在 `CommitFiles` 成功落盘**之后**才写 `HKCU\Environment`/Shell RC；一旦投影失败，已改写文件与备份目录不回滚，返回错误又导致 `state.json` 不更新，留下半写死状态与全局明文密钥风险。 | 立即将平台环境变量读写从 `internal/install` 抽离并补齐失败回滚；同时由负责人裁定是否改为启动期进程级注入（见第 4.3 节）。 |
| **P0-4** | `internal/agents/codex/model.go:13-27,96-285`<br>`internal/agents/codex/codex_prompt.md`<br>`internal/agents/codex/config.go:300-325` | ✅（附限定） | **内嵌 20.9 KB 过时上游 Prompt 并生成 ~540 KB `onboard-models.json`**：硬抄自 `openai/codex@2cf2a6a8`（Apache-2.0 仓内无 `NOTICE`），当 `CatalogModels` 非空时复制到最多 25 个模型条目并写死 25 个私有 `ModelInfo` 字段（如 `ctxWindow=272000`、`shell_type="shell_command"`、`apply_patch_tool_type="freeform"`），经 `model_catalog_json` 覆写 Codex 自身演进的提示词与工具契约。 | 前后端同步移除 `codex_prompt.md`、`onboard-models.json` 与 `CatalogModels` 持久化链路（内存中探测出的模型列表仍可用于前端下拉选填单个 `model`）。 |
| **P0-5** | `internal/install/msstore/installer.go:728-733,769,893-931` | ✅ | **FE3 Bundle 扩展名硬编码 `.msix` 导致商店包部署失败**：`resolveMicrosoftCDNPackages` 已解析出 `revisions[0].IsBundle` 却在返回值中丢弃；`downloadAndInstallMSIX` 仅凭无后缀 FE3 GUID URL 猜扩展名，恒落 `.msix`（依赖包恒为 `dep-%d.appx`），Windows `Add-AppxPackage` 部署 `.msixbundle`（如 Windows Terminal）时直接报错 `0x80073CF0`。 | 透传 `IsBundle`（或探测 ZIP 内 `AppxMetadata/AppxBundleManifest.xml`）决定 `.msixbundle`/`.appxbundle`/`.msix` 后缀，依赖包同理按真实类型与版本哈希命名。 |
| **P0-6** | `internal/redact/path.go:91-106` | ✅ | **`PathMasker.Mask` Unicode 大小写折叠切片 Panic**：在 `strings.ToLower(out)` 上算字节偏移，却直接用来切原串 `out[i:i+idx]` 并按 `len(r.Path)` 步进；遇到大小写折叠变长字符（如 `İ` U+0130、`K` U+212A）必切碎 UTF-8 或触发 `slice bounds out of range` 运行时 panic。 | 非 ASCII 场景改用预编译 `(?i)` 字面量正则（`regexp.QuoteMeta`）或按 rune 扫描，杜绝跨串复用字节下标。 |
| **P0-7** | `scripts/install.sh:11,68,95-111` | ✅ | **`install.sh` 脆弱 `tr/awk` JSON 解析会跨平台错偷 URL/SHA-256**：无大括号层级跟踪，某平台缺字段时会继续下读并静默窃取下一平台的 `url`/`sha256`，且会误抓嵌套的 `zip.url`；`wget` 缺 `--https-only` 防降级；`--force` 为空操作。 | 优先用 `python3` / `jq` 解析，纯 POSIX 回退改为带大括号深度跟踪的状态机 `awk`；`wget` 补 HTTPS 校验并移除或实现 `--force`。 |

### 2.2 P1 级（安全/注入、核心逻辑失效、状态/数据破坏、错误诊断、跨平台缺陷）

#### A. 安全、命令转义与密钥防护

| 编号 | 位置（`file:line`） | 核验 | 问题与触发条件 | 最小修复方向 |
|---|---|---|---|---|
| **P1-1** | `internal/cmdutil/command_windows.go:43-57,327-342`<br>`internal/launch/shell_windows.go:216-242` | ✅（P0→P1） | **`cmd.exe` 参数转义双处漏洞（引号逃逸 + `%VAR%` 展开）**：`quoteBatchArg` 调 `windows.EscapeArg` 输出 `\"`，`quoteCmdArg` 输出 `""`——`cmd.exe /c` / `/k` 均不识别二者且在双引号内依然展开 `%VAR%`，遇含 `"`/`%` 参数可触发命令注入或变量泄漏。 | 对 `.cmd`/`.bat` 拒绝含 `\r`/`\n`/`\x00`/`"`/`%` 的不安全参数或按 `cmd.exe` 词法严格转义；npm shim 优先直调 `node.exe` 绕开 `cmd.exe`。 |
| **P1-2** | `internal/gui/assets/app.js:1287-1299,2121-2127`<br>`internal/cfgflow/configure.go:168,194-197`<br>`internal/netprobe/probe.go:161-172` | ✅（去重合并） | **GUI 静默绕过后端“换 BaseURL 禁止复用旧密钥”防泄漏护栏**：前端 `resolveConfigPayload` 在掩码态下检测到 URL 变化就自动调 `/api/profile/key` 取明文 Key 塞回请求体，使后端 `cfgflow` 与 `netprobe` 的两处防泄漏护栏在 GUI 形同虚设；且 `⚡检测` 自动补全 `/v1` 后必走此绕过路径。 | 后端将 `sameBaseURLVerbatim` 放宽为同 Origin（`scheme+host+port`）允许复用，跨主机严格拒绝；前端删除掩码状态机、`/api/profile/key` 及 `resolveConfigPayload`（输入框留空用 placeholder 提示“已保存”）。 |
| **P1-3** | `internal/diagbundle/bundle.go:65` 对比 `internal/ui/redact.go:10` | ✅ | **诊断包脱敏清单漏掉 `GEMINI_API_KEY`**：`bundleSecretEnvVars` 独立复制且只有 5 项，漏了 `GEMINI_API_KEY`，导致非 `AIza` 前缀的自定义中转 Gemini Key 原样进入诊断 `.zip`。（关联 P2：`netutil/proxy.go:287` 跨主机重定向同样漏清 `X-Goog-Api-Key`。） | 收拢到 `internal/redact.DefaultSecretEnvVars` 单一真相源，同步删除 `ui/redact.go` 与 `diagbundle` 副本。 |
| **P1-4** | `internal/fsutil/containment.go:116` | ✅ | **目录围栏放行 Windows 驱动器相对路径（如 `C:foo`）**：`validateInputPath` 仅校验 `len>=3 && p[1]==':'`，未检 `p[2]=='\\'||p[2]=='/'`，将相对路径误判为合法绝对路径。 | 补齐 `stripped[2] == '\\' || stripped[2] == '/'` 校验。 |

#### B. 主流程、状态一致性与并发安全

| 编号 | 位置（`file:line`） | 核验 | 问题与触发条件 | 最小修复方向 |
|---|---|---|---|---|
| **P1-5** | `internal/engine/flow_uninstall.go:344-361`<br>`internal/setup/uninstall.go:78-86` | ✅（去重合并 #9-8/#13-24） | **单组件卸载时序非原子，两种目标各坏一半**：npm CLI 先还配置再删二进制（删失败则二进制仍在机、配置已覆写）；Store App 先删应用并从 `state.json` 删记录，后校备份防篡改（遇用户手改配置未传 `--force` 报错时陷入半卸载）。 | 统一改为严格三段式：**只读校验备份防篡改（不写入） → 卸载二进制/应用 → 还原配置并清理状态**（并先明确第 3.4 节铁律 3 归属）。 |
| **P1-6** | `internal/engine/flow_login.go:225-232` | ✅ | **Codex CLI 交互式设备码选择菜单 100% 死代码**：第 225 行判断 `strings.EqualFold(targetID, "codex")`，但上游 `resolveCLIAgentOrPrompt` 永远返回规范 ID `"codex-cli"`，交互终端永不弹出浏览器 vs `--device-auth` 菜单。 | 改为 `targetID == catalog.ComponentCodexCLI`。 |
| **P1-7** | `internal/cli/parse.go:146-159,197-202,343-350`<br>`internal/cli/dispatch.go:146-152` | ✅ | **`agent-onboard --target node uninstall` 报错断裂**：前置参数提取器把 `--target node` 塞进 `Uninstall.Agent` 而 `Uninstall.Target` 为空，随后 `validateResolvedAgent("node")` 报“不支持的 AI 助手”。 | 在 `uninstall` 的 `finalize` 中若 `Target == ""` 且 `Agent != ""` 则回填到 `Target`（支持非 Agent 组件 ID）。 |
| **P1-8** | `internal/state/state.go:243`<br>`internal/engine/flow_uninstall.go:413` | ✅ | **灾难恢复与卸载扫描遗漏/写错 `antigravity-cli`**：`FallbackFromDisk` 硬编码只扫 `agents/<id>/npm`，漏掉 `agents/antigravity-cli/bin`；`syncDiscoveredAgentsIntoState` 把所有磁盘发现目录一律写死为 `InstallKindNpm`。 | 从 `catalog.GetComponent(id)` 读取真实 `ManagedSubdir` 与 `DriverKind`。 |
| **P1-9** | `internal/setup/uninstall.go:201`<br>`internal/setup/update.go:56-70` | ✅ | **空指针 Panic 与测试/并发数据竞争**：`UninstallTargetBinary` 在 `hasManagedDir && st == nil` 时第 201 行直接 `st.EnsureTarget` 空指针解引用；`withSyncedManifestRetryDelay` 在默认值路径提前解锁 `updateRetryMu`，读写全局 `ManifestRetryBaseDelay` 存在数据竞争。 | 201 行前置 `if st != nil`；`withSyncedManifestRetryDelay` 全程持锁直至回调结束。 |

#### C. 配置层、备份恢复与三端 Agent 规范缺陷

| 编号 | 位置（`file:line`） | 核验 | 问题与触发条件 | 最小修复方向 |
|---|---|---|---|---|
| **P1-10** | `internal/agents/codex/config.go:531-535,570-590,727` | ✅ | **Codex `InspectAuth` 三处判定失准**：(1) 强制要求显式 `requires_openai_auth = false`，但上游 Codex 自定义 provider 默认即为 `false`，误报手写配置为 `CredConflict`；(2) `isolatedAPIKey` 排在 `hasEnvConflict` 之前掩盖环境变量冲突；(3) `env_key` 对应环境变量未设置时错误 fallthrough 到 `auth.json`/`OPENAI_API_KEY`。 | 按上游 Codex 语义修正缺省 `requires_openai_auth = false`、优先暴露真实 env 冲突、取消未设 `env_key` 时的错误 fallthrough。 |
| **P1-11** | `internal/agents/claude/config.go:614-641` | ✅ | **Claude 缺失 macOS Keychain OAuth 探测**：仅查 `.credentials.json` 与 `.claude.json` 的 `oauthAccount`，macOS 出现 "silent auth loop"（Keychain 凭据失效但 `oauthAccount` 残留）时误判为已登录。 | 复用 `antigravity/platform_unix.go:29-35` 模式，在 macOS 用无弹窗 `security find-generic-password`（不带 `-w`）探测 `Claude Code-credentials`。 |
| **P1-12** | `internal/agents/claude/config.go:364-419`<br>`internal/config/backup.go:611,657` | ✅ | **备份/强行还原高频运行态 `~/.claude.json` 丢数据**：`Restore --force` 用几周前的 `.claude.json.bak` 整文件覆写当前 `~/.claude.json`，抹掉用户期间登录的 `oauthAccount`、项目历史和 MCP 信任；非 force 模式下 `customApiKeyResponses` 记录不对称（已有时不清理，新建时全删）。 | 禁止对 `~/.claude.json` 做整文件覆盖还原，改为仅精确移除本工具注入的键；仅记录本工具批准的具体 tail-20 条目。 |
| **P1-13** | `internal/agents/claude/config.go:328-349,597-607,817-879` | ✅ | **Claude 非 Claude 模型三槽往返失真 + 缺 env 检查**：主模型非 Claude 时 `Write()` 自动填充三槽，`resolveReadOnlyState()` 读回又把等于主模型的槽清为 `""`，用户显式配置丢失；`Write()` 未读 OS `ANTHROPIC_MODEL`；`PrepareOfficialLogin()` 漏报冲突环境变量。 | 不再在读回时静默擦除等于主模型的槽位；补充 `ANTHROPIC_MODEL` 读取与官方切换 env 冲突告警。 |
| **P1-14** | `internal/agents/antigravity/adapter.go:118`<br>`internal/agents/antigravity/config.go:292,507,590`<br>`platform_unix.go:56` | ✅（附注记） | **Antigravity OAuth 状态与原样写入缺陷**：`adapter.go:118` 漏写 `|| st.State == config.CredOfficialOAuth`（影响 CLI/Detect API，GUI 读 `credential_state` 不受影响）；默认 URL 时省略且删除全局 `GOOGLE_GEMINI_BASE_URL`（违反铁律 #4 原样写入）；`Restore()` 与 `platform_unix.go` 直调 `os.UserHomeDir()` 缺测试注入缝。 | 补齐 `CredOfficialOAuth`、停止默认 URL 删除行为、注入 `HomeDir` 依赖。 |
| **P1-15** | `internal/config/backup.go:311-451,603` | ✅ | **备份提交漏孤儿 `.bak` + 点号键名破坏**：`backupDir` 已存在时 Step 2 写目标失败回滚不清理 Step 1 新建 `.bak`，下次误采信为“首次备份”；`CreatedKeys` 按 `.` 切分会拆烂含点键名（如 `[model_providers."api.openai.com"]`）。 | Step 2 失败时删除本轮新建 `.bak`；停写 `CreatedKeys` 统一写入 `CreatedPaths`（`RestoreFiles` 保留对旧 `manifest.json` 的只读兼容）。 |
| **P1-16** | `internal/cfgflow/configure.go:425,562-570`<br>`internal/cfgflow/auth_switch.go:306,316-322,336,409-447` | ✅（子项 2 拆分） | **`cfgflow` 吞错、跳过预设与兄弟目标清理不全**：`_ = profile.Save` 与 `_ = SyncPlatformState` 吞错（切回 API Key 时密钥丢失无提示）；空 `workspaceDir` 跳过全部非工作区预设；`PreLoginSnapshot` 漏清 `env_baseline.json`；还原后只清当前 target 的 `BackupDir`，漏清同 `AuthScope` 兄弟目标（`codex-cli`/`codex-app`）。（注：`IsConfigured()` 须拆分为 `HasAnyAuth` / `HasAPIKey`，勿直接改原语义以免影响 API-Key-only 调用方。） | 显式处理并上报 `profile.Save` / `SyncPlatformState` 错误；解耦工作区与非工作区预设；补齐 `env_baseline.json` 与同 `AuthScope` 兄弟清理。 |
| **P1-17** | `internal/config/merge.go:42-58` & `fsutil/atomic.go:22-50`<br>`internal/install/path_rc.go:105-121`<br>`scripts/install.sh:160-165` | ✅（跨报告合并） | **原子写摧毁 Dotfiles 符号链接**：配置文件（`~/.codex`、`~/.claude`）与 Shell RC（`~/.zshrc`/`~/.bashrc`）若是 symlink（Stow/chezmoi/Nix），临时文件 `rename`/`mv -f` 会直接替换符号链接本身，切断用户 dotfiles 管理。 | 写前 `Lstat` + `EvalSymlinks` 解析真实目标文件后再执行原子替换（`install.sh` 对 symlink 目标写向解析后真实路径并保权限）。 |

#### D. 主动探测与网络诊断

| 编号 | 位置（`file:line`） | 核验 | 问题与触发条件 | 最小修复方向 |
|---|---|---|---|---|
| **P1-18** | `internal/provider/probe.go:422-426,456`<br>`internal/netprobe/probe.go:286`<br>`internal/netprobe/verify.go:77-79,96-98` | ✅（综合 P0-4/P0-5） | **`load balancer` 502/503 被误判为“余额不足” + Stage B 401 文案误导**：`IsQuotaLikelyError` 在 `switch status` 之前做裸子串 `"balance"` 匹配，将 `"upstream load balancer error"` 判为账户欠费；且当 Stage A 畸形 JSON 预检遇到 schema-first 网关假阳性、随后 Stage B 返回 401 时，UI 标题仍写死“接口与密钥连通正常，但…”。 | 用精确短语替代裸 `"balance"`/`"credit"`（**必须保留** `"credit balance"`、`"insufficient balance"`、`"余额"` 以承接 Anthropic 400 欠费）；仅对 400/402/403/429/500 执行额度关键词判定；Stage B 返回 401/403 时不再显示“密钥连通正常”。 |
| **P1-19** | `internal/netprobe/login_gate.go:14,17-21,28`<br>`internal/netutil/probe.go:62-66` | ✅（P1→P1/P2） | **官方登录门禁 1.5s 过严且对 `/cdn-cgi/trace` 失败即阻断**：写死 1.5s 超时（代理冷启动易误杀）；强依赖未公开端点 `/cdn-cgi/trace`（要求 200 + `loc` + `ip/colo` 全齐否则判 `hijacked` 硬阻断登录），一旦目标站更换 CDN 将导致全球官方登录瘫痪；`DefaultProbeURLs[...][1]` 为 100% 死数据。 | 超时放宽至 3–4s；仅在明确解析出受限地区码时硬阻断（降级为告警而非因 trace 变更全局锁死）；删 `[2]string` 死槽。 |

#### E. 安装、PATH、环境探测与启动器

| 编号 | 位置（`file:line`） | 核验 | 问题与触发条件 | 最小修复方向 |
|---|---|---|---|---|
| **P1-20** | `internal/download/fetch.go:489-493`<br>`internal/install/msstore/installer.go:761,771` | ✅（P0→P1） | **HTTP 416 + `SkipSHA256: true` 接受损坏/超长 `.part`**：`downloadOnce` 收到 416 且 `existingSize > 0` 直接返 `nil` 而不核对 `Content-Range: bytes */<total>`；对免 SHA-256 的 MSIX 包会把陈旧超长 `.part` 当完整包落盘（MSIX 签名会阻断恶意执行但导致反复安装失败）。 | 416 时解析 `Content-Range` 总长度，仅 `existingSize == total` 视为完成，否则删 `.part` 返回 `partResetError` 重下。 |
| **P1-21** | `internal/install/path_windows.go:201-206`<br>`internal/install/path.go:280-289` & `path_unix.go:18`<br>`scripts/install.ps1:930-975` | ✅ | **PATH 管理三处缺陷**：(1) Windows 原 `REG_SZ` 含字面 `%word%` 时被静默升级成 `REG_EXPAND_SZ`；(2) Unix `CheckPathShadowingWithStores` 把 `$PATH` 排在 `userStore` 前（与 RC 前置 `export PATH="<managed>:$PATH"` 相反），必误报 shadowing；(3) `install.ps1` 强写 `ExpandString`、朴素 `-split ';'` 且**漏发 `WM_SETTINGCHANGE` 广播**，首次安装后新终端找不到命令。 | Windows 原 `REG_SZ` 保持 `REG_SZ`；Unix 按前置语义修正 shadowing 顺序；`install.ps1` 补 `SendMessageTimeoutW(WM_SETTINGCHANGE)` 与引号安全拆分。 |
| **P1-22** | `internal/install/npm.go:474-485` | ✅ | **Windows Git Bash 下 `claude`/`codex` 命中系统旧 Node**：`fixWindowsShims` 只删 `.ps1`、加固 `.cmd`，完全不管无后缀 POSIX sh 入口，用户在 Git Bash 中运行 CLI 会绕过托管 Node。 | 一并重写无后缀 POSIX sh shim 指向托管 `node.exe`（与 `.cmd` 保持一致）。 |
| **P1-23** | `internal/install/msstore/installer.go:540-613,767-777`<br>`internal/setup/store_windows.go:23` | ✅ | **MSIX 依赖包命名冲突/吞错 + 升级已是最新误报失败 + 卸载丢 stderr**：依赖包固定叫 `dep-%d.appx` 且下载失败 `continue` 吞错；升级两通道均跳过时走到 595 行报“所有通道均未成功”；`execRemoveStoreAppx` 用 `cmdutil.Output` 丢 PowerShell stderr 且缺 `0x80073D28` 提权重试。 | 依赖包带包名/哈希命名并显式返回失败；升级已是最新返回明确无变更状态；卸载捕获合并 stderr 并补 UAC 重试。 |
| **P1-24** | `internal/setup/components.go:248-306` | ✅ | **Git / Pwsh 重复点击盲目重下 60–100 MB**：未检查本机是否已是 `PinnedGitVersion`/`PinnedPwshVersion`（缓存又被删），每次点击都完整重下重解压，且漏调 `warnBinaryShadowing`。 | 安装前比对已装版本与 `Pinned*Version`，一致则短路跳过，并补 `warnBinaryShadowing`。 |
| **P1-25** | `internal/launch/shell_other.go:33-86` | ✅ | **macOS AppleScript 未防换行且吞 TCC 权限拒绝**：`formatDarwinTerminalCommand` 未校验 POSIX 变量名；`escapeAppleScriptString` 未拒 `\r\n`；`osascript` 调 `Start()+Release()` 不检退出码，macOS TCC 拒绝 `-1743` 时静默报成功。 | 校验变量名正则、拒绝 `\r\n`、等待 `osascript` 短时退出码并捕获 stderr 上报友好 TCC 引导。 |
| **P1-26** | `internal/launch/shell_windows.go:151-192,287-296`<br>`internal/launch/launch.go:201,207,234-244` | ✅ | **复用 Windows Terminal 丢失新写入的 `HKCU\Environment` 变量**：`wt.exe -w new` 复用常驻进程忽略 `wtCmd.Env`，注册表新变量未注入 PS 引导脚本；PATH 超过 6144 字符时退化丢原 PATH；`launch.go` 用朴素 `strings.Split` 且无条件展开 `REG_SZ`。 | 引导脚本补充受管环境变量与无损 PATH 拼接（复用引号安全解析）。 |
| **P1-27** | `internal/inspect/doctor.go:117,143,194` & `inspect.go:243-270`<br>`internal/inspect/probe_windows.go:88`<br>`internal/detect/appx_windows.go:79-91` | ✅ | **探测双重子进程开销 + Git PE 快读路径算错 + AppX 过滤器丢排除项**：每次 `InspectDevice` 对全部 CLI 跑两遍 `--version` 子进程，`ListInstallableComponents` 重复读 6+ 次 `state.json`；`usr\bin\bash.exe` 上跳两级拼出不存在的 `usr\cmd\git.exe`；`buildAppxPSFilter` 丢弃 `NameContains[1:]` 与 `ExcludeSubstrings`（可能误匹配 `runtime` 包）。 | `probeAllComponentsOnce` 结果透传给 adapter 免二次探测、单次读 `state.json`；Git 路径对 `usr\bin` 上跳三级；`buildAppxPSFilter` 完整拼接所有包含/排除条件。 |

#### F. 交付脚本、官网与文档漂移

| 编号 | 位置（`file:line`） | 核验 | 问题与影响 | 最小修复方向 |
|---|---|---|---|---|
| **P1-28** | `scripts/install.ps1:548`<br>`web/worker.js:46-58,212,238` & `web/index.template.html:522,549`<br>`README.md` / `README.zh-CN.md:36,142-163,189,192`<br>`internal/engine/flow_menu.go:74,79,133,511` | ✅ | **UTF-8 乱码 + 全渠道文档/文案严重违背铁律 + R2 `HEAD` 浪费带宽**：`install.ps1:548` 用 Latin-1 强转 UTF-8 manifest；`README`、`web/worker.js`、`index.template.html`、`flow_menu.go` 仍在对外宣传已废止的“写 `CLAUDE_CODE_GIT_BASH_PATH` 进 `settings.json`”与“保存前联网预检”，`README` 架构树漏掉全部 5 个正交子包（7,315 LOC）；`worker.js` `HEAD` 请求调 `bucket.get` 拉完整流。 | `install.ps1` 改 `[System.Text.Encoding]::UTF8.GetString($slice)`；`worker.js` 改 `bucket.head()`；一次性对齐 `README*`、`web/`、`flow_menu.go`（`0-7` / 离线保存 / Antigravity / 5 个正交子包）。 |

### 2.3 重要 P2 实锤缺陷摘录（值得顺手修复）

- **GUI 竞态与原生窗口闭环**：`app.js:1229-1244` `refreshUpdatesOnly` 缺 `inspectSeq` 守卫，迟到响应可覆盖安装完成态；`webview_windows.go:576,668` 原生 ✕ 关闭不查 `busy` 直接腰斩安装（与 `/api/shutdown` 不一致）；`server.go:326` + `webview_windows.go:795` 浏览器回退模式下二次启动静默退出；`server.go:350,404` `nativeMode`/`nativeDone` 数据竞争；`server.go:1486` SSE 通道满时静默丢 `status` 事件；`webview_windows.go:660` 吞全部 WebView2 错误。
- **网络与协议细节**：`netutil/proxy.go:286-296` 跨主机重定向补删 `X-Goog-Api-Key`；`verify/verify.go:46,143,258` 将推理/思考模型 token 上限从 64/16 提至 256 并识别 `incomplete`/`MAX_TOKENS`；`provider/probe.go:493` 删不可达 402 死分支并补 Anthropic **HTTP 529**；`install/antigravity.go:126` & `msstore/installer.go:218` 补齐默认代理 Client 兜底（生产调用方已注入 `dlClient`，仅库默认不一致）。
- **其他边界与体验**：`launch/launch.go:383-421`（CLI 及 GUI 后端 `/api/workspace`）补齐 `RequiredDeps` 最低版本校验；`redact/redact.go:426-429` `SanitizeRequestID` 按 rune 边界截断避免切碎 `[已脱敏]`；`agents/claude/defaults.go:84-93` 取消默认开启 `autoCompactWindow: 1000000`；`cli/parse.go:170,258` 删幽灵 `login --yes`、修 `--cli --cli`、统一 `help.go:16` 与 `main.go:36` 开发版本号；`cmd/agent-onboard/main.go:165` CLI 启动也清理残留 `.old`；`install/node.go:422` 单条畸形 LTS 改为 `continue`；`install/git.go:195` 补 Windows 文件占用友好提示；`config/defaults.go:395` 对 `ExtraFields` 排序消除 `state.json` 抖动。

---

## 3. 架构铁律违背与边界漏洞（对照 `AGENTS.md` 与 `.agents/rules/*.md`）

| 铁律 / 规则 | 违背 / 缺口位置 | 事实说明与治理要求 |
|---|---|---|
| **铁律 #6**：Launch = 纯进程启动器（禁查 Card 2、禁写配置、须检主程序+必装依赖） | 1. `engine/engine.go:573-599`（`ApplyPresetsBeforeLaunch` + `L585-588` 测试逃生门）及 3 处调用点（`cli/dispatch.go:61`、`flow_menu.go:237`、`engine.go:758`）<br>2. `engine/engine.go:686-761` `LaunchTargetWithMode`（`L711/734` 写认证）+ `app.js:744-760` 启动按钮绑定 Card 2<br>3. `launch/launch.go:383-421` & `server.go:1044` 未检查必装依赖版本 | **三处齐破**：启动按钮既偷偷写配置/切认证，又在后端漏检必装依赖。<br>**治理**：工作区信任预设迁至显式操作（保存配置/登录/预设保存/切换目录）；GUI 认证切换改为 Card 2 显式按钮；移除 `ApplyPresetsBeforeLaunch` 及测试逃生门；`/api/workspace` 去掉 `launch_mode` 并在 `launch` 包统一补齐 `RequiredDeps` 校验。 |
| **铁律 #1 / R6**：核心包 100% 跨平台无 Windows API / `os/exec` | `internal/catalog/version.go:10` → `internal/selfupdate` → `detect/ui/fsutil`；**以及** `internal/catalog/catalog.go:294,305` → `internal/netutil` → `windows/registry/net/http`；`internal/arch_boundary_test.go:122` | `go list -deps` 实测 `catalog` 经**两条传递链**拉入 Windows API、`os/exec` 与 `net/http`（`profile`/`provider`/`config`/`verify` 在 Windows 下亦存在传递泄漏）。`arch_boundary_test.go` 只用 `parser.ImportsOnly` 查直接导入，形同虚设。<br>**治理**：SemVer 核心下沉到 `catalog`、将 `DefaultNpmRegistries` 移出 `netutil` 至 `catalog`、升级 `arch_boundary_test.go` 支持传递闭包检查。 |
| **铁律 #3 / R3**：配置层禁导入 `install`、零跨边界副作用 | `internal/agents/antigravity/platform_windows.go:10` & `platform_unix.go:14` 直接导入 `internal/install`；`arch_boundary_test.go:66` | `arch_boundary_test.go` 仅监控 `internal/cfgflow`，未覆盖 `internal/agents/...`，形成检查盲区。<br>**治理**：扩展 `arch_boundary_test.go` 纳管 `internal/agents/...`，剥离 `antigravity` 对 `internal/install` 的依赖。 |
| **铁律 #3 vs `testing-hygiene.md` 规则自相矛盾** | `engine/flow_uninstall.go:136,241,348,358`、`i18n.js:224` vs `architecture-decoupling.md` 铁律 #3 | 铁律 #3 严禁卸载触碰 `~/.codex`/`~/.claude`，但 `flow_uninstall.go` 与 `testing-hygiene.md`（要求 `uninstall --yes` 还原配置）强制卸载时还原备份。<br>**需 Owner 拍板**：建议在规则文档中明确边界——**Card 1 单项卸载（`--target`）严格零配置写入**，仅 **`--all`（全量清理）或显式 `--restore-config`** 还原配置。 |
| **铁律 #4**：保存配置 = 100% 离线原样写入 | `antigravity/config.go:292,590`（默认 URL 省略并删全局 `GOOGLE_GEMINI_BASE_URL`）；`app.js:1287-1299`（静默取明文 Key 绕过换地址护栏） | 取消默认 URL 特殊删除；收紧 GUI 保存路径并放宽后端同 Origin 判定。 |
| **`anti-bloat.md` 棘轮饱和** | `engine/engine.go:89-134`（43/43 字段、39/39 导出）；`internal/engine/*_test.go`（19/20 文件、8,869L） | 35/39 导出字段是零生产调用的测试注入钩子；大量 `wave3/4/5`、`phase1`、`batch3` 波次测试堆在 `engine` 包内。须分批下沉至 5 个正交子包并逐批压低棘轮上限。 |

---

## 4. 第一性原理整合、精简与删除方案（按模块）

> 每项均已结合 Phase 2 交叉核验修正了 LOC 估算，并标明**不可打破的前置约束与架构红线**。

### 4.1 架构、引擎与基础底座（`engine` / `cli` / `catalog` / `redact` / `ui` / `selfupdate`）

| 动作 | 目标文件 | 核心做法与前置约束 | 预计净减 LOC | 风险 |
|---|---|---|---|---|
| **并** | `catalog/version.go` + `selfupdate/semver.go` + `detect/appx.go` + `msstore/installer.go` | SemVer 合并下沉至 `catalog/version.go`（`selfupdate`、`detect`、`msstore` 统一调用），同步将 `DefaultNpmRegistries` 移入 `catalog` 斩断 `catalog -> netutil`，升级 `arch_boundary_test.go` 传递闭包门禁。 | **-180 生产** | 低 |
| **并** | `ui/redact.go` + `diagbundle/bundle.go` → `internal/redact` | 收拢 `DefaultSecretEnvVars`（含 `GEMINI_API_KEY`）与 `CollectEnvSecrets` 到 `internal/redact`，删 `ui/redact.go`。 | **-55 生产** | 低 |
| **移+简** | `engine/flow_menu.go` → `internal/cli/menu.go` | 将第三套前端移出 `engine`；合并 4 处重试循环、删除与 `flow_login.go` 重复的 OAuth 分流与重复 `InspectDevice`、私有化 `PrintManualConfigPaths`、修过时文案。 | **-220 生产 / -150 测试** | 低-中 |
| **删+简** | `cli/parse.go` + `cli/dispatch.go` | 删除零价值 `EngineRunner` 透传接口与 `engineRunnerAdapter`（直测 `*engine.Engine`）；统一 3 种 `excessArgsStyle`；删 `login --yes`、简化 `isRootSwitchToken`；修复 `--target node uninstall`。 | **-180 生产 / -150 测试** | 低-中 |
| **简** | `ui/console_windows.go` + `state/state.go` + `agent/registry.go` + `selfupdate/update.go` + 7 处死导出 | 删 `state.Load` 别名、合并 `selfupdate.Stage` 双份 URL 校验、删 `catalog.CompareVersion`/`TargetRecipesForOS` 与 `engine.go` 死别名、统一 `ResolveConfigHomeOverride`/`SetAgentHome`。<br>**前置红线**：`console_windows.go` 仅可删冗余 `quickEditDisableDepth`，**严禁删除 `TemporarilyRestoreQuickEdit` 及全局句柄**（`ui/io.go:264,279` 生产调用以支持粘贴 API Key）。 | **-140 生产 / -60 测试** | 低 |
| **下沉** | `engine/engine.go`（35 测试字段）+ `internal/engine/*_test.go`（19 文件 8,869L） | 按 5 个正交子包分 PR 下沉测试钩子与 `phase1`/`batch3`/`wave3~5` 历史测试，将 `Engine` 字段从 43 压至 `<=10`，同步收紧棘轮。 | **-300 生产 / -2,500 测试** | 中-高 |

### 4.2 主动探测、验活与网络层（`provider` / `verify` / `netprobe` / `netutil`）

| 动作 | 目标文件 | 核心做法与前置约束 | 预计净减 LOC | 风险 |
|---|---|---|---|---|
| **删+简** | `provider/client.go`（1,433L → ~550-650L） | 拆除畸形 JSON 预检（`preflightOpenAIResponses`、Anthropic `count_tokens` + 畸形 `/v1/messages`）、删 `ModelsResult` 3 个零消费字段，将 `ListModels` 简化为纯 best-effort `GET /models`。<br>**前置约束**：(1) 保留铁律 #5 要求的 URL 清洗/纠错；(2) 将 OpenAI `CandidateBaseURLs` 下沉到 Stage B；(3) `GatewayOK` 契约改由 `GET /models` 200 判定；(4) `UnsupportedModelError` 须替换为普通 `ui.UserError` 保留文案。 | **-750~900 生产 / -450 测试** | 中 |
| **并+修** | `provider/probe.go` + `verify/verify.go` + `netprobe/` + `netutil/` | 收敛 6 处重复 HTTP 错误分类与 3 套 SSE 解析；删 `InspectSSEStream`、`WarmMirrorRankCache*`（同步删 `detect/detect.go:303`）、`DefaultProbeURLs[...][1]`；Stage A/B 复用同一 `http.Client`；修 P1-18/19 与 P2 项。 | **-300~350 生产 / -100 测试** | 低-中 |
| **产品决策：删/外置** | `verify/audit*.go` + `audit_bank.json` + `netprobe/audit.go` + GUI `/api/audit` + 前端工作台 + `webview_windows.go` 三模式 | **唯一生产调用链**：`gui/server.go:978 -> engine.go:646 -> netprobe/audit.go -> verify.RunModelAudit`（CLI 无暴露）。科学有效性低（6 题静态初等数学防不住 Haiku/7B 冒充却易误杀正品、高费用、且含多项内部 Bug），与轻量 onboarding 定位偏离。若 Owner 决定移除/外置，需**后端 + GUI + WebView 同步整体切除**。 | **-2,063 生产 Go + -408 前端 + -95 i18n + -934 测试 + -15.7KB JSON** | 需 Owner 拍板 |

### 4.3 配置层与 Agent 适配器（`agents/{codex,claude,antigravity}` / `config` / `cfgflow` / `profile`）

| 动作 | 目标文件 | 核心做法与前置约束 | 预计净减 LOC | 风险 |
|---|---|---|---|---|
| **删** | `codex/codex_prompt.md` + `codex/model.go` + `CatalogModels` 全链路 | 彻底删除 20.9 KB 嵌入 Prompt 与 `onboard-models.json` 生成逻辑。<br>**前置约束**：必须**同步清理 GUI** `server.go:759,869`、`app.js:919-931,1273-1281,2205-2213`、“同步模型目录并保存”按钮，避免静默空操作。 | **-290 生产（+20.9KB）** | 中（需前后端联动） |
| **简** | `agents/{codex,claude,antigravity}/defaults.go` + `config/defaults.go` | 移除争议 Tier-2 默认项（`autoCompactWindow=1000000`、`language=chinese`、`features.memories=true`）、合并冗余 `PreviewDefaults`、排序 `ExtraFields`。<br>**前置红线**：**不可硬删 `PresetSyncer`/`PresetItems` 引擎**，GUI 预设网格与 `/api/presets`（`inspect.go:374`、`server.go:898`）强依赖它（除非产品同步砍掉 GUI 预设页）。 | **-180~250 生产** | 低 |
| **并** | `config/backup.go` + `config/writer.go` + `cfgflow/auth_switch.go` + `codex`/`claude` 样板 | 合并 `PreLoginSnapshot` 与 `backup.go`；停写 `CreatedKeys`（**必须保留 `RestoreFiles` 对历史 `manifest.json` 的只读兼容**）；收敛 7 个过度拆分的单方法接口；`codex`/`claude` `ReadCurrent` 复用 `ReadLiveProfile`；抽取 `cfgflow` 5 处重复 `EnsureTarget`、用 `slices.Equal`、下沉 `stripVendorPrefix` 至 `agent`。 | **-380~500 生产** | 低-中 |
| **产品决策：收拢** | `antigravity/platform_*.go` 注册表/RC 投影 | 立即修复 P0-2/P0-3 并剥离 `internal/install` 跨边界导入；是否完全取消全局 `HKCU\Environment`/RC 投影改为纯 `launch` 注入（可再省 **~250–300 LOC**），需 Owner 权衡“用户从外部独立终端直接敲 `agy`”的使用场景。 | **-100（止血）或 -350（取消投影）** | 需 Owner 拍板 |

### 4.4 安装、探测、启动与交付链（`detect` / `inspect` / `install` / `msstore` / `setup` / `launch` / `scripts`）

| 动作 | 目标文件 | 核心做法与前置约束 | 预计净减 LOC | 风险 |
|---|---|---|---|---|
| **并** | `inspect` + `launch` + `setup` + `detect` 跨包拷贝函数 | 去重 `findWindowsTerminalExe`（**严禁加 `isWindowsAppsReparseStub`！见第 6 章**）、`isWindowsAppsReparseStub`、`ManagedInstallDirForAdapter`、`ResolveEffectiveWorkspaceDir`、二进制 PATH 枚举。<br>**DAG 红线**：`ManagedInstallDirForAdapter` 归 `internal/agent`，`ResolveEffectiveWorkspaceDir` 归 `internal/state`，切勿塞进 `detect`/`fsutil` 引发循环依赖。 | **-220 生产** | 低 |
| **并+优** | `inspect/doctor.go` + `inspect/inspect.go` + 三大 `Runner` 样板 | 消除 `InspectDevice` 对全部 CLI 的双重 `--version` 子进程探测与 `state.json` 重复读取；抽取精简无网络基础环境 struct 收敛 `inspect`/`setup`/`launch` 74 个字段中的重复样板。<br>**R5 红线**：若与 `launch` 共用，该共享 struct **绝对不可包含 `*http.Client` / `net/http`**，否则击穿 `R5-launch-pure-launcher`。 | **-300 生产** | 中 |
| **并** | `install/{runtime_common,node,git,pwsh,antigravity}.go` + `setup/components.go` | 提炼 `installManagedRuntime(ctx, spec)` 统一 4 套运行时安装骨架；`antigravity` 复用 `download` + `netutil`；统一引用 `catalog` 常量源、删 3 个 `UsedByAgent` 死字段；补 Git Bash POSIX sh shim。 | **-380 生产** | 低-中 |
| **简** | `install/msstore/installer.go`（1,333L）+ `setup/uninstall.go` | 删 `extractWuCategoryID` 死代码与重复默认值（复用 `catalog.ComponentSpec`）；统一用 `encoding/xml` 替换 SOAP 正则；`CleanTeardownAll` 动态遍历 `DriverMSStore`。 | **-280 生产** | 低-中 |
| **简** | `scripts/vm-e2e.ps1` + `scripts/install.ps1` + 发布脚本 + `web/` | 合并 `vm-e2e.ps1` 两份重复 `Assert-*` 并清理过时 `v0.1.4`/`v0.1.5` 回归用例（-900L）；收敛 5 处重复 SemVer 正则与平台清单；对齐 `web/worker.js`。<br>**门禁约束**：大幅精简 `install.ps1` 的 SemVer/Proxy 逻辑时，必须**同步更新 `scripts/test-delivery.ps1`**（`AGENTS.md` 必过交付门禁）并评估国内死代理场景退化。 | **-1,100~1,550 脚本** | 中 |

### 4.5 GUI 与前端（`internal/gui/` + `assets/`）

| 动作 | 目标文件 | 核心做法与前置约束 | 预计净减 LOC | 风险 |
|---|---|---|---|---|
| **删** | `app.js` 掩码状态机 + `server.go` `/api/profile/key` | 删除掩码 sentinel 状态机与 `resolveConfigPayload`（顺手根治 P1-2）；输入框留空用占位符提示“已保存（留空不变）”。 | **-150（JS+Go）** | 低 |
| **简** | `app.js`（2,617L → ~1,950L，砍审计后 → ~1,650L） | 拆 `render()` 350L 单体为 5 个子渲染函数；抽 `act()` 合并 ~15 处重复请求/状态/报错样板（-150L）；后端下发能力位替换 13 处 `gid==='claude'|'codex'` 硬编码；`findActiveCompDetail` 4 个 20 字段字面量合并为 1 个（-80L）；一键安装改调后端单次 `RunInstallTarget` 删前端队列（-120L）；删 `setBusy` 全局遍历禁用（由 `render` 统一算禁用态）。 | **-600~650 JS** | 低-中 |
| **简** | `server.go` + `webview_windows.go` + `app.css`/`index.html` | `server.go` 删 GUI 不用的 7 个冗余入参并加 `DisallowUnknownFields()`、去 `updateCache` 冗余深拷贝、单锁化 `stageSelfUpdateOnce`；`webview_windows.go` `win32States` map 改单指针、图标保留单路径、补导航拦截与 `busy` 关闭检查；`app.css` 用 6 个语义 CSS 变量替代 14 处重复硬编码色与 35 个 `!important`，收拢 74 处内联 `style=`。 | **-180 Go / -100 HTML+CSS** | 低 |

---

## 5. 对标官方文档与 `cc-switch` 等主流开源项目的差距分析

对照 OpenAI Codex CLI（`openai/codex`）、Anthropic Claude Code（`code.claude.com/docs`）、Google Gemini API 及同类开源标杆 **`farion1231/cc-switch`**，识别出 6 项核心差距：

| 对比维度 | 官方规范 / `cc-switch` 标杆实践 | `agent-onboard` 当前差距 | 改进建议 |
|---|---|---|---|
| **1. 模型目录与系统提示词边界** | `cc-switch` 绝不触碰 Codex `model_catalog_json`，更不内嵌上游 Prompt，完全尊重 Codex CLI 自身演进的模型元数据与工具协议。 | 内嵌 20.9 KB 旧版 `codex_prompt.md` 生成 540 KB `onboard-models.json`，强行写死 25 个私有 `ModelInfo` 字段。 | **立即删除** `codex_prompt.md` 与 `onboard-models.json` 生成链路。 |
| **2. 配置文件非破坏性编辑与多配置槽位** | `cc-switch` 使用无损 CST 编辑器（`toml_edit`）保留用户 `#` 注释与排版，且支持多 Provider 档案管理；切换官方 OAuth 时绝不删除用户其他自定义 `[model_providers.*]`。 | `go-toml/v2` 反序列化重写抹平所有 TOML 注释；切官方时暴删全部非 `openai` provider 表；本地保险箱每工具仅存 1 个槽位。 | 立即停止删用户其他 provider；在 `go.mod` 零新增依赖约束下明确记录 TOML 注释限制，将 `profiles/<scope>.json` 演进为轻量多档案列表。 |
| **3. Claude Code 鉴权、macOS Keychain 与 `~/.claude.json` 最小侵入** | 官方 API 直连用 `ANTHROPIC_API_KEY`（`x-api-key`），第三方网关主流用 `ANTHROPIC_AUTH_TOKEN`（`Bearer`）；macOS 凭证存于 Keychain；对高频状态文件 `~/.claude.json` 只做最小键级操作，绝不整文件覆盖。 | 离线统一默认 `ANTHROPIC_API_KEY`（直连正确，但对非官方网关常触发不必要弹窗与 hack）；缺失 macOS Keychain 探测；`Restore --force` 整文件覆写 `~/.claude.json`。 | 仅对非 `api.anthropic.com` 第三方地址默认优先 `ANTHROPIC_AUTH_TOKEN`；补 macOS Keychain 无弹窗探测；禁止整文件覆写 `~/.claude.json`。 |
| **4. API 连通性探测范式** | 主流工具采用极简标准请求（`GET /models` + 1 次最小合法对话），拒绝“发畸形 JSON 赌网关鉴权顺序”的黑魔法，也不内置跑分考试；严格匹配官方错误码（Anthropic 400 欠费 / **529 过载**、OpenAI 429 欠费）并给推理/思考模型留足 token 预算。 | Stage A 发畸形 JSON 预检最多打 6–8 次请求；`verify` 给 GPT-5/o3 和 Gemini 2.5 Pro 仅配 64/16 token 极易耗尽在隐式思考；缺 HTTP 529；内置 94 KB 静态题库考试。 | 砍掉畸形预检，将单次检测压至 **1–2 次标准请求**；推理/思考模型上限提至 256 并识别 `incomplete`/`MAX_TOKENS`；补 HTTP 529；评估移除/外置考试系统。 |
| **5. 前端数据驱动架构** | `cc-switch` 以声明式数据描述各目标的能力位、表单字段与图标，前端仅维护一条渲染管线。 | 后端虽已下发部分能力位，但 `app.js` 仍散落 13 处 `gid==='claude'|'codex'` 硬编码与 350 行巨型 `render()`。 | 补齐后端能力位，拆解 `render()`，消除“每增一个目标改 10+ 处前端分支”的熵增。 |
| **6. 开箱预设克制哲学** | 仅写入消除首启阻塞的最小项（如 `hasCompletedOnboarding`、工作区信任），不替用户做强观点偏好决策。 | 默认塞入 `autoCompactWindow: 1000000`、`language: "chinese"`、`features.memories: true` 等侵入式 Tier-2 预设。 | 收敛默认勾选至真正防首启阻塞的最小 Tier-1 集合，争议项默认不勾选或移除。 |

---

## 6. 对抗式核查中被驳回（❌）或降级/加前置条件（⚠️）的事项

> 本章专门记录 Phase 2 交叉核验拦下的误报与危险建议，**后续实施时严禁误采纳**。

### 6.1 明确驳回（❌ 误报 / 采纳会引入 Bug）

| 原报告来源 | 原主张 | 驳回理由与源码反证 |
|---|---|---|
| `install-detect` #30 | 给 `findWindowsTerminalExe` 加上 `isWindowsAppsReparseStub` 过滤 | **危险误报！** `detect/detect.go:688-699` 会将 `WindowsApps` 下所有 0 字节 `os.ModeIrregular` 重解析点一律判为存根；而 Windows 10/11 微软商店版 `WindowsApps\wt.exe` **本身就是合法的 0 字节 `IO_REPARSE_TAG_APPEXECLINK` 别名**。采纳此建议将**直接破坏全部微软商店版 Windows Terminal 的检测与启动**！（两处 `findWindowsTerminalExe` 可去重，但绝不可加该过滤。） |
| `probe-verify` P0-3 | Anthropic 400 欠费与 OpenAI 429 欠费会“假阳性通过” | **用户可见层不成立。** `ProbeModelsWithOptions` 仅有 1 个生产调用点（`netprobe/probe.go:242`），其返回的 `ModelsResult.QuotaLikely` 生产无人读取，且随后**必然**执行 Stage B 真实验活。Stage B 会命中 `IsQuotaLikelyError` 并返回准确的 `ChatOK=false` + 欠费提示。（提醒：修 P1-18 删裸 `"balance"` 时**必须保留** `"credit balance"` 等精确短语，否则会反手打坏此链路。） |
| `probe-verify` P1-2(b) | `verify.go:454-478` `parseSSEReply` 会把 OpenAI Responses SSE 文本重复拼接 | **不符合官方事件字段。** OpenAI `response.output_text.done` 字段叫 `text`，`response.completed` 字段在 `response{...}` 内，均非顶层 `output_text`；`parseSSEReply` 按官方格式不会重复拼接（仅非标准中转同时吐顶层 `output_text` 时可能发生）。 |
| `probe-verify` P0-1 附项 | 在 `defaultCheckRedirect` 中拦截重定向到 `127.0.0.1` / 内网 IP 防 SSRF | **威胁模型不成立且破坏合法场景。** 本程序是用户本机客户端、URL 由用户自填，且仓库显式支持局域网中转（`TransportPrivateHTTP`），一刀切拦截内网重定向会误伤合法局域网 LiteLLM / OneAPI。 |

### 6.2 重大降级或强制前置条件（⚠️ 不可盲目硬删/硬改）

1. **`ui/console_windows.go` QuickEdit 不可整体删除**（`arch-engine` #18 & 提案 10）：原报告漏查了 `internal/ui/io.go:264,279` 两处 `TemporarilyRestoreQuickEdit()` 生产调用（终端输入 API Key 时临时恢复右键粘贴）；只能删冗余 `quickEditDisableDepth`，必须保留恢复机制。
2. **`config/defaults.go` 预设引擎不可硬删**（`cfg-agents` 4.3#2）：GUI 预设网格与 `/api/presets`（`inspect.go:374`、`server.go:898`）强依赖 `PresetSyncer`/`PresetItems`；在未决定砍掉 GUI 预设 UI 前，只能删争议 Tier-2 默认值，不可拆引擎。
3. **`ApplyPresetsBeforeLaunch` 不可裸删**（`arch-engine` #3）：它是目前写入工作区信任预设（`projects.trust` / `trustedWorkspaces`）的入口，移除前必须把信任写入迁到保存配置/登录/改目录等显式入口。
4. **`catalog` R6 传递依赖存在第二条链**（`arch-engine` #4）：除 `catalog -> selfupdate` 外，`catalog/catalog.go:294,305` 还直接 import `internal/netutil`；且 `profile`/`provider`/`config`/`verify` 在 Windows 下均有传递依赖，须一并清理后才能开启传递闭包门禁。
5. **共享 `runtimeenv` 严禁含 `net/http`**（`install-detect` 方案 3）：若 `launch` 引入含 `*http.Client` 的公共包，将直接违反 `arch_boundary_test.go` 的 `R5-launch-pure-launcher`。
6. **`antigravity.go:126` & `msstore/installer.go:218` 裸 `http.Client` 降级 P0→P2**：唯一生产调用方（`setup/components.go:232`、`setup/store.go:61`）均显式传入了带 WinINET 代理的 `dlClient`，生产路径并未绕过代理。
7. **`CLD-2`（`autoCompactWindow`）降级 P1→P2、`CLD-3`（`ANTHROPIC_API_KEY`）属设计取舍**：Claude Code 会将 `autoCompactWindow` 钳制到模型实际窗口，不会在标准 200K Claude 上引发 400 崩溃（但取消默认 1000000 仍正确）；官方直连需要 `x-api-key` 且 `approveCustomAPIKeyTail20` 防止默认选 No 锁死，仅应对第三方非官方 URL 优先 `ANTHROPIC_AUTH_TOKEN`。
8. **其他准确降级**：`AGY-4` 缺 `ExcludedDirNames`（全量注册下由 `codex`/`claude` 合并覆盖，降 P2）；`fsutil/retry.go:67` 只读目录树删除（Go 1.24+ 标准库 `os.RemoveAll` 在 Windows 已原生处理只读位，当前工具链 `go1.27.4`，降 P2）；`launch/app_windows.go:165` Store App `stripConflicts`（仅 `flow_login.go:126` 调用且已有显式用户告警，降 P2）；`netprobe/audit.go:45` 裸域名 404（GUI 仅在 `⚡检测` 纠偏 URL 后才开放审计入口，降 P3）；`gui` `handleInspect` 读 `state.json` 不存在“读半写文件”（原子写保障，仅前端 `refreshUpdatesOnly` 缺 `inspectSeq` 竞态成立，降 P2）；`scripts/install.ps1` 删减必须与 `scripts/test-delivery.ps1` 门禁联动。

---

## 7. 推荐分批落地路线图

每批次高内聚、风险递进，均要求独立通过 `AGENTS.md` 四项验证门禁（`gofmt -l .`、`go vet ./...`、`go test -count=1 ./...`；涉及交付/GUI/CLI 入口时加跑 `scripts/test-delivery.ps1`）。

### Batch 0：Owner 产品与规则拍板（30 分钟，不改代码）
1. **模型防掺水审计工作台**：移除/外置，还是保留？
2. **铁律 #3 与卸载还原冲突**：明确“Card 1 `--target` 单项卸载零配置写入，仅 `--all` 或显式 `--restore-config` 还原配置”。
3. **Antigravity 环境变量策略**：保留 `HKCU\Environment`/RC 持久化投影（以支持外部独立终端直敲 `agy`），还是改为纯 `launch` 进程注入？
4. **GUI 认证切换与工作区信任写入时机**：确认 Card 2 增加“启用此认证方式”按钮，以及切换工作区目录是否允许写入 trust 预设。

### Batch 1：P0/P1 安全、数据保护与确定性 Bug 止血（1–2 天，极低风险）
- **配置与数据安全**：修 P0-1（Codex 切官方不删其他 provider）、P0-2（Antigravity `Restore` 检查 `isRestore`）、P0-3（Antigravity 投影失败回滚）、P1-10/11/12/13/14/15/16（Codex/Claude/Antigravity/Backup/Cfgflow 确定性 Bug）、P1-17（dotfiles symlink 保护）。
- **核心安全与崩溃**：修 P0-6（`PathMasker.Mask` Unicode panic）、P1-1（`cmd.exe` 双处转义）、P1-3（`GEMINI_API_KEY` 脱敏收拢至 `internal/redact`）、P1-4（`C:foo` 驱动器相对路径）。
- **安装、卸载与脚本止血**：修 P0-5（FE3 `IsBundle` 扩展名）、P0-7（`install.sh` JSON 解析）、P1-5（卸载三段式原子序）、P1-6（`flow_login` `"codex-cli"`）、P1-7（`--target node uninstall`）、P1-8/9（`FallbackFromDisk`、`st==nil`、`updateRetryMu`）、P1-20/21/22/23/24/25/26/27/28。
- **验证门禁**：新增针对每个 P0/P1 的子包单元测试 + `go test -race ./...` + `scripts/test-delivery.ps1`。

### Batch 2：架构铁律纠偏与边界门禁加固（1–2 天，中低风险）
- **恢复铁律 #6**：按 Batch 0 决议迁出 `ApplyPresetsBeforeLaunch`（删测试逃生门）、拆出 GUI 认证切换、取消 `/api/workspace` `launch_mode` 并在 `launch` 补 `RequiredDeps` 校验。
- **补全 `arch_boundary_test.go` 盲区**：
  - SemVer 下沉至 `catalog`，`DefaultNpmRegistries` 移入 `catalog`，解决 `catalog -> selfupdate/netutil` 两条 R6 传递链；
  - 将 `internal/agents/...` 纳管配置隔离检查，剥离 `antigravity` 对 `internal/install` 的直接依赖；
  - 升级 `arch_boundary_test.go` 检查传递依赖闭包。
- **修复 GUI 密钥护栏绕过（P1-2）**：后端 `sameBaseURL` 改同 Origin 校验，前端删除掩码状态机与 `/api/profile/key`，顺手修 `refreshUpdatesOnly` `inspectSeq` 竞态与原生 ✕ `busy` 守卫。
- **验证门禁**：`go test -count=1 ./internal`（新边界测试全绿）+ `go test -count=1 ./...` + `scripts/test-delivery.ps1`。

### Batch 3：大块减脂与去重（2–4 天，中等风险，按模块拆 PR）
1. **PR 3A — 探测与验活瘦身**：删除 `provider/client.go` 畸形预检，统一 HTTP 错误分类（修 P1-18/19、补 HTTP 529、推理模型 256 token）、合并 SSE 解析；若 Batch 0 拍板移除审计工作台，同 PR 整体切除 `verify/audit*` + `netprobe/audit.go` + GUI `/api/audit` + WebView 三模式。
2. **PR 3B — Codex 模型目录 & 预设清理**：前后端同步删除 `codex_prompt.md` + `onboard-models.json` + `CatalogModels`；删除争议 Tier-2 默认预设并收敛 `backup.go`/`PreLoginSnapshot`/`cfgflow` 样板。
3. **PR 3C — 安装/探测/MSIX 合并**：消除 `InspectDevice` 双重 CLI 探测、统一 4 套运行时安装骨架、瘦身 `msstore/installer.go`、去重跨包工具函数（遵守 DAG 与 R5 红线）。
4. **PR 3D — GUI 前端与 CLI 菜单瘦身**：拆 `app.js` `render()`、抽 `act()`、能力位数据驱动去 13 处硬编码、前端安装队列改后端单次调用；将 `flow_menu.go` 移至 `internal/cli/menu.go` 并移除 `cli.EngineRunner` 透传接口。
- **验证门禁**：每个子 PR 独立跑满四项验证门禁，确认零功能回退、LOC 净下降。

### Batch 4：长期债务清算（渐进式）
- 分 5 个小 PR 将 `engine.Engine` 35 个测试专用注入字段与 `internal/engine/` 8,869 行波次测试逐包下沉至 `inspect`/`setup`/`cfgflow`/`netprobe`/`launch`，每完成一个子包即同步调低 `internal/arch_boundary_test.go` 的字段数与测试文件数棘轮上限（目标 `Engine <= 10` 字段、`internal/engine/` 仅保留端到端冒烟测试）。
- 重构 `scripts/vm-e2e.ps1` 去重并清理过时历史回归用例；按需协同瘦身 `scripts/install.ps1` 与 `scripts/test-delivery.ps1`。
