# agent-onboard 工程交接

**2026-12-19：主路线图第一至第九阶段（1A～9D）、macOS `codex-app` 一等公民化及 Windows 沙盒 / 真实 Apple Silicon Mac（M6, macOS 27.2.1）无 VPN 全量压测已全部工程收口并准备发布 `v0.2.25`。** 剩余可选评估与真机人工尾项见下方清单。

新会话可以直接从这句话开始：

> 阅读 `HANDOFF.md` 与 `docs/engineering-roadmap.md`，核对 `git status` 和提交状态，对照下方剩余尾项（第二阶段挂账评估项、真机人工交互验收或下一次正式版发布准备）与作者确认下一步。不在宿主机运行真实卸载或完整版 `scripts/test-delivery.ps1`（静态检查 `-CheckStaticOnly` 可在宿主机安全运行）。

## 开机或换电脑后，先确认拿到了哪一版

在仓库根目录执行以下只读检查。不要假定另一台电脑的本地分支或测试环境已同步。

```sh
git status -sb
git log -8 --oneline --decorate
git log -1 --oneline -- HANDOFF.md docs/engineering-roadmap.md
git merge-base --is-ancestor 3399428 HEAD
git log -1 --oneline -- internal/engine/flow_uninstall.go
git diff --stat HEAD
```

`merge-base` 退出码为 0 只说明包含 3C，不代表当前源码正好是验收基线。验收前核对 `git rev-parse HEAD` 和 `git status --porcelain`；缺少该提交时先同步，不能用 `12442f2`（仅有计划）替代，也不要重置开发工作区。

| 提交 | 已做的工作 |
| --- | --- |
| `7074ecd`、`3d5281c`、`3f43d6e` | 第一阶段 A～C：分离概览与体检、处理查新乱序、拆开本体检查和下载。真实 Windows 界面仍待测。 |
| `0eabfb3` | 2A：区分按需补缺与主动升级，复用合格 Node.js，移除 CLI 全局升级。 |
| `1529413` | 2B-1：不以另装第二份 Node.js 代替更新外部原件。 |
| `28987f1` | 2B-2 和 2B-3 同一次提交：组合操作传显式清单，外部 npm 助手有单独的「另装并切换」入口。 |
| `e0b37bf`、`1015989` | 2B 收尾（`v0.2.16`）：拦截外部非 npm 接管与单项副本漂移，记录 Windows 10 VM 复验及交付脚本 10/10。 |
| `436150d` | 3A（精简后净增约 90 行生产代码）：移除无快照外部盲探，GUI `inventory_id`、CLI 菜单与确认提示、`setup` 锁内复核绑定同一卸载副本。 |
| `d0e34e1` | 3B（精简后净增 115 行生产代码）：本体独立自卸载（含已装 `bin` 与外部独立单文件 EXE），脱离全量清理与配置还原，解除有组件在机拦截。 |
| `3399428` | 3C：退役 `--all`/`--force` 批量清理与连带配置还原，测试清场改由隔离目录或快照负责。 |
| `40ca307` | 4A：Codex / Claude npm 助手包名、命令、托管目录与 `catalog` 共用编译期常量。 |
| `d69b9c1` | 4B 前半：安装预检收窄到显式目标并跳过配置目录可写检查与 `Doctor` 侧配置快照读取。 |
| `f2bf394` | 启动修复：Windows `CREATE_NEW_CONSOLE` 改直调 `CreateProcess` 避免绑定 NUL stdin 导致新终端 EOF 闪退。 |
| `d1ea9b3` | 1～3 阶段审计修补（独立子代理复审通过）：CLI 升级菜单过滤外部非 npm 组件、GUI 本体下载超时拆为 5 分钟且只读目录不亮假下载按钮、修复 `updates_only` 切片浅拷贝污染、托管 Node 已最新短路跳过与接管路径/版本规范化。 |
| `8be0c64` | 4B/4C 收尾（独立子代理复审通过）：`RuntimeDeps.SkipConfigRead` 消除预检配置读取、合并单一 `PreflightFn`、移除重复 `state.Save`、统一 `StateSaveAfterInstallErr` 诚实报错、保持外部 Store 原归属不变。 |
| `730edd6` | 第五阶段（5A～5C，独立子代理复审通过）：保存/检测严格隔离回归、还原保险箱失败诚实上报、GUI 无配置平等认证入口、启动消除隐性配置读取与 Antigravity 运行环境注入隔离。 |
| `a8d5bc0` | 第六阶段（6A～6C，独立子代理复审 + Windows 11 沙盒 9/9 真机实测）：工作区定位下沉 `fsutil`、彻底退役诊断 ZIP、模型审计全鉴权/额度失败短路（8→5 请求）。 |
| `5edb87d` | 第七阶段（7A～7C + Go 1.23 `gofmt` 修复，`v0.2.18` 正式发布、三平台 CI 全绿）：Windows 平台调用复用 `x/sys` 保留回退、`path_rc.go` 与 `install.sh` 防吞行状态机与原子写回、Linux 交互前台启动与信号/GUI 隔离、消除 `install` 对 `selfupdate` 版本转发并固化不可合并反例。 |
| `363d2d4`、`5d6252a`、`3a40fa6` | 第八阶段（8A～8C）：宿主机 + Windows 11 沙盒多轮全功能基线，五波次根治 13 项实测缺陷（`GUI_WORKER` 弹窗挂死、`probeAllComponentsOnce` 并发探测提速 ~2x、`npm-cache` 344.9 MiB→0 MiB 清理、Claude Node `>=22` 门槛统一、死代理 `update --check` 6s→37ms、S6 权限封装、429 限流与 Antigravity 下载错误硬化）。 |
| `15fba59`、`0ff3261`、`e6c2519` + 9D | 第九阶段（9A～9D）：清理 `server_test.go` 脆弱 JS 源码表达式断言并验证无宿主 `npm` 独立单测；CI 补齐 6 平台交叉 `vet`/`build` 并去除三 runner 重复轮次；发布流程与 R2/Worker 收敛为正式版单渠道并补齐 R2 防降级；全面对齐中英文文档、帮助文案与历史审计归档头标。 |
| `2644bf1`、`d7fa683`、`cd0297a`（`v0.2.24`→`v0.2.25`） | macOS Apple Silicon `codex-app` 一等公民化 + 零污染 macOS 压测套件；完成 Windows 11 沙盒 `smoke`（109/112 PASS，0 泄漏/0 越权）与 `full`（173/176 PASS，73/73 镜像源全绿、8/8 长稳 `npm-cache=0`），以及真实 M6 macOS 27.2.1 无 VPN 两轮实测（59/69→修复后 66/69 PASS，0 越权/0 泄漏，`codex-app` 15/15 全绿、`install.sh`/交互菜单/单项卸载真机通过）；根治 `codex --version` 探测创建 `~/.codex/tmp/arg0-macos` 悬空软链并放宽 `npm.go` 单源超时至 10m。 |

## 剩余可选尾项与真机验收清单

主路线图 1～9 阶段已完成，后续按需从以下两类挑拣推进：

1. **前期刻意挂账的 4 项独立评估（[第二阶段后续](docs/engineering-roadmap.md#第二阶段后续)）**：
   - 多版本并存时的 `npm` 实际命令定位核对；
   - 升级已有 Node.js 跨大版本时的界面内轻量提示（不加额外确认弹窗）；
   - 区分「安装依赖」与「运行依赖」（避免原生独立二进制如 `claude` 因 npm 安装门槛被误拦启动）；
   - 各软件安装渠道长期对照（Node / Git / PowerShell / WT / Codex App 及三款助手的官方原生、便携、Store 路线评估）。
2. **真机与远端发布尾项**：
   - **推送远端验证 CI**：推送 `main` 后确认 GitHub Actions 三平台 CI（含新增 6 平台交叉检查、JS/Shell 语法检查及 PS 5.1/7+ 完整交付测试）全绿；
   - **Windows 真实 WebView2 人工点击与非沙盒 Appx 闭环**：在干净可回滚 Windows VM 里用鼠标完整跑通「一键安装（含真实 `Add-AppxPackage` 安装 `codex-app`）→ 配置 API Key / 官方登录 → 检测 → 启动助手对话「你好」→ 单独卸载 → 副本漂移拦截与 UAC 取消弹窗」；
   - **海外网络 / Linux 真机补测**：在可访问 OpenAI CDN 的 macOS 环境补跑 `bash scripts/bench/run-bench-macos.sh --profile full --live-codex-app`（验证真实 712 MB 下载与 Apple 公证 `codesign`），并在真实 Linux 终端验证第 7 阶段前台启动实时按键体验（`Ctrl-C` / `SIGTERM`）。

**换机防坑提醒**：CI 按 [go.mod](go.mod) 使用 Go 1.23，若新电脑安装了更高版本 Go（如 Go 1.26/1.27），提交前建议同时用 `GOTOOLCHAIN=go1.23.6` 核对 `gofmt -l .`，避免高/低版本 `gofmt` 缩进差异导致 CI 失败。

**Git 带走的是源码、测试和文档。** 上一台电脑的 Hyper-V 虚拟机、ISO、建机脚本、虚拟硬盘和本地构建产物不在仓库内。不要依赖旧机器的盘符、权限、聊天附件或临时脚本，也不要复制真实用户配置和凭据。若从离线 Git 包克隆，先核对 `origin` 是否仍指向本地文件。

**复测前注意**：Go 最低版本看 [go.mod](go.mod)。当前接管模拟测试自带临时 npm 替身，无需给宿主机安装 Node.js。Windows VM 交付脚本第 10 项需要可用的 awk、Python 或 jq，2B 使用临时 jq。`scripts/vm-e2e.ps1` 面向仓库 `.vm` 的 Docker/WSL 测试机，测试会用 `clean-base` 覆盖来宾磁盘；不适用于已有工作数据的机器，也不会自动还原 Hyper-V 检查点。

## 先理解约束，再选一个小任务

1. 读 [AGENTS.md](AGENTS.md)、[架构边界](.agents/rules/architecture-decoupling.md)、[宿主保护与清场](.agents/rules/testing-hygiene.md)、[减法规则](.agents/rules/anti-bloat.md)。不放宽安全边界，不新增 Engine 字段，不在 `internal/engine` 新建测试文件。
2. 读[产品共识](docs/product-decisions.md)和完整[路线图](docs/engineering-roadmap.md)。五轮产品讨论及主路线图第一至第九阶段（1A～9D）均已收口，当前按上方剩余尾项清单推进。共识描述目标，代码和测试说明现状；[旧架构提案](docs/architecture.md)已暂停。
3. 按顺序核对[第一阶段实测](docs/audit/2026-12-13-inspection-notes.md)、[软件包生命周期审计](docs/audit/2026-12-13-package-lifecycle.md)、[首轮工程审计](docs/audit/2026-12-13-product-engineering-review.md)。保留历史证据，不把旧建议当成新的实施授权。
4. 对照路线图的 [3A](docs/engineering-roadmap.md#3a-实施与验证记录)、[3B](docs/engineering-roadmap.md#3b-实施与验证记录)、[3C](docs/engineering-roadmap.md#3c-实施与验证记录) 核对验收边界，重点看副本切换、延迟自删、程序与用户数据保留及交付脚本。

## 当前已拍板的关键工程约定（开机直接沿用，无需重议）

1. **极简反膨胀纪律（最高优先级）**：作者明确要求“项目要干干净净、极简”。每次写完实现提交前必须做一次减法自审，拒绝包装接口、伪通用辅助函数、防御性深拷贝和重复样板代码；`engine.Engine` 字段数（上限 43/39）与 `internal/engine/*_test.go` 文件数（上限 18）严格受 `internal/arch_boundary_test.go` AST 棘轮冻结（只能在现有测试文件内原地修改，新单测下沉到对应子包）。
2. **3B 已定型的独立单文件卸载语义（方案 A）**：卸载 `self` 时，同时清理 `<AppHome>/bin/agent-onboard[.exe]`（及暂存残留、本体独占 `PATH`）与当前运行的外部独立单文件 `agent-onboard*.exe`（排除 `*.test` / `*.test.exe` 测试运行器），但目录只允许非递归 `os.Remove`（非空自动保留），绝不误删 `Downloads` 或 `bin` 下的同目录其他文件，绝不触碰 `agents/*`、`runtimes/*`、`profiles/*`、用户配置文件、`.bak` 备份与组件 `PATH`，绝不触发配置还原。
3. **VM 节奏与宿主机红线**：**严禁在宿主机运行真实卸载命令或完整版 `scripts/test-delivery.ps1`**（`scripts/test-delivery.ps1 -CheckStaticOnly` 仅做静态检查，宿主机安全；完整交付套件交由 CI Windows runner 或可丢弃沙盒/VM 执行）；所有本地 `go test` 必须在隔离的临时 `USERPROFILE` / `HOME` / `LOCALAPPDATA` / `APPDATA` 下运行并在 `finally` 中清零。
4. **第二阶段后续评估项保留不丢**：`npm` 实际命令定位、Node 跨大版本影响提示、安装预检范围收窄评估、各安装渠道长期对照，以及 2B 未测的人工 WebView/TTY 成功安装与 macOS/Linux 实机项，均在 [第二阶段后续](docs/engineering-roadmap.md#第二阶段后续) 独立挂账，不混入 3C。

## 当前与后续阶段怎么接

每完成一个单元仍须暂停汇报，经作者确认后再提交、推送或切换下一阶段。**五轮讨论是决策记录，九个阶段才是工程顺序。**

| 阶段 | 获得授权后，先回答这个问题 |
| --- | --- |
| [3 · 卸载与生命周期](docs/engineering-roadmap.md#3-卸载与生命周期) | 用户确认的是 A，执行前同版本的 B 成了默认副本，能否保证不误删？ |
| [4 · 核心架构与职责](docs/engineering-roadmap.md#4-核心架构与职责收敛) | 同一条助手信息现在由几处维护？哪些差异确实属于适配器？ |
| [5 · 配置、登录与启动](docs/engineering-roadmap.md#5-配置登录与启动) | 断网保存、主动检测、登录失败和普通启动各自碰了哪些文件、发了哪些请求？ |
| [6 · 功能减法与网络](docs/engineering-roadmap.md#6-功能减法与网络行为) | 退出诊断 ZIP 后，新手的默认工作区还能正确定位吗？ |
| [7 · 跨平台与底层实现](docs/engineering-roadmap.md#7-跨平台与底层实现) | 复用已有实现后，旧系统回退、校验和用户自定义内容是否都保得住？ |
| [8 · 产品体验与性能](docs/engineering-roadmap.md#8-产品体验与性能) | 新手实际卡在哪一步？同一台机器上能否量出改进？ |
| [9 · 测试、交付与维护](docs/engineering-roadmap.md#9-测试交付与开源维护) | 哪些发布组合缺少验证？非正式标签还能否触发公开分发？ |

各阶段的证据、首个反例、验收和回退见表内链接。接手时只展开当前单元；没有证据证明值得改的地方，可以记录理由并保留现状。

## 哪些决定不用重新讨论

**小工具的体量，工业级的可靠性，消费级的易用性，优秀开源项目的代码品质。** 让不熟悉命令行的人自己打开助手，输入「你好」，收到真实回复。Onboard 按需使用，用户装完后几个月不用再打开它，也算成功。不要替用户发消息或要求登录才能启动。

- 软件包管理是核心能力，规模约十个程序。保留单项管理；不做通用商店、常驻服务或强制向导。下载源、有限回退等技术细节由程序处理。
- 默认补齐必要依赖，显式取消就不补回。推荐项精选且默认不选。安装工具和启动依赖分开；用户补齐后主动重试，不自动续跑。
- 一键更新只针对当前助手和必要依赖。单项操作不连带升级。外部原件、当前生效副本、托管副本要分清，不能把另装切换说成原地升级。
- 卸载一次只处理用户明确确认的目标，不顺带删依赖、不恢复配置、不删除账号档案。测试环境由临时目录或快照清场。绝不在宿主机真实用户环境试跑卸载或 `scripts/test-delivery.ps1`。
- 安装、配置、检测、启动保持独立。官方账号与 API Key 平等展示；中英文正式维护，不做遥测，赞助不影响选择。只发正式版、移除诊断 ZIP 等决定按各自阶段落地。

## 如何推进和汇报

先看产品约束、目录和模块职责，再追到具体入口、执行和状态回读。保留已验证的设计。重大取舍对照官方一手资料、优秀开源实现、Git 历史、实测和反例，说明兼容风险与回退成本。性能改动先测量。减法看用户少等多久、少承担哪些风险，不看删了几行。

每轮只处理一个可独立验证和回退的问题。先用失败用例证明偏差，明确要保留的行为，再做最小修改。执行针对性回归和仓库门禁，复核最终差异。把结果、未测项、风险和下一步写回路线图，不为每轮新增报告。

用通俗中文沟通，耗时操作给出真实进度。授权范围内独立完成技术判断；改变产品行为、重大兼容性或架构取舍、新增依赖、迁移数据或配置须先确认。完成一个单元后暂停汇报，未经明确指令不提交、不推送、不跨阶段。旧机器的权限和操作授权不自动延续到新机器。
