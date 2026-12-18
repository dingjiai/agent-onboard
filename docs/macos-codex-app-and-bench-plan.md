# macOS Codex App 一等公民化与 macOS 全量压测方案（A/B 组 + 外部审计修订版）

> 日期：2026-12-19
> 状态：**目标一与目标二已全部落地，并完成 Windows 11 沙盒（smoke + full）与真实 Apple Silicon Mac（M6 / macOS 27.2.1 无 VPN）双轮实机闭环**
> 约束基线：[AGENTS.md](../AGENTS.md)、[architecture-decoupling.md](../.agents/rules/architecture-decoupling.md)、[anti-bloat.md](../.agents/rules/anti-bloat.md)、[testing-hygiene.md](../.agents/rules/testing-hygiene.md)、[product-decisions.md](product-decisions.md)

---

## 0. 背景与两大目标

目前在 macOS 上通过 `curl -fsSL https://get.dingjiai.com/install.sh | sh` 安装并运行 `agent-onboard` 时，仅能看到 3 个跨平台 CLI 助手（`Codex CLI`、`Claude Code`、`Antigravity CLI`），看不到 `Codex App`。根因是 `ComponentCodexApp` 与 `targetRecipes[codex-app]` 在 `internal/catalog/catalog.go` 中写死了 `Platforms: []string{"windows"}` 与 `Driver: DriverMSStore`，在 `internal/inspect/inspect.go:354` 按 OS 过滤隐藏。

本方案覆盖以下两项任务，目标是**零膨胀、严守架构契约、零宿主机污染**：

1. **目标一（产品能力）**：将 **macOS 版 `Codex App`（`codex-app`）** 纳入一等公民，支持探测、查新、免 root 安装与原子更新、运行中检查、3A 副本一致校验安全卸载、官方账号登录拉起与 CLI 提示对齐（顺手补齐 `configure --help` / `verify --help` 漏写的 `codex-app` 文案）。
2. **目标二（质量保障）**：在 `scripts/bench/` 下构建 **macOS 专属全量压测套件**，可在真实 Mac 上免 PowerShell、免 Homebrew、零宿主污染地一键运行 `smoke` / `full` 压测，并输出与 Windows/WSL 套件同 Schema 的 `results.jsonl`、`metrics.csv` 与 `report.md`。

---

## 1. 不可违背的仓库硬契约与 AST 棘轮

实测核对 `internal/arch_boundary_test.go` 当前水位，以下红线必须在实现中 100% 满足：

| 契约 / 棘轮 | 当前精确水位 | 本方案守卫方式 |
| --- | --- | --- |
| `engine.Engine` 字段上限（`arch_boundary_test.go:399-400`） | **43 / 43** 总字段，**39 / 39** 导出字段（**0 余量**） | **零新增 `Engine` 字段**；复用现有 `CodexAppInstallerFn`、`StoreAppInstallerFn`、`ProbeComponentFn` 与 `DetectOpts.OSOverride`，macOS 专属测试 seam 放在 `internal/detect` / `internal/install` / `setup.Runner` |
| `internal/engine/*_test.go` 文件上限（`arch_boundary_test.go:401`） | **18 / 18**（**0 余量**） | **零新建 `internal/engine/*_test.go`**；全部新单测下沉到 `catalog` / `detect` / `install` / `inspect` / `setup` / `launch` / `cli` 子包 |
| 兄弟包零互导（`R1`） | `inspect`/`setup`/`cfgflow`/`netprobe`/`launch` 严格隔离 | 只读 `.app` 探测放 `internal/detect`（镜像 `appx.go`），下载/安装/卸载放 `internal/install`（三者均已合法导入） |
| 离线/只读边界（`R2`/`R3`/`R4`/`R5`） | `setup` 禁碰配置，`cfgflow` 禁联网，`netprobe` 禁安装，`launch` 禁配置/联网 | 保持所有 macOS `.app` 安装逻辑在 `internal/install/macapp*.go`（自动受 `R3`/`R4` 封禁覆盖，不新建易漏审的子包） |
| 核心跨平台纯洁性（`R6` 含传递闭包） | `catalog`/`redact`/`i18n` 禁止直接或间接引入 `os/exec`/`net/http` | `catalog` 仅存放纯静态常量与 `(goos, goarch)` 匹配函数 |
| 零新依赖（`anti-bloat.md` #4） | `go.mod` 不新增任何依赖 | 仅用 Go 标准库（`encoding/xml`、`archive/zip`）与已有 `golang.org/x/sys/unix` + macOS 原生系统工具（`/usr/bin/ditto`、`/usr/bin/codesign`、`/usr/bin/plutil`、`/usr/bin/open`） |

---

## 2. Gate 0：上游一手真值实测记录（已闭环）

已于 2026-12-18 通过只读抓取 `appcast.xml` 与 HTTP Range 读取真实 ZIP Central Directory、`Contents/Info.plist` 及 Mach-O 代码签名段，锁定全部一手真值：

| 校验项 | 实测真值 | 对实现的影响 |
| --- | --- | --- |
| Sparkle Feed | `https://persistent.oaistatic.com/codex-app-prod/appcast.xml` | XML 命名空间 `http://www.andymatuschak.org/xml-namespaces/sparkle` |
| `<item>` 字段布局 | `<sparkle:version>43690</sparkle:version>`、`<sparkle:shortVersionString>26.1215.22330</sparkle:shortVersionString>`、`<sparkle:minimumSystemVersion>13.0</sparkle:minimumSystemVersion>`、`<sparkle:hardwareRequirements>arm64</sparkle:hardwareRequirements>` | 字段是 `<item>` **子元素**而非 `<enclosure>` 属性（解析器同时兼容子元素与属性）；直接 `<item><enclosure>` 为完整 `.zip`，必须忽略嵌套 `<sparkle:deltas>` 里的 `.delta` |
| 归档包名与体积 | `ChatGPT-darwin-arm64-26.1215.22330.zip`（**746,315,347 字节 ≈ 712 MiB**），内部含 **35 个软链** | 安全下载上限提高至 **2 GiB**（避免 1 GiB 误杀）；`darwin` 必须用 `/usr/bin/ditto -xk` 保留 35 个内部 `.framework` 软链 |
| 顶层 `.app` 与 `Info.plist` | 顶层 `ChatGPT.app`，XML plist：`CFBundleIdentifier = com.openai.codex`、`CFBundleExecutable = ChatGPT`、`CFBundleShortVersionString = 26.1215.22330`、`CFBundleVersion = 43690`、`LSMinimumSystemVersion = 13.0` | 同时兼容 `Codex.app` 与 `ChatGPT.app`，动态读取 `CFBundleExecutable`，严格按 `com.openai.codex` 锚定并显式拒绝 `com.openai.chat`；系统门槛按 `appcast` 动态判定（当前 `13.0`，兜底 `13.0`） |
| Mach-O 代码签名（`cffaedfe` arm64） | `Identifier = com.openai.codex`、`TeamIdentifier = 2DC432GLL2`、`Authority = Developer ID Application: OpenAI OpCo, LLC (2DC432GLL2)` | 锁定常量 `MacTeamIDCodexApp = "2DC432GLL2"` 与 `MacBundleIDCodexApp = "com.openai.codex"` |

---

## 3. A/B 组核心分歧与对抗评审裁决

本方案由 **A 组（极简架构设计）** 与 **B 组（契约、安全与 macOS 边界对抗评审）** 独立审阅源码后交锋收敛，并已吸纳外部二次审计意见。以下是 7 个关键分歧点与最终裁决：

| 议题 | A 组主张（极简优先） | B 组 / 外部审计反驳（边界/安全优先） | 最终裁决（收敛方案） |
| --- | --- | --- | --- |
| **1. `Driver` 标识是否复用 `DriverMSStore`** | 继续沿用 `DriverMSStore`，在代码里按 `targetOS == "darwin"` 分流，减少改动面 | 审计出 15 处 `DriverMSStore` 硬编码：`uninstall.go:436` 对 `msstore` 永久返回“无需管理员”，`menu.go:480,662,762` 与 `app.js` 会把外部 `/Applications/Codex.app` 误判为可免权自动更新 | **采用 B 组语义 + A 组零扰动折中**：新增 `DriverMacApp = "macos-app"`，在 `ComponentSpec` 增加 `EffectiveDriver(goos)`（`codex-app` 在 `darwin` 返回 `DriverMacApp`，在 `windows` 仍返回 `DriverMSStore`）。**Windows GUI/测试零改动**，macOS 端自动获得诚实的 `driver: "macos-app"` 与外部应用保护 |
| **2. `.app` 只读探测放 `install` 还是 `detect`** | 统一放 `internal/install/macos_app.go`，少建文件 | 应镜像 Windows `detect/appx.go` 模式：只读探测放 `internal/detect/macapp*.go`，下载/安装/卸载放 `internal/install/macapp*.go`，职责更清晰，且 `inspect`/`setup`/`launch` 三包都已合法导入 `detect` | **采用 B 组**：只读放 `internal/detect/macapp*.go`，变更操作放 `internal/install/macapp*.go`；不新建子包，天然受 `R3`/`R4` 约束 |
| **3. 外部 `/Applications` 既有应用更新与卸载策略** | 若 `/Applications` 可写则尝试原地更新，不可写报错 | macOS `/Applications` 权限常为 `0775 root:admin`，目录可写但 `.app` 内部子目录可能是 `root:wheel 0755`；**连 `rename(2)` 也只检查父目录权限，不检查包内子目录**，若先改名再 `RemoveAll` 撞到 `EACCES` 会留下半残应用 | **采用严格整包预检策略**：<br>① 新装一律免 root 规范化落盘到 `~/Applications/Codex.app`（`Managed=true`）；<br>② 已有外部副本（`Managed=false`，兼容 `Codex.app` 与 `ChatGPT.app`）时，绝不偷偷在 `~/Applications` 另装第二份；更新提示用户通过原方式或应用内检查更新；<br>③ 显式卸载外部副本前，**先执行只读整包目录可写性遍历**（父目录及包内每一层目录均须满足 `unix.W_OK \| unix.X_OK`，不跟随软链），任何子目录不可写即提前中止并给出清晰权限指引，杜绝半删损坏 |
| **4. 上游包名漂移与 ChatGPT Classic 隔离（外部审计 P0）** | 初版按 `Codex.app` 文件名做探测/解压/卸载护栏 | OpenAI macOS 包顶层已改为 `ChatGPT.app`（`CFBundleExecutable = ChatGPT`），且 Codex App（`com.openai.codex`）与 ChatGPT Classic（`com.openai.chat`）共享同一 Team ID（`2DC432GLL2`），按包名或仅按 Team ID 判定会漏检或误伤普通 ChatGPT | **全面采纳**：探测、解压、卸载护栏均**同时兼容 `Codex.app` 与 `ChatGPT.app`**，身份锚点严格锁定 **`CFBundleIdentifier == com.openai.codex` + `TeamIdentifier == 2DC432GLL2`**，并**显式拒绝 `com.openai.chat`**（配专门负例单测）；托管新装统一规范化落盘至 `~/Applications/Codex.app`（不与可能并存的 `ChatGPT.app` 冲突） |
| **5. 压测中 macOS 自更新如何测 HTTPS 校验** | 沿用 `w1-wsl-linux.sh`，用 `SSL_CERT_FILE="$CA_PEM"` 测 `https://127.0.0.1` | **核实 Go stdlib 源码（`crypto/x509/root_darwin.go`）确认：Go 在 macOS 上完全忽略 `SSL_CERT_FILE`！** `w1-wsl-linux.sh` 写法在 Mac 上 100% 失败；且绝不允许 `security add-trusted-cert` 污染宿主钥匙串 | **采用 B 组**：macOS 压测自更新使用 `http://127.0.0.1:<port>`（`internal/selfupdate/url_policy.go:41-44` 已原生放行严格 loopback，同时仍拦截非回环 HTTP 与 `?redirect_http=1` 降级重定向）；HTTPS 证书链逻辑仍由 Go 单测与 Linux 压测覆盖 |
| **6. 真机 Mac 压测的宿主防污染边界** | 隔离 `HOME` + `AGENT_ONBOARD_SYSTEM_APPS_DIR` + 排除 Homebrew 的 `SYSBIN_DIR` | 补充抓出 3 个极隐蔽的真机泄漏点：<br>① `claude/platform_unix.go` 与 `antigravity/platform_unix.go` 调 `security` 会**绕过 `$HOME` 读宿主真实 macOS Keychain**；<br>② `open` 会通过 LaunchServices/`cfprefsd` 污染真实 Dock/Preferences；<br>③ `/tmp` 是 `/private/tmp` 软链，不规范化会导致 `SamePath` 误判 | **全部采纳 B 组**：<br>① `SYSBIN_DIR` 不放 `/usr/bin/security`，改放 2 行桩脚本固定返回退出码 `44`（`errSecItemNotFound`）；<br>② `SYSBIN_DIR` 排除 `open`，压测绝不拉起真实 GUI App；<br>③ 启动即 `pwd -P` 规范化 `ISOLATED_ROOT`；<br>④ 环境变量 `AGENT_ONBOARD_MACOS_APPS_DIR` 隔离系统应用目录，且末尾执行宿主目录指纹零变更终检 |
| **7. macOS BSD 工具链与无 PowerShell 报告生成** | `perl`/`python3` 做 `now_ms`，纯 POSIX watchdog 替代 `timeout`，`bench-helper` 新增 `build-report` | BSD `date +%s%3N` 会**静默退出 0 并输出字面量 `3N`** 导致算术崩溃；stock macOS 无 `timeout`、无 `sha256sum`、无 `pwsh`、默认 Bash 3.2。把 `now-ms`、`run-timeout`、`report` 统一塞进 `bench-helper`（纯 Go 零依赖）最稳最干净 | **采用 B 组统一收口**：在 `scripts/bench/helper/main.go` 一次性补齐 `-bin-darwin`、`mock-codex-app`、`now-ms`、`run-timeout`、`report` 5 个轻量能力，macOS 压测脚本零外部工具依赖且 100% Bash 3.2 兼容 |

---

## 4. 目标一收敛方案：macOS `codex-app` 一等公民

### 4.1 架构与数据流总览

```text
catalog (纯静态元数据: Platforms=["windows","darwin/arm64"], EffectiveDriver)
   │
   ├──► detect/macapp*.go (只读: 扫描 ~/Applications → /Applications, 解析 Info.plist XML/bplist00, macOS 版本 & Rosetta 探测)
   │       ▲                  ▲                  ▲
   │       │                  │                  │
   ├──► inspect/probe.go   setup/store.go    launch/app_darwin.go
   │    inspect/inspect.go setup/uninstall.go (仅进程检测 + open -a, 零网络零配置)
   │    inspect/doctor.go  (联网查 appcast.xml,
   │                       ditto+codesign+原子替换,
   │                       3A 校验卸载, 零碰 ~/.codex)
   └──► cli/dispatch.go, cli/help.go, engine/flow_login.go, agents/codex/{app_adapter,defaults}.go
```

### 4.2 关键设计细节

1. **平台 + 架构 + 系统版本门槛**：
   - `internal/catalog/catalog.go`：
     - `Platforms` 语法向后兼容，支持 `"<os>"` 或 `"<os>/<arch>"`。
     - `ComponentCodexApp` 与 `targetRecipes[codex-app]` 改为 `Platforms: []string{"windows", "darwin/arm64"}`。
     - 新增 `SupportsTarget(goos, goarch string) bool`（`SupportsPlatform(goos)` 保留兼容），并在 `inspect`（`probe.go`、`inspect.go`、`doctor.go`）与 `launch`（`launch.go:797`）全部切到 `SupportsTarget(targetOS, targetArch)`。
     - 新增 `DriverMacApp DriverKind = "macos-app"` 与 `(c ComponentSpec) EffectiveDriver(goos string) DriverKind`。
   - `internal/detect/os_unix.go` + `os_darwin.go` + `detect.go:172`：
     - 在 `darwin` 读取 `kern.osproductversion` 填入 `OSInfo.Major`（如 `14`、`15`），并检查 `sysctl.proc_translated` 识别 Rosetta 2。
     - 修复 `detect.go:172-180` 硬编码 `"windows/%s"` 的模拟架构提示，改为使用 `r.OS.GOOS`。
   - **前置拦截**：
     - Intel Mac（`darwin/amd64`）：交互菜单/体检自动隐藏 `codex-app`；若显式运行 `agent-onboard install --target codex-app`，在发任何网络请求前直接返回清晰 `ui.UserError`（提示 Apple Silicon 限定，建议使用 `codex-cli`）。
     - macOS 版本门槛：按 `appcast.xml` 返回的 `<sparkle:minimumSystemVersion>` 动态校验（当前官方为 `13.0`，缺失时兜底 `13.0`），低于要求时在下载前拦截提示，避免误拦 macOS 13 Ventura 用户。

2. **探测与归属判定（`internal/detect/macapp*.go`）**：
   - 搜索顺序：**优先 `~/Applications`**，其次 `/Applications`（支持环境变量 `AGENT_ONBOARD_MACOS_APPS_DIR` 覆盖系统应用扫描目录，供压测与隔离单测使用，默认为 `/Applications`）；在每个目录下同时检查 **`Codex.app` 与 `ChatGPT.app`** 两个确定候选名（不递归全盘扫描）。
   - **严格身份过滤（绝不误伤 ChatGPT Classic）**：仅当 `Info.plist` 中 **`CFBundleIdentifier == "com.openai.codex"`** 时才判定命中；遇到 `com.openai.chat`（ChatGPT Classic）或任意其他 Bundle ID 必须**显式跳过/拒绝**。
   - `Info.plist` 读取：纯 Go `encoding/xml` 快速路径 + 在 `darwin` 上遇到 `bplist00` 魔数时调 `/usr/bin/plutil -convert xml1 -o - <path>` 转 XML 解析，提取 `CFBundleIdentifier`、`CFBundleShortVersionString`、`CFBundleVersion`、`CFBundleExecutable`。
   - 复用现有字段零扩张：
     - `ComponentProbeResult.Location` = 实际命中的 `.app` 规范路径（如 `/Users/alice/Applications/Codex.app` 或 `/Applications/ChatGPT.app`）
     - `ComponentProbeResult.Version` = `CFBundleShortVersionString`
     - `ComponentProbeResult.BundleVersion` = `CFBundleVersion`
     - `ComponentProbeResult.PackageFullName` = `CFBundleIdentifier`（`com.openai.codex`）
   - 严格托管归属：`Managed = true` **当且仅当** `state.json` 中 `st.HasManagedTarget("codex-app")` 且 `st.Targets["codex-app"].InstallKind == state.InstallKindMacApp` 且 `fsutil.SamePath(st.Targets["codex-app"].InstallDir, probedPath)`。

3. **查新、下载、验签与原子安装/更新（`internal/install/macapp*.go`）**：
   - **查新**：`GET <OpenAICDNBase>/appcast.xml`（默认 `https://persistent.oaistatic.com/codex-app-prod/appcast.xml`，支持 `AGENT_ONBOARD_CODEX_APP_URL` 覆盖用于压测/自定义源）。用标准库 `encoding/xml` 解析最新 `darwin/arm64` enclosure 的 `url`、`sparkle:shortVersionString`、`sparkle:version`。
   - **HTTPS 与域名白名单**：非 override 时强制 `https://` 且下载 URL 与重定向目标域名必须在 OpenAI 允许列表内（如 `persistent.oaistatic.com`）；override 时仅允许 `https://` 或严格 loopback `http://127.0.0.1` / `localhost` / `[::1]`（对齐 `antigravity.go:101-111`）。
   - **解压与双阶段防 Zip-Slip（含 `S_IFLNK` 预扫）**：
     1. 下载到 `<AppHome>/cache/codex-app/`（`0700`）并设体积上限 **2 GiB**（当前真实 zip 为 ~712 MiB）；
     2. 在调 `ditto` **之前**，先用 Go `archive/zip` 做全量只读预扫描：
        - 拒绝任意含 `..` 或绝对路径的条目名；
        - **强制检查 `f.Mode()&os.ModeSymlink != 0`（`S_IFLNK`）条目**：读取软链目标路径，拒绝绝对路径目标，以及相对于 `filepath.Dir(entryPath)` 规范化后逃逸暂存根目录的软链（防止 `ditto` 解压过程中顺着恶意软链写穿目录）；
     3. 在 `darwin` 上调用 `/usr/bin/ditto -xk <zip> <stageDir>` 解压（保留 `.framework` 软链、Mach-O 执行位与 `_CodeSignature` 封条），解压后再遍历复核内部软链不逃逸 `.app` 根目录（纵深防御）；
     4. 非 `darwin` 单测环境提供纯 Go zip 解压桩以保持三平台 `go test` 全绿。
   - **三重签名与身份强制钉扎（砍掉冗余 Ed25519，绝不跑 `xattr -cr`）**：
     - 校验 `stageDir` 中存在唯一真实目录（`os.Lstat` 非软链），且目录名为允许的顶层包名之一（`Codex.app` 或 `ChatGPT.app`）；
     - 解析其 `Contents/Info.plist`：`CFBundleIdentifier` **必须精确等于 `com.openai.codex`**（显式拒绝 `com.openai.chat`），且 `Contents/MacOS/<CFBundleExecutable>` 存在且为常规可执行文件（不写死可执行文件名，从 `CFBundleExecutable` 动态读取）；
     - 官方正式源（真实 `darwin`）：**强制**执行 `/usr/bin/codesign --verify --deep --strict --verbose=2 <staged.app>`，并解析 `codesign -dv --verbose=4` 三重钉扎校验：`TeamIdentifier=<Gate 0 确认值，预期 2DC432GLL2>`、`Identifier=com.openai.codex`、`Authority=Developer ID Application:`；不再重复造 Go 侧 Sparkle Ed25519 预校验（避免维护易轮换公钥与冗余代码）；
     - 压测 loopback override 模式：跳过 Apple 公证签名，但仍强制执行 `Info.plist` + `CFBundleIdentifier == com.openai.codex` + 可执行文件 + Zip-Slip（含 symlink）校验。
   - **运行中拦截 + 规范化同卷原子替换**：
     - 托管新装统一规范化落盘为 `~/Applications/Codex.app`（避免覆盖用户可能自行安装的普通 `~/Applications/ChatGPT.app`）；托管升级沿用已记录的 `InstallDir`；
     - 若目标已存在且有进程路径命中 `<dest>/Contents/`，直接拒绝并提示用户先 `⌘Q` 完全退出；
     - 暂存目录创建在 `filepath.Dir(dest)`（即 `~/Applications/.codex-app-stage-XXXX`，同 APFS 卷保证 `rename(2)` 原子性），执行 `replaceDirectoryAtomically`（先移旧到 `.old`，再移新到目标路径，最后删 `.old`；失败即回滚）；
     - 安装成功后清理缓存 `.zip`（遵守 `product-decisions.md:80`），写入 `state.json`（`InstallKindMacApp = "macos-app"`，不升 `CurrentSchemaVersion`）。

4. **3A 副本一致安全卸载（`internal/setup/uninstall.go` + `internal/install/macapp.go`）**：
   - 沿用 `verifyExpectedUninstallCopy`（核对 `Location`、`Version`、`BundleVersion`、`PackageFullName`/`CFBundleIdentifier`、`Managed`）；
   - 删除前 **6 重 fail-closed 护栏**：
     1. 路径为绝对路径，且目录名属于允许的包名白名单（`Codex.app` 或 `ChatGPT.app`）；
     2. 父目录仅为 `~/Applications`、`/Applications` 或 `AGENT_ONBOARD_MACOS_APPS_DIR`；
     3. `os.Lstat` 确认是真实目录而非符号链接；
     4. 重新读取 `Contents/Info.plist` 确认 **`CFBundleIdentifier == "com.openai.codex"`**（显式拒绝 `com.openai.chat`，彻底杜绝误删普通 ChatGPT Classic）；
     5. 确认无运行中进程命中 `<appPath>/Contents/`；
     6. **先做只读整包目录可写性遍历（不跟随软链）**：验证父目录与 `.app` 内部**所有子目录**均对当前用户具备 `unix.W_OK | unix.X_OK`（规避 POSIX `rename(2)` 只检父目录却在 `RemoveAll` 撞 `root:wheel` 子目录留下半残应用的风险）；任一目录不可写立即中止并返回清晰权限指引，全部可写后再执行同目录原子移出与清理；
   - 若为托管副本，同步清理 `state.json` 中 `codex-app` 记录；
   - **严禁触碰** `~/.codex`、`~/Library/Application Support/Codex`、`~/Library/Caches/*`、`~/Library/Preferences/*`。

5. **登录、启动、CLI 提示与帮助文案对齐**：
   - `internal/launch/app_darwin.go`（`//go:build darwin`）：实现 `defaultIsDesktopAppRunning`（精确匹配 `<location>/Contents/MacOS/` 进程，受 `testing.Testing()` 保护）与 `defaultLaunchDesktopAppWithEnv`（`/usr/bin/open -a <location>`）；`internal/launch/app_other.go` 改为 `//go:build !windows && !darwin`。
   - `internal/engine/flow_login.go:114,135,173`：放开 `darwin` 走桌面端登录流程，并按 OS 区分提示文案（macOS 提示 `⌘Q` 退出 / Dock，不再说 Windows 系统托盘）。
   - `internal/cli/dispatch.go:186-193` & `internal/launch/launch.go:597`：macOS 安装后/启动失败提示改为「应用程序（`~/Applications`）或聚焦搜索（Spotlight）」，不再提示「开始菜单」。
   - `internal/agents/codex/app_adapter.go:43` & `defaults.go:279`：安装源标签与手动安装指引按 OS 区分（Windows 显示 Store/MSIX，macOS 显示官方 `Codex.dmg` + Apple Silicon macOS 14+ 说明）。
   - `internal/cli/help.go:146,155,169,181`：顺手补齐 `configure --help` 与 `verify --help` 漏掉的 `codex-app` 说明。
   - `scripts/check-sources.sh:117`：补充探测 `appcast.xml` 与 `Codex.dmg`。

### 4.3 目标一完整文件改动清单

| 文件 | 操作 | 改动要点 |
| --- | --- | --- |
| `internal/catalog/catalog.go` | 修改 | 新增 `DriverMacApp`、`MacAppNameCodexApp = "Codex.app"`、`MacAppCompatNames = ["Codex.app", "ChatGPT.app"]`、`MacBundleIDCodexApp = "com.openai.codex"`、`MacTeamIDCodexApp`（Gate 0 确认，预期 `2DC432GLL2`）、`SupportsTarget(goos, goarch)`、`EffectiveDriver(goos)`；`codex-app` 平台改为 `["windows", "darwin/arm64"]` |
| `internal/state/state.go` | 修改 | 新增常量 `InstallKindMacApp = "macos-app"`（不改 Schema 版本）；**补齐 `InstallKindForDriver`（L194：`case catalog.DriverMacApp: return InstallKindMacApp`）与 `FallbackFromDiskForOS`（L276-280：按 `spec.EffectiveDriver(normOS)` 跳过 `DriverMSStore` 与 `DriverMacApp`，避免误落盘/误反推为 `InstallKindNpm`）** |
| `internal/detect/os_unix.go`、`os_darwin.go`、`detect.go` | 修改/新建 | `darwin` 读 macOS 主版本号与 Rosetta 2 标识；修复 `detect.go:172` 硬编码 `"windows/%s"` |
| `internal/detect/macapp.go`、`macapp_darwin.go`、`macapp_other.go` | 新建 | 只读 `.app` 扫描（`~/Applications` → `/Applications`，同时识别 `Codex.app` 与 `ChatGPT.app`，严格按 `CFBundleIdentifier == com.openai.codex` 过滤并显式拒绝 `com.openai.chat`）、`Info.plist` XML/`plutil` 解析、测试 seam |
| `internal/install/macapp.go`、`macapp_darwin.go`、`macapp_other.go` | 新建 | Sparkle `appcast.xml` 拉取解析、HTTPS/域名校验、`archive/zip` 预扫（防 `..`/绝对路径/**`S_IFLNK` 软链目标逃逸**）、`ditto -xk`、`codesign --verify --deep --strict` + `TeamIdentifier` + `com.openai.codex` 三重钉扎（无冗余 Ed25519）、运行中检查、规范化同卷原子替换、整包只读目录可写性预检 + 6 重护栏安全卸载 |
| `internal/install/uninstall.go`、`uninstall_unix.go` | 修改 | 外部 macOS `.app` 权限预检接入整包目录 `W_OK \| X_OK` 只读遍历（同步支撑 CLI 确认前权限预警） |
| `internal/inspect/probe.go`、`inspect.go`、`doctor.go` | 修改 | 全量切 `SupportsTarget(os, arch)`；`Driver` 填 `EffectiveDriver(os)`；`DriverMacApp` 探测、远程 `appcast.xml` 查新与 `doctor` 检查项 |
| `internal/setup/components.go`、`store.go`、`install.go`、`uninstall.go` | 修改 | 平台/架构/macOS 最低版本（动态按 `appcast` 最低版本，兜底 `13.0`）前置门禁；按 `EffectiveDriver` 分流 `DriverMacApp` 安装/更新/卸载，复用 `CodexAppInstallerFn`/`StoreAppInstallerFn` |
| `internal/engine/flow_login.go`、`flow_uninstall.go` | 修改 | 放开 `darwin` 桌面登录流程与文案；`flow_uninstall.go` 识别 `DriverMacApp` |
| `internal/launch/app_darwin.go`、`app_other.go`、`launch.go` | 新建/修改 | macOS 运行中检测与 `open -a` 拉起；切 `SupportsTarget`；修正 Spotlight/Applications 提示 |
| `internal/agents/codex/app_adapter.go`、`defaults.go` | 修改 | 跨平台 `InstallSourceLabel` 与 OS 感知 `CodexAppManualGuideForOS(goos)`（macOS 指引标注 Apple Silicon / macOS 13+ 与 `Codex.dmg`） |
| `internal/cli/dispatch.go`、`help.go` | 修改 | macOS 安装后 Spotlight/`~/Applications` 提示；补齐 `configure`/`verify --help` 的 `codex-app` |
| `scripts/check-sources.sh` | 修改 | 增补 `appcast.xml` 与 `Codex.dmg` 上游健康探测 |
| 各对应子包 `*_test.go` | 修改/新建 | 全量隔离单测（`catalog_test.go`、`detect/macapp_test.go`、`install/macapp_test.go`、`inspect/probe_test.go`、`setup/store_test.go`、`setup/uninstall_test.go`、`launch/launch_test.go`、`cli/menu_test.go`）；**零新增 `internal/engine/*_test.go`** |

---

## 5. 目标二收敛方案：macOS 真机全量压测套件

### 5.1 设计原则：真机零污染、零外部依赖、与 Windows/WSL 报告同 Schema

在真实 Mac 上运行压测，必须解决 WSL 压测脚本（`w1-wsl-linux.sh`）里不存在的 **6 大真机红线**：

1. **宿主目录绝对隔离**：
   - `ISOLATED_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/ao-macos-bench.XXXXXX")"` 并立刻 `ISOLATED_ROOT="$(cd "$ISOLATED_ROOT" && pwd -P)"` 消除 `/tmp` → `/private/tmp` 软链偏差。
   - 设定 `HOME="$ISOLATED_ROOT/home"`、`TMPDIR="$ISOLATED_ROOT/tmp"`、`SHELL="/bin/zsh"`、`AGENT_ONBOARD_CLI="1"`、`AGENT_ONBOARD_MACOS_APPS_DIR="$ISOLATED_ROOT/sys-apps"`。
   - **macOS `AppHome` 路径修正**：Go 在 macOS 下忽略 `XDG_CONFIG_HOME`，实际路径为 `"$HOME/Library/Application Support/agent-onboard"`（含空格，脚本所有路径变量必须双引号包裹）。
   - `trap cleanup EXIT` 无论成败一律清理后台 `mock-api` / `fault-proxy` 进程并 `rm -rf "$ISOLATED_ROOT"`。
2. **彻底切断宿主 macOS Keychain 泄漏**：
   - 构造白名单 `SYSBIN_DIR`（排除 `/opt/homebrew/bin`、`/usr/local/bin`、宿主机 `node`/`npm`/`codex`/`claude`/`agy`）。
   - **绝不软链 `/usr/bin/security`**，改为在 `SYSBIN_DIR/security` 放一个 2 行桩脚本 `#!/bin/sh` + `exit 44`（模拟 `errSecItemNotFound`），防止 `claude` / `antigravity` 探针穿透 `$HOME` 读宿主真实登录钥匙串。
3. **禁止 LaunchServices / Dock / `cfprefsd` 污染**：
   - `SYSBIN_DIR` 排除 `/usr/bin/open`；压测中绝不启动真实下载的 GUI `.app`，通过磁盘结构、`Info.plist`、`codesign --verify --deep --strict`、状态文件与配置指纹验证。
4. **Go `x509` 在 macOS 忽略 `SSL_CERT_FILE` 的正确处理**：
   - 自更新压测采用 `http://127.0.0.1:<port>/update/manifest/...`（原生命中 `selfupdate` 的 loopback 放行策略），同时验证非 loopback HTTP 拒收、SHA-256 篡改拒收、反降级、以及跳转到非 loopback HTTP 的重定向降级拒收；**绝不执行 `security add-trusted-cert`**。
5. **100% 兼容 Stock macOS（Bash 3.2 + BSD 工具链，零 Homebrew / PowerShell 依赖）**：
   - 严禁 Bash 4+ 语法（无 `declare -A`、无 `${v,,}`、无 `mapfile`），通过 `/bin/bash -n` 门禁。
   - 通过扩展 `scripts/bench/helper/main.go`（纯 Go 零依赖）提供：
     - `bench-helper now-ms`（避开 BSD `date +%s%3N` 输出字面量 `3N` 的坑）；
     - `bench-helper run-timeout -sec N -- <cmd...>`（替代缺失的 GNU `timeout`）；
     - `bench-helper report -run-dir <dir>`（输出与 `scripts/bench/build-report.ps1` 完全一致的 21 列 `metrics.csv` 与 6 节 `report.md`）；
     - `bench-helper mock-api` 增加 `-bin-darwin`（服务 `darwin/<arch>` 自更新）与 `/codex-app/appcast.xml` + 内存动态生成合法 `.zip`/`.app`（含内部 `.framework` 软链与可控故障 `?bad_bundle_id=1`、`?zip_slip=1`、`?tamper=1`、`?redirect_http=1`，零二进制入库）。
6. **宿主机零变更终检（Host Non-Mutation Audit）**：
   - 压测启动前记录真实 `$ORIG_HOME/.codex`、`$ORIG_HOME/.claude`、`$ORIG_HOME/.claude.json`、`$ORIG_HOME/.gemini`、`$ORIG_HOME/.zshrc`、`$ORIG_HOME/Applications/Codex.app`、`/Applications/Codex.app`、`$ORIG_HOME/Library/Application Support/agent-onboard` 的存在性与摘要指纹；结束前逐项复核，只要任一宿主路径发生变更即判 FAIL。

### 5.2 目标二文件清单

| 文件 | 操作 | 职责 |
| --- | --- | --- |
| `scripts/bench/helper/main.go` | 修改 | 扩展 `mock-api`（`-bin-darwin` + 内存生成 Sparkle `appcast.xml` & `.app` zip 及故障模式），新增 `now-ms`、`run-timeout`、`report` 三个纯 Go 子命令 |
| `scripts/bench/run-bench-macos.sh` | 新建 | Bash 3.2 兼容的 macOS 全量压测主脚本：`bash scripts/bench/run-bench-macos.sh --profile smoke\|full [--skip-build] [--live-codex-app]`。自动本地编译原生 `darwin/<arch>` 候选二进制（`main` / `old=0.2.10` / `new=0.2.99` / `bench-helper`）到已被 `.gitignore` 忽略的 `scripts/bench/payload/darwin-<arch>/`，结果落盘至 `scripts/bench/runs/run-<ts>-macos-<profile>/` |
| `scripts/bench/4-macOS压测-macos.command` | 新建 | Finder 可直接双击的极简入口脚本（选择 `1=smoke` / `2=full`，跑完打印 `report.md` 路径并提示查看） |

### 5.3 macOS 压测 14 维全量用例矩阵

| # | 维度 | `smoke`（约 3–5 分钟） | `full`（完整压测） | 核心断言 |
| --- | --- | --- | --- | --- |
| 1 | `delivery` | `sh -n` / `/bin/bash -n` / `zsh -n` 校验 `scripts/install.sh`、`run-bench-macos.sh`、`check-sources.sh` | 同左 + 跑 `check-sources.sh` | 零语法错误、上游源健康 |
| 2 | `cli-guard` & `inspect` | `version`、拒绝 `-k`/`--all`/`--restore`/`workspace`、干净态 `doctor --json` | 同左 | 退出码、`schema=3`、零配置写入 |
| 3 | `codex-app`（Mock Sparkle） | `arm64`：新装 `26.1.0`（含顶层 `ChatGPT.app` 规范化落盘 `~/Applications/Codex.app`）→ 幂等跳过 → 原子升级 `26.2.0` → 拒收 `bad_bundle_id` / **`com.openai.chat` 负例隔离** / `zip_slip`（含恶意 `S_IFLNK`）/ `redirect_http` → 外部 `/Applications` 含只读子目录拒删拒改 → 3A 校验卸载 → 与 `codex-cli` 共用 `~/.codex` 配置与 `login --prepare-only`；`amd64`：验证隐藏 + 显式安装报 Apple Silicon `UserError` | 同左 + 可选 `--live-codex-app`（真实 OpenAI CDN 下载 → `codesign --verify --deep --strict` + Team ID 校验 → 完整卸载） | 落盘 `~/Applications/Codex.app`、`com.openai.chat` 零误伤、`.framework` 软链完好、零 `.old`/`.staging` 残留、`install_kind=macos-app`、装卸零碰 `~/.codex` |
| 4 | `install`（CLI） | 安装 `codex-cli`、`claude-cli`、`antigravity-cli` | 同左 | 便携 Node `.tar.gz` 生效、`config_fingerprint` 零变化 |
| 5 | `configure` & `verify` | 3 协议 + `codex-app` 离线原样写入；纯内存探活 `200`/`stream-only`/`402`/`429`/`bearer-only`/`agy 200` | 同左 + `401`/`403`/`500`/`http200-err` | 零联网写入、纯内存探活不写盘 |
| 6 | `login` | Codex OAuth 秒切回（`codex-cli` 与 `codex-app --prepare-only`） | 同左 | 保险箱快照完整、零密钥泄露 |
| 7 | `selfupdate` | 拒收非回环 HTTP、loopback 升级、反降级、SHA-256 篡改拒收、非回环重定向降级拒收 | 同左 | macOS Mach-O 原子替换且零残余 |
| 8 | `dirty-system` & `dirty-config` | 无尾换行 `~/.zshrc` + 自定义 `export` 保留；损坏 `settings.json`/`config.toml` 原地 `.corrupt` 抢救；含中文与空格路径（`测试 空间 (v1)`） | 同左 + 外部路径遮蔽告警验证 | 自定义 `.zshrc` 不吞行、无 `backup-agent-onboard` 目录 |
| 9 | `macos-pty` | Python `pty` 拉起无参交互主菜单，验证 `arm64` 显示 4 个一等公民（`amd64` 显示 3 个），按 `0` 干净退出 | 同左 | 退出码 0、零配置写入 |
| 10 | `mirror-node` & `mirror-npm` | `fault-proxy` 单源隔离 1 轮（4 Node 源 + 3 npm 源） | 单源隔离 **4 轮** | 生成各镜像 P50/P95 评分表 |
| 11 | `network-proxy` & `network-flaky` | 死代理快失败 + 弱网断流续传（`500ms / 400kbps / drop 512KB`） | 同左 + 407 代理认证与零代理密码泄露 | 断点续传成功、无代理凭证泄露 |
| 12 | `soak` | **2 轮**循环（`codex-app` mock + `codex-cli` + `claude-cli` 安装/卸载 + `node` 卸载） | **8 轮**循环 | 磁盘与 `npm-cache` 归零稳定 |
| 13 | `uninstall`（self） | 独立副本自卸载 + 同目录兄弟文件保留 | 同左 | 仅删除本体、配置与兄弟文件完好 |
| 14 | `security` & `host-hygiene` | `bench-helper scan-secrets` 全量日志脱敏扫描 + 宿主机零变更指纹终检 | 同左 | 0 密钥泄露、0 宿主变更 |

---

## 6. 推荐实施顺序与验收门禁

遵循 [HANDOFF.md](../HANDOFF.md)「每轮一个可独立验证和回退的单元」纪律：

1. **步骤 0（Gate 0，约 1 分钟）**：由作者在 macOS 上跑一遍第 2 节的只读 `curl` / `plutil` / `codesign` 探针，把真实输出回传确认顶层 `.app` 名、`CFBundleIdentifier`、`TeamIdentifier`、`appcast.xml` 字段与 `CFBundleExecutable`。
2. **步骤 1（Commit 1：目标一独立提交 + 跨平台全量单测）**：按第 4.3 节最小修改清单落地 macOS `codex-app` 一等公民支持（不含压测脚本变更）；本地通过全部仓库门禁：
   - `gofmt -l .`（建议同时检查 Go 1.23 格式兼容性）
   - `go vet ./...`
   - `go test -count=1 ./...`（含 `TestArchitectureImportBoundaries`、`TestEngineAntiBloatRatchets` 与 `com.openai.chat` 负例测试）
   - `GOOS=darwin GOARCH=arm64 go build ./...` 与 `GOOS=darwin GOARCH=amd64 go build ./...`
   - `powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1 -CheckStaticOnly`
3. **步骤 2（Commit 2：目标二独立提交）**：独立提交 `scripts/bench/helper/main.go` 扩展、`scripts/bench/run-bench-macos.sh` 与 `4-macOS压测-macos.command`，通过 `go test` / 交叉编译与脚本静态语法校验。
4. **步骤 3（macOS 真机验收）**：作者在 Mac 上先跑 `bash scripts/bench/run-bench-macos.sh --profile smoke`，确认 0 FAIL 且宿主零变更后，再跑 `bash scripts/bench/run-bench-macos.sh --profile full --live-codex-app`，审阅生成的 `report.md` 闭环验收。

### 回退策略
- 本方案**不修改 `state.json` Schema 版本号**（仍为 v3）、**不修改用户配置文件格式**、**不新增第三方依赖**、**不改动 Windows GUI/MSStore 既有路径**；任何阶段如需回退，直接 `git revert` 对应提交即可无损还原。

---

## 7. 真机实测验收记录（2026-12-18 ～ 2026-12-19）

### 7.1 真实 Apple Silicon Mac（M6 / 16 GB / macOS 27.2.1 `arm64` / 无 VPN）
- **第一轮（`cccda0b`，`smoke --skip-build`）**：`59/69 PASS`、`0` 密钥泄露、`0` 宿主变更；暴露 1 项真实产品细节（安装自检 `codex --version` 由 OpenAI 二进制在 `~/.codex/tmp/arg0-macos` 下创建 `.lock` 与指向 `npm.staging` 的悬空软链）及 2 项压测脚本问题（`config_fingerprint` 空目录多拼换行符误报 6 例、`flaky` 400 KB/s 下 ~206 MB 组合包超出 240s）。
- **修复后第二轮（`cd0297a`，`smoke --skip-build`）**：`66/69 PASS (95.65%)`、**`0` 配置越权、`0` 密钥泄露、`0` 宿主变更**；`codex-app` 15/15、`selfupdate` 5/5、`configure`/`verify`/`login` 13/13、`dirty-config`/`dirty-system` 7/7、`macos-pty` 1/1、4 个 Node 镜像 4/4（`npmmirror` 25.5s / 腾讯 25.7s / 清华 25.1s / `nodejs.org` 87.3s）、`soak` 2/2（`npm-cache = 0.00 MB`）全部通过；单独隔离复测确认 `install --target codex-cli` 后 `$HOME/.codex` 彻底不创建（`No such file or directory`）。剩余 3 例超时均为无 VPN 客观网络限速（`antigravity-cli` 14 KB/s、`registry.npmjs.org` 单源，及 `flaky` 400 KB/s 预算，已统一对齐至 `600 KB/s` + `600s`）。
- **人工真机体验（隔离 `HOME`）**：无 VPN 线上执行 `scripts/install.sh --no-launch` 成功拉取并校验 `v0.2.24`（`darwin/arm64`）；交互主菜单完整渲染 4 个一等公民；实时查新、交互安装与单项卸载（卸载 `Codex CLI` 保留 `Node.js v26.15.1`）以及 `gui` 跨平台拦截提示全部通过；退机前已清理全部临时目录并复核 `HOST_CLEAN`。

### 7.2 Windows 11 沙盒全量基线（`smoke` + `full`）
- **`smoke`（`run-20261218-211413-smoke`）**：`109/112 PASS (97.32%)`、`2` 预期 `WARN`（沙盒无 Appx 服务的 `codex-app` + 模拟杀毒锁目录）、`1` `FAIL`（`f3a-flaky`）、`0` 密钥泄露、`0` 配置越权。
- **`full`（`run-20261218-215834-full`）**：`173/176 PASS (98.30%)`、73/73 全镜像源 100% 通过、8/8 长稳循环（每轮 `disk_delta_mb = 0.006`、`npm_cache_mb = 0`、PATH 无漂移）、`0` 密钥泄露、`0` 配置越权；唯一 `FAIL` 为 `f3a-flaky` 因 `@openai/codex` 包体增至 ~170 MB 撞到 `npm.go` 原 5 分钟单源超时，已在 `cd0297a` 将单源超时放宽至 `10m` 并对齐弱网压测预算。

### 7.3 仍保留未测项
- 海外网络下 macOS `bash scripts/bench/run-bench-macos.sh --profile full --live-codex-app`（真实 712 MB OpenAI CDN 下载 + Apple 公证 `codesign` 验签）。
- Intel Mac（`darwin/amd64`）实机隐藏与前置拦截复核（单测与交叉构建已覆盖）。
