# agent-onboard 工程路线图与决策记录

2026-12-16 · 五轮决策基线 `bab910c`。第一至第七阶段已全部实施并于 `5edb87d` 正式发布 `v0.2.18`（三平台 CI 全绿、Windows 11 沙盒 9/9 自动化闭环通过）；当前剩余第八、第九阶段、[第二阶段后续](#第二阶段后续)四项独立评估，以及真机人工交互验收尾项（总清单见 [HANDOFF.md](../HANDOFF.md#本次迭代剩余未完成清单截至-v0218--5edb87d)）。阶段编号沿用[宏观审计](audit/2026-12-13-package-lifecycle.md)，[旧架构提案](architecture.md)中的 A～E 已暂停。

**目标：小工具的体量，工业级的可靠性，消费级的易用性，优秀开源项目的代码品质。**

用一个真实场景检验整条路线：不熟悉命令行的新手能自己打开助手，说一句「你好」，收到第一句真实回复。软件包管理是帮助他走到这里的手段，不是要求他先学习的知识。按约十个程序的规模做专用管理，不做通用软件商店。衡量减法看少了哪些多余操作、重复判断、等待、维护成本和恢复风险，不看删了多少行。保护用户数据的必要复杂度不能转嫁给用户。

## 如何接手

1. 按[根目录交接稿](../HANDOFF.md)先核对工作区、提交和远端，保留本地改动。读[仓库规则](../AGENTS.md)、[产品共识](product-decisions.md)、本页和[第一阶段续接卡](audit/2026-12-13-inspection-notes.md)。产品共识回答「要做成什么」，本页回答「怎么走」，历史审计保留当时的证据，不覆盖后续决定。
2. 五轮讨论均已完成，不等于九个工程阶段已实施。第二、三阶段是既定主线；第四至第九阶段按[首轮工程审计](audit/2026-12-13-product-engineering-review.md)归组，具体改法仍须取证。验证和文档更新贯穿各阶段。
3. 作者在 `3399428` 独立进行[第三阶段 Windows VM 集中验收](#第三阶段-windows-vm-集中验收待执行)，开发线已获准并行推进 [4A](#4a-npm-助手安装信息)。验收结果单独记录；如有缺陷，优先修复并在开发线回归。

**不要把源码当成已发布版本。** 老版本（`v0.2.17` 及以前）仍含旧卸载或诊断 ZIP 入口；自 `v0.2.18`（`5edb87d`）起诊断 ZIP 与批量卸载已退役，公开预发布渠道收窄留待第九阶段 9C 收口。真实界面与交付脚本验证仍不得在宿主机代替。

## 一、从产品行为到代码结构

先确定用户选择和生命周期，再划清各模块的责任，最后决定是否需要改目录。保留现有 Go 骨架，不预设重构。每个阶段按下列顺序推进：

1. 用具体场景说明用户想完成什么，以及哪些东西绝不能改。
2. 从入口追到执行和状态保存，核对源码、历史、测试和复现数据。区分已证实的问题、推测和缺少证据的风险。
3. 对照一手官方文档、可比开源实现及现有依赖，比较收益、兼容性、失败代价和回退办法。
4. 有产品取舍再讨论；技术细节由工程侧判断，不把下载渠道、运行时和权限问题甩给新手。
5. 每次验证一个判断。先固定行为，再最小改动，独立验证、回退和提交。记录结果、未测平台、仍在使用的旧路径。

**合并操作的门槛**：默认拆开有独立结果的用户动作。即使能少点一次，也要算上维护上次意图、处理取消和失败、跨入口保持一致的成本。只有确实带来明显体验收益才合并。优先把用户不需要理解的技术步骤放在同一动作内部，不新增跨动作工作流。

## 二、九个阶段

### 1. 本机概览、查新与体检｜已实施，待真实交付验证

普通查看和保存不应为完整体检等待网络。A `7074ecd` 分离本机概览和主动体检，B `3d5281c` 复用组件清单并处理查新乱序，C `3f43d6e` 分开本体检查、下载和重启，组件操作后先回读再异步查新。模拟启动组件探测从 24 次降至 8 次，不代表真机启动时间缩短相同比例。

保留体检、网络指示、镜像和代理。Windows 交付脚本涉及宿主注册表 PATH，应在干净、可恢复的隔离环境运行，并补真实 WebView 冒烟测试。见[验证记录](audit/2026-12-13-inspection-notes.md#7-c-实施与验证2026-12-14)。

### 2. 安装与更新｜2A、2B-1 至 2B-3 已实施，待交付验证

同一操作在 GUI、CLI 和不同安装来源下应尊重同一份选择。现有审计复现过相同且合格的 Node.js 因来源不同被区别升级。先用同版本不同来源、用户取消依赖、同名多副本、仅本体有更新四类样例验证，再改公共判断。`setup` 决定本次范围，`install` 执行渠道动作，`state` 记录事实；不新建通用依赖求解器。

**2A · 2026-12-14**：[安装选择](../internal/setup/components.go#L33)不再把「按需补齐」等同于「升级兼容版本」。[模拟回归](../internal/engine/flow_components_test.go#L120)中，要求 Node.js ≥20、已有 20.18.0 时，普通安装的托管版下载次数由 1 降到 0，外部版仍为 0；两者均不查 Node 版本目录。当前助手一键更新仍能升级已确认有新版的托管 Node，查新失败则提示并继续复用，不拿内置版本代替远端结果。[CLI 升级菜单](../internal/cli/menu.go#L318)只更新选中项，移除全局入口和批量执行；[菜单回归](../internal/cli/menu_test.go#L458)覆盖旧快捷键、数字选择、本体独立更新和缺少 Node 的单项操作。

**验证与余项**：格式、`go vet ./...`、隔离 `go test -count=1 -timeout=120s ./...` 通过。CLI 交付验证尚需在干净 Windows VM 运行。普通安装仍按需补必需依赖，GUI 组合请求仍只传助手 ID；新勾选列表、外部旧 Node 可能另装副本、外部助手另装前确认均未在 2A 解决。下一步不能直接把勾选列表交给会自动补依赖的安装入口。

**2B-1 · 2026-12-14｜不拿第二份 Node.js 代替更新原件。** `2d5e178` 保留了外部原件，`0eabfb3` 保护了兼容版本，但[便携安装器](../internal/install/node.go)只替换固定托管目录，无法更新外部原件。对照 [npm 官方安装说明](https://docs.npmjs.com/downloading-and-installing-node-js-and-npm/)及 [WinGet 升级源码](https://github.com/microsoft/winget-cli/blob/master/src/AppInstallerCLICore/Commands/UpgradeCommand.cpp)中先匹配已装包、再选更新方式的做法，本步不猜原安装渠道，也不引入新的包管理器。

- [执行边界](../internal/setup/install.go)：单项 Node、安装助手、托管 CLI 热更新共用判断。已装时必须是托管副本且位置与目标程序路径一致；有预检时还要核对前后是否指向同一份。不能原地更新则提示使用原安装方式，停止该项。保留缺失时安装、合格时复用、托管原件更新。GUI 详情与 CLI 升级菜单仍显示外部新版，不提供会另装的操作。
- [模拟助手安装](../internal/engine/flow_components_test.go)：外部 `16.20.2` 低于目录下限，`18.19.0` 满足目录但不满足 npm `>=20`，改前各下载 1 次，改后均为 0，npm 安装 0 次。[直接命令](../internal/engine/install_update_test.go)也从另装并改写模拟 PATH 变为不改。[副本反例](../internal/setup/install_test.go)覆盖位置缺失、托管目录内另一程序、热更新、前后同版本不同路径。保留托管版本升级、查新失败复用、推荐项不联动的回归。
- **验证**：`gofmt -l .` 无输出，`git diff --check`、`go vet ./...` 和隔离 `go test -count=1 -timeout=120s ./...` 通过。随附 JS 运行时模拟中英文组件详情 12 例、就绪文案 8 例通过。未在真实系统安装或升级，未验 macOS/Linux 真机。`scripts/test-delivery.ps1` 读取宿主注册表 PATH，须在干净可回滚的 Windows VM 补跑，并验证真实 WebView，未通过前不作发布验收。
- **范围**：仅保护执行时识别到的 Node.js，不保证发现所有磁盘副本。界面展示到点击之间的副本绑定、npm 实际命令选择、外部助手另装并切换仍待验证。GUI 组合入口仍传 `target_id`，CLI 默认安装仍补依赖；后续显式清单不能落回 `RunInstallComponents` 的自动补缺策略。回退仅撤销本单元代码、测试和文案，无状态迁移；回退会恢复上述另装风险。

**2B-2 · 2026-12-14｜组合操作只执行勾选项。** 在 `1529413` 上，[只传 Codex CLI 的回归](../internal/setup/install_test.go)仍请求了未选 Node 的 `/index.json`。对照 [WinGet 升级参数](https://learn.microsoft.com/windows/package-manager/winget/upgrade)与[多包处理源码](https://github.com/microsoft/winget-cli/blob/master/src/AppInstallerCLICore/Commands/UpgradeCommand.cpp)，明确区分「选了哪些包」与「是否自动处理依赖」。不引入通用依赖求解器。

- [界面](../internal/gui/assets/app.js)只为当前主程序和必需依赖中缺失或确认可更新的项提供勾选。保留每个助手在当前窗口内取消的选择；全部取消不发送请求。按钮按选择显示安装、补缺、更新或混合操作，结果按组件展示。推荐项仍单独管理。
- [组合请求](../internal/gui/server.go)传 `target_id`、`component_ids`、`inventory_id`。先核对候选、版本、位置或包标识，拒绝空、重复、混用、越界及已失效的清单，再按依赖在前的顺序一次执行。旧的仅传助手 ID 的内部请求不再有效。[执行层](../internal/setup/components.go)不补回未选 Node，也不借复用调整它的用户 PATH；预检发现外部 npm 助手有新版时不另装切换。CLI 默认安装仍按需补缺，单项更新不联动。
- **验证**：[GUI 模拟请求](../internal/gui/server_test.go)覆盖只选任一项、越界、同版本换路径、查新失败和依赖失败后仍返回主程序结果；[模拟安装](../internal/engine/flow_components_test.go)验证两项各执行一次、未选 Node 不下载也不提升 PATH、外部 npm 助手不自动切换。双语脚本模拟覆盖取消后重绘、取消全部、实际请求、混合结果和按钮状态。`gofmt -l .`、`git diff --check`、`go vet ./...`、隔离 `go test -count=1 -timeout=120s ./...` 通过。
- **边界**：请求前复核不能排除执行期间的外部改动。npm 实际命令选择、Node 跨大版本影响提示、预检范围仍待处理。未做真实 WebView、macOS/Linux 实机或 Windows 交付验证；`scripts/test-delivery.ps1` 仍限干净可恢复的 Windows VM。无新依赖或状态迁移，回退须同时撤销界面与内部请求协议。

**2B-3 · 2026-12-15｜为外部 npm 助手增加显式接管入口。** 与 2B-2 合并提交于 `28987f1`。2B-2 的组合清单已经拒绝外部助手，但 GUI 单项和 CLI 更新菜单仍可能进入“保留原版、另装托管版、改变默认入口”的旧路径。产品共识允许这条路径，但要求它是用户明确选择的例外，且 Node.js 不适用另装兜底。

- [执行策略](../internal/setup/components.go)：普通单项、默认安装、组合安装和 GUI 一键操作均阻止外部 npm 助手自动切换，并继续允许兼容 Node.js 复用。新增独立的 `RunInstallExternalTakeover`，只接受 npm 助手；Node.js、Store 应用、Antigravity 和其他运行组件不能借此另装。
- [GUI](../internal/gui/server.go)：单项详情新增「另装并切换」，请求显式携带 `allow_takeover`；组合请求仍不能开启该选项。服务端不把普通 `component_id` 请求升级为接管动作。按钮适用范围与后端是否一致，见下方待验项。
- [CLI](../internal/cli/menu.go)：交互式更新菜单识别外部 npm 助手并要求确认；非交互调用不自动接管，返回原有可执行错误。Node.js 仍只提示通过原安装方式更新。
- **验证**：[执行回归](../internal/engine/flow_components_test.go)覆盖普通更新停止、显式接管成功、外部原件保留和 Node 镜像不被触碰；CLI 菜单回归覆盖非交互拒绝接管与 Store 应用不误触发。`gofmt -l .` 无输出，`git diff --check`、`go vet ./...`、隔离 `go test -count=1 -timeout=120s ./...` 通过。2B-3 前端只核对过语法和关键文案，不能沿用 2B-2 勾选模拟证明接管按钮行为。
- **边界**：明确接管仍使用现有 npm 前缀和 PATH 机制，不新增迁移或回滚系统；执行前后若外部文件被其他程序替换，只能依赖现有安装后探测。真实 WebView、macOS/Linux 实机和 Windows 交付仍未验证。

#### 2B 验收记录

**2026-12-15 暂停：阻塞在 Windows 安装前，不是产品测试失败。** 原机已创建 Hyper-V 二代测试机 `agent-onboard-test`，使用 Windows 11 企业版 LTSC 2024 简体中文评估镜像。UEFI 显示首个 `SCSI DVD (0,1)` 为 `The boot loader failed`，未进入安装界面。控制工具权限低于虚拟机连接窗口，手动操作也很卡，按要求暂停。引导失败原因未定，不能断言是错过按键或镜像损坏。没有可用的 `clean-base`，没有运行 Windows 交付脚本、真实 WebView 或 CLI 交互验收。

**恢复条件**：在新机器上优先复用经确认可还原的专用 Windows VM，不要求复刻旧机。原机希望实际占用尽量接近 20 GiB，64 GiB 是动态虚拟盘容量，不是实际占用；新建前另核对空间和授权。确认来宾可交互、可构建本次提交、能打开 WebView，记录系统版本及可用组件。安装测试工具后建立并试恢复 `clean-base`。仓库的 [vm-e2e.ps1](../scripts/vm-e2e.ps1) 使用 Docker、WSL 和 SSH，不会管理这台 Hyper-V VM。没有可回滚环境就保留阻塞状态，禁止在宿主机替跑。

**换机复测注意（Windows amd64，Go 1.27.4）**：临时用户目录、受限进程 PATH 下，`go test -count=1 -run '^TestRunInstallSingleComponentDecoupledAndExternalCLITakeover$' ./internal/engine` 对应的[接管用例](../internal/engine/flow_components_test.go#L311)在全仓运行中报「未找到可用的 npm 命令」。用例替换了执行器，但[安装器](../internal/install/npm.go)在调用执行器前仍查找 npm。仅在测试进程 PATH 前置含空 `npm.cmd` 的临时目录后，专项及全仓测试均通过，临时目录已清理。此结果只证明模拟路径；用例尚未自带该替身，也不证明真实 npm 的选择正确。

**先核查以下风险，尚未实机证实。** 每个用例只改变一个条件，记录操作前后原件路径和版本、实际命令解析到的副本、用户 PATH、托管目录及再次查新结果。

| 顺序 | 用例与代码线索 | 验收标准 |
| --- | --- | --- |
| 1 | 外部 npm 助手有新版，分别配缺失的 Node 和已安装但 PATH 靠后的托管 Node。[执行层](../internal/setup/install.go)的拒绝判断位于 Node 处理之后，先用替身记录写入次数。 | 普通更新、取消或非交互拒绝时，不得先安装或提升 Node、改变默认入口或新增副本。 |
| 2 | 对比[界面按钮](../internal/gui/assets/app.js)与[接管入口及独立安装器](../internal/setup/components.go)。GUI 排除 Store 和 Node，后端仅接受 npm；另查外部 Antigravity 的普通更新。 | Git、PowerShell、Node、Store、Antigravity 不误示 npm 接管动作，也不经其他路径静默另装切换。 |
| 3 | [单项请求](../internal/gui/server.go)不带组合清单的 `inventory_id`。确认前让外部副本同版本换路径、消失或变成托管版。 | 不把对旧副本的确认用于另一个对象；对象已变时停止并重新确认。 |
| 4 | 真实 WebView 与 [CLI 菜单](../internal/cli/menu.go)分别验证取消、确认、安装失败后手动重试；另测组合取消依赖、仅本体有新版和查新失败。 | 明确接管才另装，原件保留，新终端命中预期副本。失败不报成功、不自动续跑；未选项不补回，逐项结果与再次查新一致。 |

**交付与清场**：仅在来宾内从仓库根目录运行 `powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1`。脚本会读取当前用户注册表 PATH，不能只看脚本头部的隔离说明。另补第一阶段概览、查新和本体更新的真实界面冒烟。每轮无论成功或失败都在 `finally` 中恢复干净快照并核对基线。记录测试提交、环境、实际结果、未测项和恢复结果；失败或未测时不放行对应发布。

**2026-12-15 实机验收结果（`agent-onboard-win10` VM，验收未通过）**：

- **测试提交与环境**：基线 `000a750`（构建 `0.2.15-000a750`，windows/amd64）；来宾系统 `Windows 10 Enterprise LTSC 2021 Evaluation 21H2 Build 19044.1288 (amd64)`，PowerShell `5.1.19041.1237`，WebView2 `158.0.4370.61`，非管理员用户 `novice`（`IsAdmin=False`），测试前无 `go`/`node`/`npm`/`git`/`pwsh`/`codex`/`claude`，用户 PATH 仅含 `C:\Users\novice\AppData\Local\Microsoft\WindowsApps`。从 `clean-base` 快照恢复后在来宾内执行。
- **用例 1（不通过，实机复现缺陷）**：
  - **1A（缺失 Node）**：置外部旧版 `C:\Users\novice\ext-codex\codex.cmd`（`0.1.0`）并加入用户 PATH，本机无 Node.js，运行 `agent-onboard.exe install --target codex-cli`。程序虽以 `EXIT_CODE: 1` 拒绝外部接管，但拒绝前先输出了“另装托管版”误导日志，并实际下载安装了 39.3 MB 便携版 Node.js `v26.15.0` 至 `%LOCALAPPDATA%\agent-onboard\runtimes\node`，修改用户 PATH 并写入 `state.json`。
  - **1B（托管 Node 在 PATH 末尾）**：将托管 Node 目录置于用户 PATH 末尾后再运行 `install --target codex-cli`，拒绝前将托管 Node 提升到了用户 PATH 最前面（`UserPathPromoted: True`）。
  - **代码根因**：[install.go](../internal/setup/install.go#L397-L520) 中 `preventTakeover` 拒绝判断位于第 515 行，排在 Node 安装/升级（467–492 行）和托管 Node PATH 提升（495–510 行）之后，且第 405 行提前打印了接管提示。
- **用例 2（不通过，实机复现前后端不一致）**：前端 [app.js](../internal/gui/assets/app.js#L2130-L2197) 仅排除 `msstore` 和 `node`，会对外部 Git、PowerShell、Antigravity 误示「另装并切换」并发送 `allow_takeover: true`；实机对真实 `gui.Server` 发送 `POST /api/install`（`git`、`pwsh`，`allow_takeover: true`）均返回 `ok: false`（`该组件不支持另装并切换：只能对外部安装的 npm 助手使用此操作。`）。同时外部 Git / PowerShell / Antigravity 的普通更新分支也未阻止对外部原件的静默另装。
- **用例 3（不通过，实机复现对象变更未拦截）**：单项请求携带 `inventory_id` 被 [server.go](../internal/gui/server.go#L1122-L1126) 以 400（`安装参数无效`）拒绝；`/api/inspect` 看到外部副本 A（`ext-codex\codex.cmd` `0.1.0`）后，未重新 inspect 即替换为同版本外部副本 B（`ext-codex-b\codex.cmd` `0.1.0`）并更新 PATH，随后发送 `POST /api/install {component_id: "codex-cli", allow_takeover: true}`，后端未拦截对象变化而直接执行接管。
- **用例 4（部分通过）**：显式接管本身成功——外部原件 `ext-codex-b\codex.cmd` 保留，新终端 `Get-Command codex` 命中托管副本 `%LOCALAPPDATA%\agent-onboard\agents\codex-cli\npm\codex.cmd`（`codex-cli 0.177.4`），再次 `/api/inspect` 识别为 `managed=true, ver=0.177.4`；组合请求携带失效 `inventory_id=1` 被 400 拦截。
- **第一阶段冒烟（通过）**：真实 `agent-onboard.exe gui` 在 VM 内成功拉起原生 WebView2（`[WebView2] Environment created successfully`，6 个 `msedgewebview2` 进程存活）；`GET /api/inspect` 本地概览 1617ms 返回（`inventory_id=1`）；`GET /api/inspect?updates_only=1` 异步查新 1481ms 返回同一 `inventory_id`（检出 `codex-cli` `0.177.4` 可更新、`node` `26.15.0` 无更新）。
- **交付脚本（9/10 通过，1/10 环境缺工具）**：在 VM 仓库根目录运行 `powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1`（PS `5.1.19041.1237`，临时导入便携 Go `1.26.2`），`[1/10]`～`[9/10]` 全部通过（含 6 个脚本 AST/ASCII、StrictMode、ConstrainedLanguage、防降级/回退、R2 原子发布与重试、6 平台交叉构建及 PE/manifest 校验）；`[10/10]` 因干净 Windows 10 VM 未预装 `awk`/`python3`/`jq` 无法执行 `install.sh` 契约测试而以退出码 1 结束。
- **未测项**：真实 TTY 终端下 CLI 交互菜单手工取消/确认（SSH 非 TTY 下 `--cli` 按预期拒绝进入交互菜单）；真实 WebView 窗口内人工点击取消、安装失败后手动重试、组合取消依赖、仅本体有新版与查新失败；`scripts/test-delivery.ps1` 第 10 项（需含 `awk`/`python3`/`jq` 的环境）；macOS/Linux 实机。
- **清场与恢复**：验收结束后已执行 `scripts/vm-e2e.ps1 -Action restore` 恢复 `clean-base` 快照并核对来宾基线归零（`UserPath=C:\Users\novice\AppData\Local\Microsoft\WindowsApps`、`AppHome=False`、`AoTest=False`），宿主机 Git 工作区无修改。
- **下一步**：保持在第二阶段 2B，不放行发布、不进入第三阶段。按顺序独立修复并回归测试：1) 提前 `preventTakeover` 拒绝判断到 Node 处理与提示日志之前（并补齐接管单测自带 `npm` 替身）；2) 对齐前端与后端对非 npm 外部组件的处理边界；3) 为单项 `/api/install` 增加 `inventory_id` 与副本一致性校验；修完后回到 VM 复验。

**2026-12-15 修复与第二轮 VM 复验结果（`agent-onboard-win10`，用例 1～3 通过，用例 4 验证了接口接管成功路径）**：

- **三项最小修复**：
  1. [install.go](../internal/setup/install.go)：将外部 npm 助手的 `preventTakeover` 拒绝判断提前到 Node 安装/升级/PATH 提升与提示日志之前；为 [flow_components_test.go](../internal/engine/flow_components_test.go) 接管测试自带 `npm.cmd`/`npm` 临时替身；修正 [menu_test.go](../internal/cli/menu_test.go#L575) 托管 `codex.cmd` 模拟路径。
  2. [components.go](../internal/setup/components.go)、[app.js](../internal/gui/assets/app.js)、[i18n.js](../internal/gui/assets/i18n.js)：前端将「另装并切换」收窄为 `driver === 'npm'` 白名单，外部非 npm/非 Store 组件统一展示“需手动更新”并禁用按钮；后端 `installAntigravityCLILocked`、`installManagedGitLocked`、`installManagedPwshLocked` 统一拦截外部已安装副本（不静默另装）。
  3. [server.go](../internal/gui/server.go)、[app.js](../internal/gui/assets/app.js)：单项 `/api/install` 强制要求并校验 `inventory_id`，复用 `componentMatchesSnapshot` 在执行前实时核对副本位置/版本/归属/包标识，并校验 `allow_takeover` 仅作用于外部 npm 助手。
- **本地门禁**：`gofmt -l .` 无输出、`git diff --check`、`go vet ./...`、架构边界测试及隔离全仓 `go test -count=1 ./...` 全部通过（新增 [install_test.go](../internal/setup/install_test.go) 与 [server_test.go](../internal/gui/server_test.go) 回归用例）。
- **第二轮 VM 实机复验（Windows 10 LTSC Build 19044.1288，非管理员 `novice`，构建 `0.2.15-2bfix`）**：
  - **用例 1A（通过）**：缺失 Node + 外部 `codex.cmd 0.1.0` 运行 `install --target codex-cli` → `EXIT_CODE: 1`，`HasMisleadingLog=False`、`UserPathChanged=False`、`RuntimesExists=False`、`StateJsonExists=False`。
  - **用例 1B（通过）**：托管 Node 在 PATH 末尾 + 外部 `codex.cmd 0.1.0` 运行 `install --target codex-cli` → `EXIT_CODE: 1`，`HasMisleadingLog=False`、`UserPathPromoted=False`。
  - **用例 2（通过）**：`git`/`pwsh`/`antigravity-cli` 发送 `allow_takeover: true` 均返回 400 拦截；外部 `antigravity-cli`（`ext-tools\agy.cmd`）普通更新返回 `ok: false`（`无法原地更新这份 Antigravity CLI：请通过原安装方式更新 Antigravity CLI。`）。
  - **用例 3（通过）**：单项缺 `inventory_id`（400）、过期 `inventory_id=999999`（400）、外部副本 A 换路径为同版本 B 后持旧 `inventory_id=9` 发 `allow_takeover: true`（400 拦截，0 安装）。
  - **用例 4（通过）**：重新 `/api/inspect` 拿到新 `inventory_id=10` 后显式接管成功（`0.177.4`），外部原件 `ext-codex-b\codex.cmd` 保留，新终端命中托管副本，再次 `/api/inspect` 一致。
- **未测项与清场**：人工 TTY CLI 菜单按键、人工 WebView 点击交互仍未覆盖；`scripts/test-delivery.ps1` 第 10 项已在 Windows VM 通过临时 `jq` 补测。Linux 实机仍待可回滚环境，macOS 暂不纳入本轮，待获得 macOS 虚拟机后单独验收。本轮结束已恢复 `clean-base` 快照并核对基线归零。
- **回退与下一步**：本次改动仅涉及 `internal/setup`、`internal/gui` 及对应单测，无状态迁移、无 `Engine` 字段新增，可按单元独立回退。待作者确认后提交本次修复，再推进[第二阶段后续](#第二阶段后续)。

**2026-12-15 第三轮复验 · 基线 `000a750` 加工作区修复，Windows 10 VM `novice`，CLI 构建 SHA-256 前缀 `adbc5fca995d7fa8`。**

- [CLI 菜单](../internal/cli/menu.go)和 [GUI](../internal/gui/server.go)把用户确认的路径和版本传到[安装预检](../internal/setup/install.go)。原来菜单选 A、预检发现同版本 B 仍继续检查 Node，现在锁内发现副本变化立即停止。普通操作默认不能接管。模拟 npm 查新返回 503 时，原来误报旧版“就绪”，现在明确失败，恢复网络后重新操作成功。
- **CLI 实测**。缺少 Node、托管 Node 位于 PATH 末尾两种条件下，普通安装都拒绝接管并保持 PATH 不变。前者未创建 Node 或状态文件。通过 SSH 分配真实 TTY，在更新菜单按 `n` 取消，以及临时移开原件后按 `y` 确认，均未生成托管 CLI，用户 PATH 与 `state.json` 哈希不变。后者明确报组件状态变化。
- **GUI 接口实测**。在来宾运行当前源码构建的 `gui.Server`，使用外部命令替身。Node、Git、PowerShell、Antigravity、Store 的接管请求返回 400。外部 Git、PowerShell、Antigravity 普通更新均提示通过原渠道更新。清单缺失、失效、同版本换路径和原件消失均返回 400。缺 Node 的接管失败，单独安装 Node 后未自动续跑。重新请求接管后，原件保留，新 PowerShell 命中托管 `codex.cmd`，概览回读 `0.177.4`、`managed=true`。
- **门禁与边界**。隔离 Go 1.26.2 全仓测试、vet、格式、差异检查通过。中英文脚本模拟通过 20 个单项和 12 个组合场景，含取消依赖、全部取消、仅本体有新版、查新失败。来宾临时提供 Go 和 jq 1.8.1，Windows PowerShell 5.1 运行 `scripts/test-delivery.ps1`，10/10 通过，退出码 0。Windows VM 已完成 CLI、GUI 接口和交付脚本验收，真实 WebView 点击和 CLI 确认成功安装仍待补。Linux 保留为后续可测平台，当前只有隔离测试和交叉构建证据。macOS 因暂无虚拟机暂缓，获得环境后单独验收。锁内复核不能阻止其他程序在预检完成后替换文件。回退须同步还原 CLI、GUI、Engine 和 setup 的接管参数，无状态迁移。

- **清场**。在 `finally` 中恢复 `clean-base`，SSH 重连后确认用户 PATH 恢复为单项 WindowsApps，托管目录、外部替身、测试目录和助手配置均与测试前一致。本机临时构建和测试工具已删除。

#### 第二阶段后续

2B 验收后再处理 npm 实际命令定位、Node 跨大版本影响提示，区分安装工具与运行条件。缩小安装预检到当前目标、必要工具、位置、权限、空间和实际下载需求，不因其他助手的账号目录不可写而阻断。保留单项管理，不新增 GUI 全局入口。最后逐个对照安装渠道，不同时改策略和下载器。

对照对象：Node.js 官方包和现有安装；Git、PowerShell 的官方及便携路线；Windows Terminal、Codex App 的 Store、系统包管理器与既有回退；Codex CLI、Claude Code 和 Antigravity 的官方安装、更新与卸载路线。考察平台、权限、国内连接、完整性校验、升级、卸载及总维护成本。若影响未选程序、偷偷增加副本、无法确认实际结果或引入额外启动门槛，不合并。

**何时转入第三阶段**：逐项核对 2B 实机结果、依赖与预检、渠道对照。每项写明「已验证」「保留现状及理由」或「未解决及影响」，附测试提交和平台。Windows 已完成当前 VM 验收，Linux 保留为可测平台并单独补证，macOS 明确延期到获得虚拟机后单独验收。其余人工 WebView 和 CLI 成功安装路径保留未测影响，不回写成已通过。经作者确认后可继续第三阶段，不因 macOS 暂无环境阻塞当前路线。

**2026-12-15 阶段切换确认**：作者确认 2B 核心修复（`e0b37bf`、`1015989`）收尾，不在 2B 继续扩大功能改动；上述四项（`npm` 实际命令定位、Node 跨大版本影响提示、安装预检范围评估、各安装渠道长期对照）连同 2B 未测人工交互与非 Windows 实机项保留为独立待评估/待测项，先行切入第三阶段 3A 处理卸载对象一致性风险。

**如何使用以下计划**：依据截至 `28987f1` 的代码和五轮决策，字母表示建议拆分的独立工作单元，不是已完成的提交。第三阶段目标已定；第四至第九阶段按证据决定是否动代码，已确认的产品边界仍有效。每次先对照最新代码复现一个反例，再决定保留、修正或移除。每单元结束在对应小节补记「提交／实测环境／结果与未测项／回退点／下一步」。回退功能改动不能撤掉安全保护，不能靠重放用户操作或覆盖用户数据恢复。

### 3. 卸载与生命周期

**为什么先做这个**：旧实现确认后只发送目标 ID，执行时又选择副本；卸本体也会触发完整清理和配置还原。[历史审计](audit/2026-12-13-package-lifecycle.md#L45)解释了风险，其中「一起卸载」的建议已被[最终决定](product-decisions.md#L92)否决。先解决删谁、删什么，再放开入口。

- **3A · 确认和执行同一副本。** 从 [GUI 接口](../internal/gui/server.go#L1535)、CLI 与[单项卸载](../internal/setup/uninstall.go)追到实际删除。先用替身模拟同版本 A、B，确认 A 后切换 PATH、移走 A 或改变系统包标识。目标变了就停止，不能改删 B。来源决定卸载方式，不剥夺用户主动卸载可准确识别的外部程序的权利。说明影响和必要权限，拒绝提权即停止。
- **3B · 只卸本体。** 先为下载后直接运行的 EXE、已安装本体和同目录其他程序建立保留清单。让本体退出 `executeFullTeardownLocked`，证明只处理本体文件及其独占入口后，再解除「还有托管组件」的拦截。不能清空根目录、迁移助手、删除共享 PATH、账号档案或备份；配置还原只能由用户单独发起。
- **3C · 退出批量清理。** 先把依赖 `uninstall --all` 的测试清场改为隔离目录或快照恢复，再对齐 CLI、GUI、帮助、脚本、双语文档与[清场规则](../.agents/rules/testing-hygiene.md)。旧参数不得悄悄映射成另一种删除；建议拒绝并指向单项操作。最后一个助手卸载后直接结束，不做孤儿依赖回收。

**验收与停止条件**：在隔离快照覆盖外部安装后升级、陈旧记录、缺失目标和损坏备份。分别只卸助手、依赖、本体，确认其他副本及配置逐字节不变；从新终端验证保留的程序，重装本体后能重新识别。单测 [Antigravity 的子进程环境依赖](../internal/agents/antigravity/adapter.go)，不把密钥写到全局来换取独立运行。对象或路径无法确认就不删除；若新路径不可靠，保持入口受限，不回退到完整清理。

#### 3A 实施与验证记录

**2026-12-15 · 提交 `436150d`（基于 `1015989` / `v0.2.16`，暂缓 VM 集中验证）。**

- **基线反例复现**：改动前先用隔离用例在 `1015989` 上复现三项真实偏差：1) `POST /api/uninstall` 发送 `{}` 空请求会落入默认全量清理并返回 `self_exit: true`；2) CLI 菜单或 GUI 确认外部副本 A 后，执行前同版本副本 B 成为默认路径，旧实现会直接删除 B 并报“已卸载”；3) 确认期间副本 A 消失或托管副本消失暴露外部副本时，旧实现会静默假报成功或回退误删另一归属副本。
- **最小改动**：
  1. [uninstall.go](../internal/setup/uninstall.go)：移除执行层二次盲探外部路径的 `probeExternalLocation`；新增 `ComponentProbeMatches` 与锁内 `verifyExpectedUninstallCopy`，核对安装状态、托管归属、规范化版本、路径及 Store 包标识，按确认归属严格分流托管与外部卸载，Store 卸载优先采用确认快照中的包族名且失败时保留 `state.json` 记录。
  2. [engine.go](../internal/engine/engine.go)、[flow_uninstall.go](../internal/engine/flow_uninstall.go)：`UninstallOptions` 增加 `Expected *ComponentProbe`（`engine.Engine` 字段零新增）；CLI 卸载菜单与 `(y/N)` 确认提示补充路径展示，并在确认前后核对同一副本。
  3. [server.go](../internal/gui/server.go)、[app.js](../internal/gui/assets/app.js)：`POST /api/uninstall` 拒绝空请求及 `target_id` 与 `all` 混用，单项组件卸载复用 `singleComponentSelection` 强制校验 `inventory_id` 与实时副本快照（失配返回 400）；前端携带 `state.inventoryID`，失配后提示错误并刷新列表供重新确认。本体 `self` 与 `--all` 暂保持原行为，留待 3B、3C 独立处理。
- **已验证（Windows amd64 隔离环境，零宿主写入）**：`gofmt -l .` 无输出、`git diff --check`、`go vet ./...`、AST 架构与 Engine 字段/测试文件棘轮、隔离 `USERPROFILE`/`LOCALAPPDATA` 下全仓 32 包 `go test -count=1 ./...` 全部通过（含新增 [uninstall_test.go](../internal/setup/uninstall_test.go)、[server_test.go](../internal/gui/server_test.go)、[menu_test.go](../internal/cli/menu_test.go) 回归用例）；`node --check` 语法与双语前端 DOM 模拟覆盖 `inventory_id` 传递、400 漂移拦截刷新、重选副本 B 成功与 `self` 请求参数校验。
- **未测项与边界**：尚未在可回滚 Windows VM 中跑 3A 真实 WebView 人工点击、真实系统目录 UAC 拒绝弹窗及 `scripts/test-delivery.ps1`；macOS/Linux 实机未测。执行前复核无法阻止外部进程在删除系统调用发起瞬间并发替换目标文件。
- **回退与下一步**：无状态格式迁移、无新依赖；回退只需撤销 `436150d`。

#### 3B 实施与验证记录

**2026-12-15 · 提交 `d0e34e1`（基于 `436150d`，完成反膨胀瘦身后生产代码 10 文件 `+184/-69`、净增 115 行，暂缓 VM 集中验证）。**

- **产品选择与边界**：作者拍板方案 A——卸载本体时一并清理 `<AppHome>/bin` 下的已安装本体与当前正在运行的外部独立单文件 `agent-onboard*.exe`，但绝不删除同目录其他文件、外层文件夹（如 `Downloads`）、已装助手与运行依赖、共享/组件 `PATH`、用户配置、`.bak` 备份、`profiles/*` 账号档案及仍有托管记录的 `state.json`，且绝不触发配置还原。
- **最小改动（瘦身后）**：
  1. [uninstall.go](../internal/install/uninstall.go)、[uninstall_windows.go](../internal/install/uninstall_windows.go)、[uninstall_unix.go](../internal/install/uninstall_unix.go)：新增 `UninstallSelfOnly` 与 4 行 `HasRemovableSelf`（`FinalizeCleanTeardown` 保持 0 行改动以便 3C 整块删除）；复用 `AllTrackedPathEntries` 过滤并仅移除本体独占 `PATH`，仅清理托管 `bin` 下的 `agent-onboard[.exe]` 及其暂存残留或当前独立运行的 `agent-onboard` 单文件（排除 `*.test[.exe]` 测试运行器），目录仅做非递归 `os.Remove`（非空自动保留）；`state.json` 仅清空 `SelfBinDir`/`SelfPathEntries`（无其余托管与偏好记录时才移除状态文件）。
  2. [setup/uninstall.go](../internal/setup/uninstall.go)、[flow_uninstall.go](../internal/engine/flow_uninstall.go)：`runUninstallSelfLocked` 脱离 `executeFullTeardownLocked` 改调 `UninstallSelf`，并移除“需先逐项卸载托管组件”的前置拦截（`flow_uninstall.go` 净减 25 行）。
  3. [engine.go](../internal/engine/engine.go)、[menu.go](../internal/cli/menu.go)、[app.js](../internal/gui/assets/app.js)、[i18n.js](../internal/gui/assets/i18n.js)、[index.html](../internal/gui/assets/index.html)：GUI 解除本体卸载按钮置灰并更新双语说明（`app.js` 纯删 3 行）；CLI 卸载菜单补充“工具本体”独立入口并在卸载本体后自动退出菜单循环。`--all` 暂保留至 3C 统一退出。
- **已验证（Windows amd64 隔离环境，零宿主写入）**：`gofmt -l .` 无输出、`git diff --check`、`go vet ./...`、`GOOS=linux go vet ./internal/install/...`、`node --check`、AST 架构与 Engine 棘轮、隔离 `USERPROFILE`/`LOCALAPPDATA` 下全仓 32 包 `go test -count=1 ./...` 全部通过（[server_test.go](../internal/gui/server_test.go) 验证托管组件在机时卸本体保留组件/同目录文件/`config.toml`/`.bak`/`profiles` 及组件 `PATH` 逐字节不变且重开可读取档案；[uninstall_test.go](../internal/setup/uninstall_test.go) 验证托管 `bin` 自删、外部独立单文件自删与 `*.test.exe` 保护）。
- **回退**：无状态格式迁移、无新依赖；回退只需撤销 `d0e34e1`。

#### 3C 实施与验证记录

**2026-12-15 · `3399428`。一次只卸载用户选中的程序，测试清场不再依赖产品功能。**

- [CLI](../internal/cli/parse.go) 与 [Engine](../internal/engine/flow_uninstall.go)：退役 `uninstall --all` 和卸载的 `--force`，即使混用目标也拒绝；非交互和 `--yes` 必须给 `--target` 或 `--agent`。无参交互只能从菜单点选，不从 `AGENT_ONBOARD_AGENT`、状态记录或备份猜测。取消本体卸载不退出菜单。
- [GUI](../internal/gui/server.go)：移除 `all` 请求字段，沿用严格 JSON 解码拒绝旧请求（400）。组件仍校验 `inventory_id`；仅 `self` 成功后退出。清除 `can_full_uninstall`、全量菜单与中英文帮助、网站中的旧承诺。
- 删除 [setup](../internal/setup/uninstall.go) 和 [install](../internal/install/uninstall.go) 批量拆卸、[cfgflow](../internal/cfgflow/configure.go) 批量还原计划及跨助手备份扫描。保留 3A 的副本复核、3B 的延迟自删、单项缺记录恢复和独占 `PATH` 过滤。卸载不再顺手清扫其他程序的更新残留。需要还原时另行执行 `agent-onboard configure --agent <id> --restore`。
- [测试清场](../.agents/rules/testing-hygiene.md)：本地用临时目录和替身；[VM 脚本](../scripts/vm-e2e.ps1) 各独立测试套件开始前及 `finally` 恢复 `clean-base`，断网场景的嵌套用例共用一次隔离。不要手删用户配置、重写 PATH 清场或终止所有 Node 进程。旧 Node 16 场景按 2B 验证拒绝隐式接管；`--all` 仅作拒绝测试。
- **本地验证**：Windows amd64，临时用户环境，`gofmt -l .`、`git diff --check`、`go vet ./...`、`go test -count=1 -timeout=120s ./...`（32 包）通过；Linux 目标 `install`、`setup`、`engine`、`cli`、`gui` 交叉 vet 通过。覆盖旧请求、无目标、取消、最后一个助手卸载保留 Node/Git、损坏备份不阻塞卸载且显式还原失败不波及其他助手。PowerShell 主脚本及内嵌脚本仅静态解析；官网脚本、JSON-LD 与 Worker 路由在工具自带运行时检查。未运行真实卸载或交付脚本。
- **减法与回退**：未增加依赖、Engine 字段、测试文件或状态迁移。回退前注意 `12442f2` 仍会执行批量清理；遇到风险先停用相关入口，不能把旧版全量清理当作替代方案。

#### 第三阶段 Windows VM 集中验收（待执行）

1. 仅使用可丢弃的 Windows 10/11 测试机，先核对源码、二进制和可还原快照。`vm-e2e.ps1` 针对 `.vm` 的 Docker/WSL 环境，**会覆盖来宾磁盘**。Hyper-V 另用对应检查点。不要对有工作数据的机器操作。
2. **3A**：真实 WebView/TTY 确认期间将同版本副本 A 切换至 B，验证拒绝改删；覆盖系统目录 UAC 拒绝与通过。
3. **3B**：分别从外部独立 EXE 与 `<AppHome>\bin` 启动并卸载本体，验证延迟自删、同目录文件及助手、依赖、配置、备份、档案、工作文件不变。重开终端验证保留的程序，重装本体后能重新识别。单独记录 Antigravity 子进程环境依赖。
4. **3C**：旧参数、无目标、混用目标均拒绝且无磁盘和 PATH 变化；最后一个助手卸掉后 Node/Git 保留。验证单独卸依赖与主动还原，检查陈旧记录、目标缺失和损坏备份。
5. 在来宾执行 `scripts/test-delivery.ps1`，记录逐项结果、退出码和未测项。成功失败均在 `finally` 恢复 `clean-base` 并确认清场。**2B 的 10/10 不能代替本轮结果。**

### 4. 核心架构与职责收敛

**为什么要查**：[宏观审计](audit/2026-12-13-package-lifecycle.md#L62)发现助手事实重复、回调可能扩大操作范围、状态写入分散。基线中 24 处 `state.Save` 不等于 24 个错误。以改一个包名需要同步几处、一次操作是否多读或多写、失败后能否安全重试来判断收益。

- **4A · 先跟一个助手。** 对照 [catalog](../internal/catalog/catalog.go)、[适配器契约](../internal/agent/adapter.go)与 [Codex CLI](../internal/agents/codex/adapter.go)，列出名称、包名、命令、目录、平台和依赖的定义及消费者。用桌面版和另一种安装渠道作反例。只合并含义相同的事实，保留协议、配置和平台差异。
- **4B · 缩小一次调用的职责。** 从 GUI、CLI 各追一次单项操作到 [Engine](../internal/engine/engine.go)，记录实际触发的探测、交互和写入。先用调用计数证明多余体检或跨模块读取，再缩小回调。保留 [架构约束](../internal/arch_boundary_test.go)，不新增 Engine 字段、不把字段藏进新容器、不为搬目录建接口。
- **4C · 区分程序已安装和记录已保存。** [Store 记录](../internal/setup/store.go#L220)忽略保存错误。用替身分别模拟新装、升级外部版成功后写盘失败，核对 [state](../internal/state/state.go) 和重试结果。分清恢复检查点、最终提交和非关键记录；不能报完整成功，也不能重复安装或把外部原件误记为托管。

**验收与回退**：对比前后 GUI/CLI 的目标、命令、探测次数及旧状态可读性。写入失败后要如实说明已完成和未完成的部分，重试先复核实际安装结果。没有减少重复判断、越界或恢复风险，就保留旧结构；一次只撤回一条调用链的变更，不迁移或重建用户状态。

#### 4A npm 助手安装信息

**2026-12-15 · 基于 `3399428`。** 共享 npm 安装逻辑（`812b2a7`）先于组件目录（`df8e8c1`）出现。两处当前值一致，问题是以后只改一处会怎样。

- **复现**：隔离环境用 Go `-overlay` 和现有模拟服务，仅将组件目录的 Codex CLI 包名改为 `@example/ao-4a`。基线 6 项通过；改后概览请求 `/@example/ao-4a/latest`，概览测试失败，模拟新装与托管更新仍分别执行 `@openai/codex` 和 `@openai/codex@0.119.0`，两项测试仍通过。不是现有版本已装错包。
- **收敛**：[组件目录](../internal/catalog/catalog.go)的名称、命令、npm 包名、托管目录与 [Codex](../internal/agents/codex/adapter.go)、[Claude](../internal/agents/claude/adapter.go) 共用编译期常量。[概览探测](../internal/inspect/probe.go)、查新和外部卸载读组件；安装、更新、启动读 `npmSpec` 或 `Meta`。不合并结构体，不给高频 `Meta()` 增加目录查询或切片复制。适配器测试对照组件包名、更新元数据和实际安装参数。
- **保留差异**：平台与依赖仍按组件和目标配方过滤。Codex CLI 要求 Node ≥18，Claude Code ≥22；Claude 检测标签仍为 `Claude Code CLI`。Codex App 虽共享账号，但仅走 Windows Store/MSIX，不要求 Node；Antigravity 用原生二进制。协议、配置、别名、旧目录兼容和卸载逻辑均不变。
- **验证与回退**：Windows amd64，Go 1.27.4，隔离环境 `go vet ./...`、`go test -count=1 -timeout=120s ./...`（32 包）通过；Linux、macOS 目标对上述三个包交叉 vet 通过，未做实机或交付验收。可单独撤回这组常量引用与测试，无状态迁移。

#### 4B、4C 实施与验证记录

**2026-12-16 · 基于 `40ca307` → `d69b9c1` → `f2bf394` → `d1ea9b3` + 4B/4C 收口。**

- **4B（缩小单次调用职责与写入）**：`d69b9c1` 将安装预检收窄至显式单目标；本轮补齐 `RuntimeDeps.SkipConfigRead` 使 `Codex`/`Claude`/`Antigravity` 在预检期真正实现零配置读取，将 `setup.Runner` 上的 `PreflightFn` 与 `DoctorFn` 合并为单一受限回调 `PreflightFn(ctx, targetID, verbose)`（移除 `DoctorFn`，`Engine` 零新增字段），并去掉 `agent/npm.go` 与 `setup/install.go` 重复的中间 `state.Save` 落盘。
- **4C（区分程序已安装与记录已保存、保持外部 Store 原归属）**：
  1. 升级用户原本自行安装的微软商店应用（`codex-app`、`wt`，即操作前 `Installed && !Managed`）时，不再写入托管标记，**保持“电脑原有”归属不变**；仅新装或升级已有托管副本时写入托管记录（升级复用 `afterPr.Location` 避免第三次 Appx 探测）。
  2. 统一在 [runtime_common.go](../internal/install/runtime_common.go) 提供 `StateSaveAfterInstallErr`，覆盖 Store（含实装 MSIX 与托管升级）、npm（新装、接管与热更新）、便携运行时（Node/Git/Pwsh）与 Antigravity CLI 的最终 `state.Save` 失败路径，移除 [store.go](../internal/setup/store.go) 的静默吞错；最终写盘失败一律返回诚实的 `*ui.UserError`，不报完整成功，重试时先复核已装版本并跳过重装。
  3. 保留失败路径上的最佳努力恢复检查点（[npm.go](../internal/install/npm.go#L353)、[runtime_common.go](../internal/install/runtime_common.go#L191)），与最终状态提交清晰区分。
- **附：1～3 阶段审计修补（`d1ea9b3`）与启动修复（`f2bf394`）**：`d1ea9b3` 修复了 CLI 升级菜单漏滤外部非 npm 组件、GUI 本体下载 30s 超时与只读目录假下载按钮、`updates_only` 原地污染 `updateBase.Targets` 切片、托管 Node 已最新未短路跳过与接管路径/版本规范化；`f2bf394` 修复 Windows `CREATE_NEW_CONSOLE` 绑定 NUL stdin 导致新终端立即 EOF。
- **验证与回退**：Windows amd64 隔离环境 `gofmt -l .`、`git diff --check`、`go vet ./...`、Linux/macOS 交叉 vet 及隔离包回归（含 AST 架构与 Engine 棘轮）通过；未做真机 Windows 沙盒/VM 交付与 WebView2 实测（收拢至后期集中验收）。无状态格式迁移、无新依赖，可按提交独立回退。下一步推进[第五阶段 5A](#5-配置登录与启动)。

### 5. 配置、登录与启动

**先分清已修和待验**：[首轮审计](audit/2026-12-13-product-engineering-review.md#L54)列出的还原、登录回滚和终端凭据问题，已有 `36ab597`、`1d4f985` 的保护。先复测现有行为，不能照旧报告重复改。按一次用户操作从入口追到结果，不能只看某个包是否导入 HTTP。

- **5A · 保存和检测分开验证。** 对照[离线保存](../internal/cfgflow/configure.go)、[主动检测](../internal/netprobe/probe.go)和 [GUI 回归](../internal/gui/server_test.go#L276)。用含自定义路径、有无 `/v1` 的输入，分别在断网和模拟服务下操作。保存不新增外部请求、不改写 URL；检测可在内存中尝试候选，成功或失败均不改配置、档案或安装状态。
- **5B · 登录切换和还原分别验证。** 沿[账号切换](../internal/cfgflow/auth_switch.go)、[登录结果](../internal/engine/flow_login.go)和[备份还原](../internal/config/backup.go)模拟共享账号、已有自定义字段、用户取消、登录失败、回滚再次失败及损坏备份。检查失败时是否保留原件和恢复材料，不能把未恢复说成已恢复。官方账号与 API Key 平等可选。
- **5C · 缩小启动检查。** 追踪 [启动前探测和子进程环境](../internal/launch/launch.go)及各平台终端分支。断网、其他助手配置不可读时，具备运行条件的程序应能启动；缺少必要依赖时只说明缺项，补齐后由用户再次启动。安装预检留在第二阶段。若特定助手确需运行凭证，先核实既有传递路径和架构约束，不给启动模块增加通用配置读取权。

**验收与回退**：用临时配置和虚构值对比操作前后文件、模拟请求与子进程参数，确认无关配置零读写，命令文本、日志和全局环境不含凭据。异常时只撤回对应保存、切换或启动分支的改动，保留还原预检与回滚失败提示；未证明安全前不得覆盖或删除用户文件。

#### 第五阶段（5A～5C）实施与验证记录（2026-12-16）

- **5A（保存与检测分离验证）**：核实 `cfgflow.ConfigureDirect`、`RunConfigure` 与 GUI `POST /api/configure` 全链路离线零 HTTP、保留自定义路径及有无 `/v1` 原样落盘且 `ClaudeWriter.Write` 不写 `CLAUDE_CODE_GIT_BASH_PATH`；`netprobe.TestConfigDirect` 与 GUI `POST /api/test` 纯内存候选探测且成功/失败均零写盘。已在 [configure_test.go](../internal/cfgflow/configure_test.go)、[probe_test.go](../internal/netprobe/probe_test.go) 与 [server_test.go](../internal/gui/server_test.go) 补齐端到端隔离回归。
- **5B（登录切换、还原诚实性与平等认证入口）**：
  1. 修复 [configure.go](../internal/cfgflow/configure.go#L568) 还原配置后静默忽略 `profile.Delete` 错误的问题：清理状态元数据后如实上报保险箱删除失败，不再伪报完整还原成功；并在 [configure_test.go](../internal/cfgflow/configure_test.go) 补齐 `codex-cli`/`codex-app` 共享作用域还原、原始与后增自定义字段保留、损坏备份拦截及保险箱删错回归。
  2. 按[产品共识](product-decisions.md#L40)调整 GUI 卡片 2（[index.html](../internal/gui/assets/index.html)、[app.css](../internal/gui/assets/app.css)、[i18n.js](../internal/gui/assets/i18n.js)、[app.js](../internal/gui/assets/app.js)）：首次无配置时顶部分段不预选、无推荐标记，主区并列展示同等醒目的「官方账号 / API Key」入口卡片，点击后展开对应操作区；已有配置时照常直接展示当前方式，还原回无配置态时自动恢复中性选择区。
- **5C（缩小启动检查，消除隐性配置读取）**：
  1. 修复 [launch.go](../internal/launch/launch.go) `DetectAgentForWorkspace` 未传 `SkipConfigRead: true` 导致普通启动（尤其未指定 `--agent` 扫描全部适配器时）偷读 `~/.codex`、`~/.claude`、Antigravity 配置的漏洞，并补齐 [app_adapter.go](../internal/agents/codex/app_adapter.go) `Codex App` 的 `SkipConfigRead` 保护。
  2. 仅在正常启动 `Antigravity CLI`（非官方登录）时保留其既有 `LaunchEnv` 内存环境变量注入（Windows 走 `CreateProcess` 进程环境块，macOS 走 `0600` FIFO 管道，凭据不进命令文本、日志或全局环境）；在 [launch_test.go](../internal/launch/launch_test.go) 补齐无关/自身配置不可读下离线启动、缺失/过旧必需依赖阻断与显式重跑、以及 Antigravity 运行环境注入与官方登录隔离回归。
- **验证与回退**：Windows amd64 隔离环境 `gofmt -l .`、`git diff --check`、`go vet ./...`、Linux/macOS 交叉 vet 及隔离包回归（`internal`、`cfgflow`、`netprobe`、`config`、`profile`、`launch`、`agents/...`、`gui`、`engine`、`cli`）通过；真机 WebView2 视觉/交互抽查收拢至后期集中验收。无数据格式迁移、无新依赖，可按模块独立回退。下一步推进[第六阶段 6A](#6-功能减法与网络行为)。

### 6. 功能减法与网络行为

**已决定取消诊断 ZIP，但不能直接删包**：[启动流程](../internal/launch/launch.go#L206)仍借用 `diagbundle.DefaultDesktopDir`。诊断导出、环境体检和工作区定位是三件事。另一个独立问题是[首轮模拟](audit/2026-12-13-product-engineering-review.md#L125)中，默认协议全部返回 401 仍产生 8 次请求。

- **6A · 先保工作区。** 独立桌面定位和默认工作区逻辑。对照重定向桌面、自定义路径、无桌面及重置默认值，确认预览位置与实际启动目录一致，再解除对诊断包的依赖。
- **6B · 再退出 ZIP。** 沿 [doctor](../internal/inspect/doctor.go)、[GUI 服务](../internal/gui/server.go)、CLI 和网站核对 `--bundle`、`--bundle-out`、`/api/bundle` 及菜单入口。同步专用测试、双语说明、交付脚本与仓库职责表。保留体检、`doctor --json`、实时日志和脱敏。其他旧参数、引导与 `WrapUpHints` 需另查真实调用者。
- **6C · 单独减少无效请求。** 保留[模型审计](../internal/verify/audit.go)。仅在确认鉴权失败或额度耗尽时停止无意义的后续探测，报告哪些项目未测。分别模拟鉴权方式切换后成功、超时、部分限流和额度耗尽。是否追加费用提示及具体文案另评审。

**验收与回退**：ZIP 入口退出后，体检、JSON 输出及工作区仍独立可用。复用同一 401 模拟对照 8 次降至 5 次的预期，不把次数推广到其他协议。若误跳过有效探测，只回退短路规则；目录行为不一致先停在 6A，不把两项改动捆绑。

#### 第六阶段（6A～6C）实施与验证记录（2026-12-16）

- **6A（独立桌面定位与默认工作区）**：将桌面定位 `DefaultDesktopDir()` 下沉至跨平台底层 [replace_windows.go](../internal/fsutil/replace_windows.go)（`FOLDERID_Desktop`）与 [replace_other.go](../internal/fsutil/replace_other.go)（`XDG_DESKTOP_DIR` 回退 `home/Desktop`），并在 [workspace.go](../internal/fsutil/workspace.go) 建立唯一事实源 `ResolveDefaultWorkspaceDir` / `ResolveEffectiveWorkspaceDir`。`inspect` 与 `launch` 统一复用 `fsutil`，完全解除对诊断包的依赖；在 [fsutil_test.go](../internal/fsutil/fsutil_test.go) 与 [launch_mode_test.go](../internal/engine/launch_mode_test.go) 补齐重定向桌面、自定义目录、无桌面回退用户主目录、重置默认值下「概览预览目录 == 实际启动目录」的端到端一致性回归。
- **6B（彻底退役诊断 ZIP）**：删除 `internal/diagbundle/`，移除 `doctor --bundle` / `--bundle-out`、GUI `/api/bundle` 与 `#btnBundle`、交互菜单 `[b] 导出诊断包`、`ShowBundleHint` 及 `ExportDiagnosticBundle`，将 `BundlePaths` / `BundlePathHooks` 收口为仅服务工作区的 `WorkspacePaths` / `WorkspacePathHooks`；同步更新双语 README、网站 Worker、职责表、交付脚本及所有 CLI/GUI/Engine 回归。完整保留 `doctor`、`doctor --json`、脱敏实时日志与 `internal/redact`；`WrapUpHints` 经核查仅由 `internal/launch/launch.go` 正常使用，本阶段保留不动。
- **6C（模型审计确认鉴权/额度失败短路）**：在 [audit.go](../internal/verify/audit.go) 与 [audit_probes.go](../internal/verify/audit_probes.go) 区分确认鉴权失败（`AuthFailed`）与确认额度耗尽（复用 `provider.IsQuotaLikelyError`），仅在 Step 1 全部 5 路均确认为鉴权失败或额度耗尽（0 成功、0 超时/传输错、0 普通 429 限流、且已完成 Anthropic 头自适应切换）时跳过 Step 2 的 3 项重探针，并在 `AuditReport.SkippedProbes`、单条根因 `AuditFinding`、`AISummaryText` 与 GUI 沙箱画布（[app.js](../internal/gui/assets/app.js)、[i18n.js](../internal/gui/assets/i18n.js)）中明确标注未测项（未追加未经评审的费用提示文案）。在 [audit_test.go](../internal/verify/audit_test.go) 验证默认 OpenAI Responses 全 401 精确由 8 次降至 5 次、HTTP 402/403 额度耗尽降至 5 次，以及 Anthropic 头切换成功、连接断开、请求超时与普通 RPM 429 限流均不误跳过 Step 2。
- **验证与回退**：Windows amd64 隔离环境 `gofmt -l .`、`git diff --check`、`go vet ./...`、Linux/macOS 交叉 vet 与全受影响包隔离单测通过；无新依赖、无 `Engine` 字段新增、无数据迁移。若需回退短路策略仅需还原 `internal/verify/audit*.go`；下一步推进[第七阶段 7A](#7-跨平台与底层实现)。

### 7. 跨平台与底层实现

**先找一处可以等价替换的实现**：[底层审计](audit/2026-12-13-product-engineering-review.md#L143)指出部分 Windows 调用可对照 `go.mod` 已有的 `x/sys`。相似代码不一定语义相同，不能按文件长度决定替换。

- **7A · 平台调用。** 从 [Windows 文件版本](../internal/detect/peversion_windows.go)入手，逐项对照语言和架构检测。用相同输入核对缺失版本、产品版本回退、旧系统缺少 API 和 ARM64 模拟。验证后再决定是否复用绑定，不把平台判断散进核心逻辑。
- **7B · 文件与进程。** 对照 [Unix 引导](../scripts/install.sh)和 [PATH 围栏](../internal/install/path_rc.go)，覆盖重复安装、用户自定义内容、围栏损坏及写入中断。核对[原子写入](../internal/fsutil/atomic.go)、备份和路径归属，再分别试 Linux 前台启动、macOS 路径与架构、Windows 拒绝授权。不为解析 JSON 增加用户必装工具。
- **7C · 识别不可合并的差异。** 为 [组件版本](../internal/catalog/version.go)、[npm 约束](../internal/install/node_engine.go)和[本体版本](../internal/selfupdate/semver.go)分别准备反例。下载回退只比较等价可信源，保留代理、大陆镜像、校验和防降级。系统包管理器若会改变安装位置、权限或归属，回到第二阶段的渠道评估，不当作普通换源。

**验收与回退**：逐平台记录旧实现与候选实现的结果、错误类别及维护成本。交叉编译不能替代真机启动和中断恢复。任何平台丢失保护、增加隐性依赖或缺少等效覆盖，保留该平台旧实现；不要求三平台共用一种实现。

#### 第七阶段（7A～7C）实施与验证记录（2026-12-16）

- **7A（平台调用去重与等价核对）**：逐项对照 `go.mod` 已锁定的 `golang.org/x/sys v0.30.0` 源码后完成三处无新增依赖替换，同时保留所有旧系统保护与回退语义：
  1. [peversion_windows.go](../internal/detect/peversion_windows.go)：复用 `windows.GetFileVersionInfoSize`、`GetFileVersionInfo`、`VerQueryValue` 与 `windows.VS_FIXEDFILEINFO`，完整保留 4 MiB 上限、8 字节对齐缓冲、`runtime.KeepAlive(buf)`、签名校验及 `ProductVersion → FileVersion` 回退；抽离 `selectPEFixedFileVersion` 补齐单测。
  2. [locale_windows.go](../internal/detect/locale_windows.go)：复用 `windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME)`，明确**保留** `x/sys` 缺失的 `GetUserDefaultLocaleName` 作为首选语言为空/失败时的二阶回退。
  3. [os_windows.go](../internal/detect/os_windows.go)：复用内部自带 `procIsWow64Process2.Find()` 的 `windows.IsWow64Process2`（旧系统缺 API 安全返回错误、不 panic），移除手写 DLL 装载与 `unsafe`，不向跨平台 [os_eval.go](../internal/detect/os_eval.go) 泄漏平台代码；在 [locale_windows_test.go](../internal/detect/locale_windows_test.go) 补齐缺失 API、ARM64 模拟、签名错误与回退回归。
- **7B（跨平台文件与进程可靠性）**：
  1. **PATH 围栏抗损坏与原子写入**：将 [path_rc.go](../internal/install/path_rc.go) 的 `stripUnixFence` / `parseUnixPathFence` 与 [install.sh](../scripts/install.sh) 的 `update_rc_file` 统一为防吞行状态机，覆盖重复安装、用户自定义内容、孤立开始/结束围栏、逆序围栏、重复块与 CRLF，确保永不吞掉用户行；[install.sh](../scripts/install.sh) 同步补齐可选 RC 列表（macOS `.profile`、Linux `.bash_profile`），改用同目录临时文件原子 `mv -f` 替换，并兼容只读 RC 文件、跳过不可解/循环符号链接与不可写目录，不增加 `jq`/`python3` 等必装依赖。在 [path_rc_test.go](../internal/install/path_rc_test.go) 与 [fsutil_test.go](../internal/fsutil/fsutil_test.go) 补齐损坏围栏与 `SwapFileWithOld` 失败回滚回归。
  2. **Linux 前台启动与信号/窗口隔离**：解除 [launch.go](../internal/launch/launch.go) 对 Linux 启动的过早拦截，在 [shell_other.go](../internal/launch/shell_other.go) 补齐当前终端交互式前台执行（复用受控工作目录、`MergedEnv` 内存环境与 `PATH` 命令解析，密钥绝不落盘写进 shell 配置），同步通过 [io.go](../internal/ui/io.go) `EnterForegroundChild` 与 [main.go](../cmd/agent-onboard/main.go) 保护前台子进程期间免被双 `Ctrl-C` 强杀孤立、透传 `SIGTERM` 与真实退出码（含 `128+SIGINT=130`）；并通过 `launch.WithRequireNewWindow` 与交互 TTY 校验严格隔离 GUI `/api/workspace`、`ExecOfficialLogin(spawnWindow=true)` 及非 TTY 场景（快速报错不阻塞）。
  3. **macOS 与 Windows UAC 复核**：在 [node_engine_test.go](../internal/install/node_engine_test.go) 补齐 `darwin`/`linux`/`windows` 64 位归档规范与路径回归；核实 Windows `msstore` 取消 UAC 已走 `ErrElevationCanceled` 快速中止并保留版本化缓存，不自动重试也不静默换源。
- **7C（不可合并差异与下载回退）**：消除 [node.go](../internal/install/node.go)、[node_engine.go](../internal/install/node_engine.go) 与 [update.go](../internal/setup/update.go) 经 `internal/selfupdate` 绕行 `catalog` 的薄转发（`internal/install` 不再依赖 `internal/selfupdate`），并在 [catalog_test.go](../internal/catalog/catalog_test.go)、[node_engine_test.go](../internal/install/node_engine_test.go) 与 [selfupdate_test.go](../internal/selfupdate/selfupdate_test.go) 固化三套版本解析器的不可合并反例（4 段 Windows/Git 版本 vs npm 范围与 fail-open vs 本体 `dev`/防降级）。核实镜像竞速与回退仅作用于等价可信源，保留代理分桶、大陆镜像、SHA-256 与防降级；系统包管理器渠道评估保持留在第二阶段后续不混作普通换源。
- **验证与未测项**：经零上下文独立子代理对抗式复审并修复 3 项阻塞问题（Linux 前台双 `SIGINT` 孤立风险、GUI/无 TTY 阻塞、`install.sh` 只读 RC 与循环符号链接）及 2 项边界优化后，完成 `gofmt -l .`、`git diff --check`、`install.sh` LF/7-bit ASCII 与 POSIX `sh -n` 及临时目录实测、6 平台（`windows`/`linux`/`darwin` × `amd64`/`arm64`）交叉 `go vet`、Linux/macOS `launch` 单测交叉编译、全受影响包隔离测试及 `scripts/test-delivery.ps1 -CheckStaticOnly` 全部通过。未测项：真实 Linux / macOS 终端真机交互启动与信号实测仍须在原生机或 CI 原生 runner 补充。无新依赖、无 `Engine` 字段新增；下一步推进[第八阶段 8A](#8-产品体验与性能)。

### 8. 产品体验与性能

**先观察再优化**：[第一阶段](audit/2026-12-13-inspection-notes.md)减少了模拟探测次数，但不能据此推算新手等待时间。目标是让新手独立完成首次使用，也让已有用户能快速完成一次单项操作。

- **8A · 建立可重复的基线。** 固定设备、系统、构建方式、已有软件及网络条件，区分冷启动和重复打开。分别记录启动到窗口出现、到首个按钮可用、到查新结束。对照 [WebView](../internal/gui/webview_windows.go)、[界面刷新](../internal/gui/assets/app.js)与 CLI，记录包体、空闲 CPU/内存、请求及子进程数、安装峰值、长时增长和退出残留。
- **8B · 找出用户停下的那一步。** 分别走干净机、已有安装、依赖过旧、代理、断网、无管理员权限、下载中断、登录或额度失败、找不到入口和卸载重装。记录卡在哪、能否取消、是否重复询问、能否自行恢复。中英文都验证，成功只报结果，失败给出原因和可执行的办法。
- **8C · 一次只改一个瓶颈。** 优先解决首屏不可操作、弱网阻塞本地操作或安装期间失去响应。用同一组场景复测，记录重复次数、典型值和波动。真实对话由用户主动发起；自动化用模拟服务，不加遥测或常驻进程。

**验收与回退**：同时报告用户是否需要帮助和量化结果，不先定任意体积或毫秒目标。差异落在正常波动内、以额外后台负担换取首屏改善或使失败恢复更难，就撤回该项优化，保留测量方法。

#### 8A 性能与体验基线记录（2026-12-16 · 提交 `363d2d4`）

- **固定测试环境与构建口径**：Windows 11（Build 26200, amd64），Intel 16 逻辑核心，Go `1.26.2`，`CGO_ENABLED=0 go build -trimpath -ldflags="-s -w"`。所有测量在隔离临时 `USERPROFILE` / `HOME` / `LOCALAPPDATA` / `APPDATA` 中执行（`AGENT_ONBOARD_NO_AUTO_UPDATE=1`、清零 `AGENT_ONBOARD_GUI_WORKER`，退出后确认临时目录零残留），分两组受控条件：
  - **场景 A（干净最小 PATH）**：`PATH` 仅保留 `System32;Windows`（仅系统已有 Appx `codex-app` / `wt`，其余组件未装，离线无网）。
  - **场景 B（已有常见软件环境）**：宿主机 PATH（已装 `codex-cli 0.166.0`、`claude-cli 2.1.330`、`antigravity-cli 1.5.31`、`node 24.15.0`、`git 2.53.0.3`、`codex-app`、`wt`，缺 `pwsh`），隔离空配置目录，查新对本地可控 mock HTTP 服务（0 ms / 500 ms 延迟）。
- **包体与静态资源基线**：
  - 发布二进制：`windows/amd64` **11.19 MiB**（11,732,992 B）、`windows/arm64` **10.15 MiB**、`linux/amd64` **9.29 MiB**、`darwin/arm64` **8.70 MiB**。
  - 内嵌 GUI 资源合计 **247.3 KB**（未压缩）：`app.js` 119.1 KB、`i18n.js` 33.4 KB、`index.html` 33.0 KB、`app.css` 30.4 KB、`icon.ico` 21.7 KB、`basecoat.min.css` 9.7 KB。
- **CLI 启动与诊断基线（每项 5 次，释放版 EXE）**：
  - `version`（场景 A）：首跑 **88.0 ms**，中位 **67.8 ms**（波动 `62.3–88.0 ms`），CPU 中位 `31.2 ms`，PeakRSS 中位 **8.0 MiB**（峰值 `12.4 MiB`），残留 `0`。
  - `doctor --json`（场景 A 断网阻断 `exit=60`）：首跑 **112.6 ms**，中位 **110.3 ms**（`107.8–112.6 ms`），PeakRSS **16.9 MiB**；`doctor --agent codex --json` 中位 **109.2 ms**（`106.0–110.1 ms`）。
  - `doctor --json`（场景 B 已有软件 `exit=0`）：首跑 **1603.5 ms**，中位 **622.4 ms**（`603.5–1603.5 ms`），CPU 中位 `187.5 ms`，PeakRSS **20.8 MiB**（峰值 `21.3 MiB`），残留 `0`。
- **首屏与逐组件探测拆解（决定 GUI「首个按钮可用」与 `window.focus` 刷新耗时）**：
  - 场景 A 8 组件串行总计：冷 **7.8 ms** / 热 **6.4 ms**；`InspectDevice(full)` 中位 **20.3 ms**（`18.6–22.1 ms`，`LookTool=6`）；`ComponentsOnly` 中位 **5.2 ms**。
  - 场景 B 8 组件串行总计：冷 **4100.2 ms** / 热 **716.0 ms**（`InspectDevice(full)` 中位 **741.5 ms**、`ComponentsOnly` 中位 **696.5 ms**，`LookTool=6`），逐项拆解如下：
    - `codex-cli` 冷 **1833.7 ms** / 热 **224.4 ms**；`claude-cli` 冷 **1428.9 ms** / 热 **105.1 ms**；`antigravity-cli` 冷 **652.7 ms** / 热 **213.3 ms**；
    - `git` 冷 **96.0 ms** / 热 **75.2 ms**；`node` 冷 **78.1 ms** / 热 **85.6 ms**；`pwsh`（未装）冷 **8.8 ms** / 热 **10.3 ms**；
    - `codex-app` / `wt`（零子进程 Appx 快速探测）各 **1.0 ms**（`LookTool=0`）。
- **GUI 回环服务、查新并发、长时与退出残留基线（场景 B）**：
  - `NewServer` + 首跳 `GET /` 就绪：**1.6 ms**。
  - 首屏 `GET /api/inspect`（阻塞 `#bootOverlay` 至首个按钮可操作，0 外网请求）：5 次中位 **634.3–704.3 ms**（载荷 `19.9 KB`）。
  - 异步查新 `GET /api/inspect?updates_only=1`：0 ms mock 耗时 **7.6 ms**（3 请求），500 ms mock 耗时 **501.3 ms**（3 请求，证实并发非串行）。
  - 10 次连续 `components_only` 刷新压测（含活跃 SSE 订阅）：中位 **632.4–748.5 ms**（长尾尖峰曾达 **2075.0 ms**）；堆内存 `HeapAlloc` 始 `0.68 MiB` → 峰 `1.96 MiB` → 关闭 GC 后 `1.07 MiB`（`Sys 19.6 MiB`）。
  - 任务占用期（`opBusy=true`）响应性：`POST /api/heartbeat` **0.0 ms**（200），并发写操作 `POST /api/restore` **0.6 ms** 即时拒绝（409）。
  - 退出残留：`srv.Close()` 后经 `runtime.Stack` 核查，**`gui.Server` 零协程泄露**（仅剩测试 harness 与未关闭 `httptest.Server` 的连接）。
- **8A 直接暴露出的两项高价值真实问题（记账留待 8B/8C 按优先级独立处理，本步零改代码）**：
  1. **性能主瓶颈——[probe.go](../internal/inspect/probe.go#L151) `probeAllComponentsOnce` 串行探测**：在已装多助手的常见用户机器上，冷启动需串行等待 `1834 + 1429 + 653 + 96 + 78 = 4.1 s`（热态 `~716 ms`，且 [app.js](../internal/gui/assets/app.js#L2818) 每次 `window.focus` 切回窗口都会再次触发完整串行探测），而最慢单项热态仅 `224 ms`、冷态 `1.83 s`；改为有界并发预计可将首屏与切回刷新耗时直接压缩至原来的 `1/3～1/2` 且不增加子进程数或后台常驻负担。
  2. **真机实测暴露的隐蔽卡死缺陷——`AGENT_ONBOARD_GUI_WORKER=1` 泄漏至启动的终端且非 GUI 子命令误弹阻塞弹窗**：从 GUI 启动助手终端后，子终端继承 `AGENT_ONBOARD_GUI_WORKER=1`；而 [main.go](../cmd/agent-onboard/main.go#L295) 仅凭 `if guiWorker && deps.showErrorBox != nil` 决定弹窗（未限定 `isGUI && !inv.JSONMode`），导致用户在 GUI 打开的终端里执行 `agent-onboard doctor --json` 或任意失败的 CLI 子命令时，进程直接弹出模态 Win32 `MessageBox` 卡死终端（无界面/脚本调用永久挂起）。
- **真机多轮次基线补齐（Windows 11 沙盒 Build 26100 / i5-13400F 16 线程 / 4 GB RAM / WebView2 `159.0.4402.55` / 真实外网）**：
  - 干净沙盒 CLI：`version`（10 轮）中位 **30.6 ms**（P90 `34.6`，PeakRSS `8.1 MiB`）；`doctor --json`（7 轮）中位 **215.0 ms**（`152.1–565.2`，PeakRSS `19.3 MiB`）；单助手 `doctor --agent <x>`（各 5 轮）中位 `149.4–187.6 ms` 且严格单目标。
  - 原生 WebView2 GUI（干净机）：清缓存冷启窗口可见（2 轮）**331.2–428.1 ms**（中位 **379.6 ms**）；热启窗口可见（5 轮）中位 **269.4 ms**（`266.2–299.1`，WebView2 拉起 `93.3 ms`，空闲 AO `37.3 MiB` + 6 进程 WV2 `305.4 MiB`）；`WM_CLOSE` 退出中位 **57.4 ms**，全部 `msedgewebview2` 清空 **212.6 ms**，**0 孤立进程、0 `gui.url` 残留**；单实例互斥唤起仅 **36.7 ms**。
  - 三大助手实装与装后对比：`codex-cli`（含 Node）**95.9 s**（峰值 RSS `413.9 MiB`）、`claude-cli` **79.7 s**（`147.1 MiB`）、`antigravity-cli` **150.1 s**（`26.5 MiB`）；三款全装后 `doctor --json`（7 轮）**首跑飙至 24,475 ms（24.5 s）**、第二轮 `3,073 ms`、热态中位 **1,017.9 ms**（单助手热态 `468–565 ms`），原生 GUI 热启窗口可见中位 **327.8 ms**（首跑 `658.0 ms`）。
  - 全量验证通过项：20 项中英文 `--help`、S5 离线原样保存/还原与零 `GIT_BASH` 写入、S8 Codex/Claude 401/402/429/500/200 检测、S9 安全红线与退役参数拦截、Suite 5 三份配置文件 SHA-256 逐字节保全与独立自卸载。仅 Linux/macOS 原生终端基线仍待原生机补证。

#### 8B 全场景新手卡点与实测问题总清单（2026-12-16 · 提交 `363d2d4`，V2 全功能多轮沙盒补全，共 13 项）

基于宿主机隔离压测 + Windows 11 沙盒 V2 全功能多轮实测，**先完整记账全部 13 项已证实问题（按影响分层，暂不混入实现细节）**：

- **P1 · 卡死缺陷、性能雪崩、磁盘永久囤包与安装缺必需依赖**：
  1. **【卡死缺陷】`AGENT_ONBOARD_GUI_WORKER=1` 泄漏 + 非 GUI 子命令误弹阻塞弹窗**：从 GUI 启动终端会继承 `AGENT_ONBOARD_GUI_WORKER=1`；[main.go](../cmd/agent-onboard/main.go#L166-L169) 与 [main.go](../cmd/agent-onboard/main.go#L295-L300) 未限定 `isGUI && !inv.JSONMode`，导致在 GUI 打开的终端执行 `doctor --json` 或任意报错 CLI 命令时弹出模态 `MessageBox` 卡死（宿主机与沙盒 S9 双重实机复现，5016 ms 超时无 stderr）。
  2. **【性能主瓶颈】首屏 & 切回窗口全组件串行探测（装全 3 CLI 后冷态雪崩）**：[probe.go](../internal/inspect/probe.go#L151-L157) `probeAllComponentsOnce` 串行执行 `--version`，宿主机多助手冷态 **4100.2 ms** / 热态 **716.0 ms**（最慢单项仅 1833.7 / 224.4 ms）；沙盒装全 3 CLI 后 `doctor --json` 首跑飙升至 **24,475 ms**、热态中位 **1,017.9 ms**（干净机仅 `215.0 ms`，慢 4.7 倍）；且 [app.js](../internal/gui/assets/app.js#L2811-L2822) 每次 `window.focus`（≥1.5 s）均完整重跑（10 次连刷尖峰 **2075 ms**）。
  3. **【磁盘永久囤包 / 违背首轮共识 #9】`cache/npm-cache` 成功后永不清理且全卸后仍留 344.9 MiB 垃圾**：V2 精确目录审计证实 `node.go` 与 `antigravity.go` 均无残留，**100% 垃圾均来自 [npm.go](../internal/install/npm.go) 的 `cache/npm-cache/_cacache`**——装 `codex-cli` 留 **184.56 MiB**，再装 `claude-cli` 增至 **344.89 MiB**（32 文件）；即使 Suite 5 将全部 3 个助手 + Node.js + 本体全部卸载后，`%LOCALAPPDATA%\agent-onboard` 仍永久残留 **344.9 MiB**（34 文件）。
  4. **【CLI 安装缺失必需依赖】Windows 执行 `install --target claude-cli` 未自动补齐 Git Bash**：V2 实测在干净 Windows 沙盒执行 `agent-onboard install --target claude-cli` 返回 `exit=0`（`安装并自检通过`），但 `runtimes/` 仍只有 Node（107.6 MiB），未安装 Windows 上启动 Claude Code 必需的便携 Git Bash，导致新手按成功提示启动时立即受阻（CLI 直接 `install` 路径与交互菜单/GUI `RunInstallWithDependencies` 行为不一致）。
- **P2 · 产品承诺失实、版本门槛矛盾与新手关键卡点**：
  5. **【文案与 3C 行为矛盾】配置预览仍承诺“卸载时自动撤回”**：[codex/defaults.go](../internal/agents/codex/defaults.go#L57-L58) 与 [claude/defaults.go](../internal/agents/claude/defaults.go#L28) / [L48](../internal/agents/claude/defaults.go#L48) 中英文仍写“卸载时自动撤回 / reverted on uninstall”，与第 3 阶段 3C 退役卸载连带配置还原的真实行为相悖。
  6. **【版本门槛不一致】`install --target claude-cli` 遇旧 Node 16 错报要求 `>=18.0.0`**：V2 S3 实测 `install --target claude-cli` 面对 `Node 16.20.2` 提示“低于要求的 v18 / 请更新至满足 `>=18.0.0`”，与目录中 Claude Code 要求 `>=22`（或统一基准）不一致，可能误导用户升级到 Node 18/20 后仍不达标。
  7. **【S2 / S3 新手断头路】外部 `codex`/`claude` 与外部旧版 `Node 16` 拦截缺少可执行指引与路径**：S2 拒绝外部 CLI 时无 `Suggested Fix`（新手不知去哪选「另装并切换」），且报错前先输出误导的「将自动安装便携版 Node LTS」；S3 拒绝外部旧 Node 时未告知该旧 Node 的磁盘路径，也无 `Suggested Fix`，且 `doctor --agent codex` 返回 `exit=0` 后紧接 `install` 才阻断。
  8. **【S4 死代理下 `update --check` 空等 6 秒且无代理诊断】**：同为 `127.0.0.1:19999` 拒绝连接，`doctor`（68 ms）与 `verify`（127 ms）均快速给出代理排查建议，而 `update --check` 白等 **6,043 ms**（对立即拒绝的代理仍做重退避重试）且仅吐出两段原始 Go URL 报错，无代理根因分类。
  9. **【S6 无权限写入配置暴露内部临时文件名且缺修复建议】**：`configure` 遇只读 `.codex` 目录仅输出裸 `[错误]`：`open ...\.codex\.agent-onboard-673446369: Access is denied.`（非结构化 `*ui.UserError`），未像 `doctor` 那样提示检查目录写权限或 Windows 受控文件夹访问。
  10. **【S7 断流报错粗糙与重复】`update --check` 中断输出套娃并暴露底层错误**：stdout 打印双层套娃「检查更新失败：检查更新失败：... `wsarecv` 英文原始错」，stderr 又完整重复一遍。
  11. **【S4 / S6 失效文档锚点与输出冗余】`doctor` 阻断失败链接过期且双倍输出**：[doctor.go](../internal/inspect/doctor.go#L436) 仍指向已过时锚点 `#v1-scope-windows`，且阻断失败时 stdout 已输出全部条目和根因建议，stderr 再次复读。
- **P3 · 一致性与轻度体验瑕疵**：
  12. **【S1 列表不一致】干净机 `doctor` 漏列 `Antigravity CLI`**：干净沙盒 `doctor` 列出了 `Codex CLI` / `Codex App` / `Claude Code CLI` 三项未安装提示，[antigravity/adapter.go](../internal/agents/antigravity/adapter.go#L100-L106) 未安装时未追加 `CheckItem`。
  13. **【S8 429 限流建议偏差】`verify` 遇 HTTP 429 未提示限流重试**：401/402 诊断精准，但 429（RPM 限流）落入通用建议（切换 `--model` / 查模型权限），未提示请求过频与稍后重试。

#### 8C 实施与复测记录（2026-12-16 · Wave 1–5 全部 13 项问题收口）

- **官方文档核实（问题 #4 确认非缺陷）**：经核查 Anthropic Claude Code 官方 Windows 文档，原生 Windows 下 Git for Windows（Git Bash）为推荐依赖，未安装时 Claude Code 自动回退至 PowerShell；因此维持 `ComponentGit` 在 `RecommendedDeps`（不作为硬依赖强制随 `claude-cli` 安装）为正确设计。
- **五波次工程级修复（生产代码净增 ~180 行，零新 `.go` 文件、零 `Engine` 字段新增、零新依赖）**：
  1. **Wave 1 · 进程边界隔离（#1）**：[main.go](../cmd/agent-onboard/main.go) 将 `guiWorker` 收窄为 `isGUI && !inv.JSONMode`；[launch.go](../internal/launch/launch.go) `BuildWorkspaceEnv` 自动剥离 `AGENT_ONBOARD_GUI_WORKER` / `AGENT_ONBOARD_GUI_POS` / `AGENT_ONBOARD_ORIG_EXE`，阻断 GUI 子终端误弹模态弹窗。
  2. **Wave 2 · 有界并发探测与焦点刷新节流（#2）**：[probe.go](../internal/inspect/probe.go) `probeAllComponentsOnce` 改为预分配切片 + `sync.WaitGroup` 并发探测（结果确定性不变、子进程数零增加）；[app.js](../internal/gui/assets/app.js) `window.focus` 刷新节流由 `1500 ms` 调至 `5000 ms`。
  3. **Wave 3 · 安装缓存零残留不变量（#3）**：[npm.go](../internal/install/npm.go) 创建 `cache/npm-cache` 后立即 `defer fsutil.RemoveStrictDescendant(appHome, npmCacheDir)`，无论成败均彻底清理临时 npm 缓存。
  4. **Wave 4 · 依赖真值统一与 3C 文案诚实（#5, #6, #7-Node）**：[detect.go](../internal/detect/detect.go) 与 [doctor.go](../internal/inspect/doctor.go) 按目标助手声明的最低 Node 版本校验（Claude `>=22`、Codex `>=18`）；[setup/install.go](../internal/setup/install.go) 取更严版本门槛并附带外部 `node` 路径及可执行建议；[codex/defaults.go](../internal/agents/codex/defaults.go) 与 [claude/defaults.go](../internal/agents/claude/defaults.go) 统一改为“可通过还原配置恢复 / reversible via restore”。
  5. **Wave 5 · 错误硬化、快速失败与输出一致（#7-CLI, #8–#13 + 顺带修补 `antigravity-cli` 断流报错）**：[selfupdate/update.go](../internal/selfupdate/update.go) 对 `proxy`/`dns` 分类错误跳过单镜像 3 次退避重试并前置代理排查建议；[setup/update.go](../internal/setup/update.go) 移除冗余 `r.UI.Warn`；[setup/install.go](../internal/setup/install.go) 外部 CLI 拒绝补齐路径与接管指引；[cfgflow/configure.go](../internal/cfgflow/configure.go) 将 `os.ErrPermission` 封装为结构化 `*ui.UserError`（原因不泄露 `.agent-onboard-*` 临时文件名）；[ui/errors.go](../internal/ui/errors.go) + [doctor.go](../internal/inspect/doctor.go) 新增 `FixesPrinted` 消除 stderr 建议复读并将失效锚点 `#v1-scope-windows` 更新为 `#readme`；[antigravity/adapter.go](../internal/agents/antigravity/adapter.go) 补齐 `target_cli:antigravity-cli` 检查项；[netprobe/verify.go](../internal/netprobe/verify.go) 为非额度类 HTTP 429 提供专属限流结论与重试建议；[install/antigravity.go](../internal/install/antigravity.go) 将清单/安装包网络下载失败统一封装为带网络分类建议的 `*ui.UserError`。
- **修复前后实测对比（宿主机 + Windows 11 沙盒 Build 26100 V2 全量复测）**：
  - **Wave 1（#1）**：`AGENT_ONBOARD_GUI_WORKER=1` 下 `doctor --agent codex --json` 由**挂死超时 `5016.2 ms`（stderr=0B）**降至 **`68.0 ms` 正常退出（`exit=60`, `timed_out=False`, stderr=455B）**。
  - **Wave 2（#2）**：宿主机多助手 `InspectDevice(full)` 中位由 **`~716.0 ms` → `299.0 ms`**（提速 **2.4x**），`ComponentsOnly` **`276.0 ms`**（**2.6x**），`GET /api/inspect`（5x）中位 **`297.7 ms`**；沙盒已装多助手后网络平稳段 `doctor --agent claude` 由 **`533.1 ms` → `280.8 ms`**（**-47.3%**）、`antigravity-cli` 由 **`468.4 ms` → `252.6 ms`**（**-46.1%**）（复测期间沙盒外网曾出现约 105 s 瞬断导致 `antigravity-cli` 下载超时与前段 `doctor` 撞上 3 s `mirrorProbeTimeout`，外网恢复后立即稳定在 250–285 ms）。
  - **Wave 3（#3）**：装完 Codex + Claude 后 `cache/` 由 **`344.89 MiB` → `0 MiB`**，全卸载后 `%LOCALAPPDATA%\agent-onboard` 残留由 **`344.9 MiB` → `0 MiB`**（仅保留 2 个 0 字节 `empty*.npmrc` 占位文件）。
  - **Wave 4 & 5（#5–#13）**：死代理 `update --check` 由 **`6043 ms` → `37.2 ms`**（提速 **160x**，`stdout=0B`、首条建议指向代理）；Node `v20.11.0` 对 Codex 放行、对 Claude 准确报 `>=22.0.0` + 路径 + 建议；S1 列出 `Antigravity CLI`、S2/S6/S8 429 与 S4 去重及 `#readme` 锚点全数通过；Suite 5 三份配置 SHA-256 逐字节保全、最后助手卸载保留 Node、独立自卸载与 GUI 0 孤儿进程全部零回归。
- **验证与回退**：Windows amd64 隔离环境 `gofmt -l .`、`git diff --check`、Windows/Linux/macOS 三平台 `go vet ./...`、`node --check internal/gui/assets/app.js`、AST 架构与 Engine 棘轮及全仓隔离单测全部通过；发布版 `windows/amd64` 体积 **11.20 MiB**。无状态迁移、无新依赖，可按波次独立回退。下一步推进[第九阶段 9A](#9-测试交付与开源维护)。

### 9. 测试、交付与开源维护

**为什么贯穿全程**：模拟、交叉构建、原生执行和真实交付回答的问题不同。当前 2B 的 VM 阻塞和 npm 命令替身就是两个例子。每阶段都执行适用门禁，不等到第九阶段才补证据。

- **9A · 让测试独立证明用户结果。** 先在没有宿主 npm 的隔离环境复现接管用例，核实替身由测试自身提供。对 [GUI 回归](../internal/gui/server_test.go)先补操作与结果断言，再逐项替换锁死源码表达式的检查。保留架构边界、权限、隐私和失败恢复回归。
- **9B · 对照构建和实际覆盖。** 比较 [CI 的四组交叉检查](../.github/workflows/ci.yml#L40)和[发布构建](../scripts/build-release.ps1#L275)，先核对 Linux arm64、macOS amd64 的缺口及 CGO、构建标签差异，再考虑合并重复任务。保留三平台原生测试、竞态检查和交付契约。在可恢复环境验证 Windows 干净机、已有软件、权限不足和故障网络，以及 Linux、macOS 的真实终端流程。
- **9C · 只对外发布正式版。** [发布工作流](../.github/workflows/release.yml#L27)仍区分预发布标签，[分发脚本](../scripts/publish-r2.ps1#L241)仍可更新 beta 入口。先盘点旧用户、历史链接、自更新和版本比较，再收窄发布入口。用本地样例或模拟分发测试正式、预发布、非法和旧版本标签；不得用真实发布试错。保留识别旧版本的能力、正式包签名策略、校验、错误阻断和防降级保护。
- **9D · 让下一位贡献者能够复现。** 按真实命令核对双语 README、架构说明、贡献与新增助手指南、测试和发布流程、安全反馈与 AI 协作规则。优先更新现有权威文档，标明历史提案的状态；不为每个主题另建文件。

**验收与回退**：新环境能按文档复现检查，逐项标注通过、失败或未测。非正式标签不能公开发布或改变正式渠道，签名或校验失败必须阻断。若新 CI 漏检，恢复原有检查并保留新增覆盖；分发验证失败则暂停发布，保留上一个已验证的正式入口，不能降低门禁换取通过。

#### 第九阶段（9A～9D）实施与验证记录（2026-12-16）

- **9A（测试独立性与脆弱源码断言清理 · `15fba59`）**：在剥离宿主 `npm`/`node`/`git`/助手的最小 `PATH` 隔离环境下实跑证实 `internal/engine`、`internal/setup`、`internal/gui`、`internal/selfupdate` 100% 独立通过（所有接管测试已自带临时 `npm.cmd` 替身）；清理 [server_test.go](../internal/gui/server_test.go) 中 4 处锁死内部 JS 函数名/表达式空格/精确按钮计数的脆弱字符串断言（净删 125 行），改以 `/api/inspect` 真实 JSON 契约验证与 `node --check` 嵌入式 JS 语法检验替代，完整保留 `i18n.js` 键对称与英文零汉字扫描及安全/鉴权守卫。
- **9B（CI 6 平台交叉门禁对齐 · `0ff3261`）**：将 [ci.yml](../.github/workflows/ci.yml) 的 `gofmt`、6 平台 `go vet`（补齐 `linux/arm64` 与 `darwin/amd64`）、6 平台 `CGO_ENABLED=0 go build -trimpath` 交叉编译、`node --check`（`i18n.js` / `app.js`）与 `sh -n scripts/install.sh` 收口到 `ubuntu-latest` 单次执行（消除三 runner 重复轮次），保留三平台原生 `go test -race -count=1 ./...` 与 Windows PS 5.1 / PS 7+ 完整交付测试；同步将 [release.yml](../.github/workflows/release.yml) 前置 `go vet` 升级为 6 平台全覆盖。
- **9C（对外只发布正式版与发布侧防降级 · `e6c2519`）**：[release.yml](../.github/workflows/release.yml)、[publish-r2.ps1](../scripts/publish-r2.ps1) 与 [build-web.ps1](../scripts/build-web.ps1) 严格仅接受正式版 `vX.Y.Z`（拒绝预发布、构建元数据与非法标签），退役公开 `beta/*` 推送、`-Beta` 模板与 `web/worker.js` `/beta*` 路由（返回 `404`，保留 `Disallow: /beta` 与 `/releases/<ver>/*` 只读归档）；为 `publish-r2.ps1 -Mode promote-channel` 补齐线上 `manifest.json` 发布侧防降级门禁，为 `scripts/install.ps1` 补齐拒绝远端预发布清单拦截，移除 README 徽章 `?include_prereleases`；完整保留 `internal/selfupdate/semver.go` 对历史 `rc`/`beta`/`dev` 用户平滑升正式版的能力与正式版签名/SHA-256 校验。
- **9D（权威文档与帮助对齐）**：同步 [README.md](../README.md)、[README.zh-CN.md](../README.zh-CN.md)、[HANDOFF.md](../HANDOFF.md)、[AGENTS.md](../AGENTS.md)、`.agents/rules/*.md`、[docs/product-decisions.md](product-decisions.md)、[web/index.template.html](../web/index.template.html) 与 [help.go](../internal/cli/help.go)（补齐 Antigravity CLI、`--target / --agent` 统一、贡献者复现/新增助手/安全上报指引及 `test-delivery.ps1` 运行边界），并为 3 份 2026-12-13 历史审计快照添加顶部归档横幅。
- **验证与未测项**：全 6 平台 `go vet` + `CGO_ENABLED=0 go build`、`test-delivery.ps1 -CheckStaticOnly`、隔离 mock R2/Web 构建测试、`wave5_closure_test.go`（`worker.js`）、`selfupdate` 与 `gui`/`cli` 隔离测试全部通过。未测项：真实 GitHub Actions 三平台 CI 与正式 Tag 发布演练待推送远端后由 CI 验证；真实 Linux / macOS 终端交互与 Windows 鼠标人工点击闭环见 [HANDOFF.md](../HANDOFF.md) 尾项清单。

## 三、第一轮：安装与更新决策记录

2026-12-14。以下记录产品选择，不代表基线已经支持。技术实现建议和待确认例外单独标明。

| 题号 | 产品选择 | 理由与边界 |
| --- | --- | --- |
| 1 · B | 优先官方支持的路线，综合实际网络、可靠性、权限、体积和维护成本 | 不能只看官方排序或最快响应；大陆与海外都要能用。镜像回退建议见下。 |
| 2 · A | 经验证原生路线更简单可靠时，新安装优先减少不必要的 Node.js/npm 等依赖 | 验证更新、卸载和校验，不默认迁移已有安装，不把技术选型交给小白。 |
| 3 · A，3.1 · 仅提醒 | 升级已有 Node.js 时更新选中副本，跨大版本在界面内提示，不增加确认弹窗，不另装第二份 | 不为可能需要降级而维护第二套环境、PATH 或切换逻辑。不删除原有其他副本，也不把升级失败误报为成功。 |
| 4.1 · B | 外部安装的助手优先更新原件，无法可靠原地更新时可明确选择「另装并切换」 | 告知保留原版和改变默认入口的影响，不作为批量更新的隐式回退。Node.js 适用上一条，不靠另装兜底。 |
| 5.1 · 范围 | 一键更新只涉及当前主程序和必需依赖，推荐项不进入清单 | 推荐项可独立管理。第二轮明确此规则不延伸到卸载，卸载始终逐项执行。 |
| 5.2 · B | 安装、更新、启动各自结束。缺少运行依赖时本次启动失败，补齐后由用户重新点击启动 | 不保留待启动任务，不在安装完成后恢复旧动作。只缺运行依赖时允许先安装，安装动作本身无法执行时不能虚报成功。 |
| 6 · B | 独立项目继续，汇总成功、失败、未执行及原因，允许只重试失败项 | 不为独立软件做全局回滚。只有实际无法执行的安装步骤才受前置失败影响，不能因以后可能无法启动而跳过。 |
| 7 · A | 现阶段使用合理默认安装目录 | 不做逐项选目录或迁移系统；用户自定义工作区继续保留。 |
| 8 · A | 提供最新稳定版及必要兼容版本，不提供历史版本管理 | 失败恢复可用版本是可靠性，不是多版本切换、锁定或任意降级。 |
| 9 · A | 成功后清理本次不再需要的安装包和临时文件 | 保留安全恢复及当前重试必需内容，不长期囤包、不做缓存中心，不清理用户或其他工具的缓存。 |
| 10 · B | 下载、排队、检查可取消；关键修改到达安全点后停止 | 不强杀安装器，不承诺全局回滚；说明已完成、已取消和未执行的部分。 |

### 三个容易混淆的边界

**镜像与安装渠道。** [现有排序](../internal/netutil/mirror_race.go#L320)已支持限时并发探测与内存复用，[npm 安装](../internal/install/npm.go#L291)已有顺序尝试。建议只有真实下载需要时才为等价可信源排序，利用已有请求，单一来源直接尝试。实际下载失败可切换等价源，不能因测速结果把所有源判死。取消、权限、磁盘、校验失败不能一律当网络故障。更换安装方式可能改变位置、权限或更新归属，不等同换镜像。

**管理权限与程序归属。** [当前外部程序分支](../internal/setup/install.go#L376)和[固定 npm 安装目录](../internal/install/npm.go#L308)说明为何过去可能另装一份。[npm 官方目录说明](https://docs.npmjs.com/cli/v11/configuring-npm/folders/)解释全局包与命令入口由安装前缀决定；[WinGet 升级说明](https://learn.microsoft.com/windows/package-manager/winget/upgrade)也区分原地更新、并存和安装器主导的替换。目标是更新用户选中的那份，操作后核对实际生效的版本。按第二轮结论，更新不产生连带卸载权限。

**安装需要与启动需要。** 只有安装器本身用到的工具才是这次安装的硬条件；将来启动才需要的东西不应当作安装门槛。版本声明不等于特定安装器一定不能运行，按真实渠道取证。未勾选的依赖不自动补回。验收时分开检查：缺少运行依赖时能否装好、启动失败后能否单独补齐、补齐后是否保持未启动、再次点击是否按当下环境启动。

## 四、第二轮：一键更新与逐项卸载

2026-12-14。以文字补充为准，撤销此前的全局「全部更新」和卸载本体时询问「是否一起卸载」的方案。第一阶段 C 仅让本体退出批量升级，尚未删除旧 CLI 全局入口。下表是后续实施和验收的依据，并非当前版本说明。

| 题号 | 决定 | 反例与验收 |
| --- | --- | --- |
| 1 | 唯一的组合入口是当前助手的「一键更新」，不提供全局更新按钮、菜单或命令 | 主程序或必需依赖缺失、已确认有新版时才可操作。仅推荐项、本体、另一助手有新版，或仅查新失败，均不触发。已满足要求但有新版的必需依赖可在此更新；点主程序的单项更新则不顺带升级。 |
| 2 | 本体是普通独立对象，卸载只移除本体 | 不以其他组件存在为由阻止，不询问是否一起卸载，不改变其他程序与配置。 |
| 3、4 | 不提供任何组合卸载 | 不论依赖是共享、独占、工具安装还是用户原有，都不随助手删除。用户仍可主动逐项卸载。 |
| 5 | 沿用目录布局，已有文件夹保留 | 不清根目录、不迁移、不借卸载改写其他软件环境。检查独立运行的 EXE 和已安装副本，避免误删另一份。 |
| 6 | 保留助手配置、密钥、备份以及本工具的账号保险箱 | 卸载不等于抹除凭据，也不触发配置还原。验证卸载前后文件内容不变。 |
| 7 | 仅必要步骤申请管理员权限 | 确认界面预告，拒绝即停止；不提升整个应用。 |
| 8 | 只管理本次检测并确认的当前副本 | 检测到 Node.js 24 就只处理那份。即使两份同版本也要按位置或包标识区分；确认后若目标变化，不改删另一份。 |
| 9 | 最后一个助手卸载后直接结束 | 不探测闲置依赖、不提示清理、不追加弹窗。没有助手使用不代表没有别的软件使用。 |

**为什么改变方案**：没有连带卸载，就不需要猜测用户愿意顺手删什么，也不用为此追踪依赖是否闲置。保留定位、使用关系提示和权限判断，因为用户仍需要知道本次明确选择的动作有什么影响。不要以删除批量功能为由删掉单项安全复核。

## 五、第三轮：架构、工程减法和兼容边界

2026-12-14。第三轮讨论已完成，不等于第三阶段已经实施。以下是选型门槛，不是对某个库、系统版本或下载渠道的预先批准。

| 题号 | 决定 | 如何据此取舍 |
| --- | --- | --- |
| 1 · B | 明确支持范围，范围内认真验证 | 先核实最低版本、架构与已有用户影响，不为未承诺的旧环境维护复杂分支，也不为删行数砍掉低成本兼容。 |
| 2 · B | Windows、macOS、Linux 正式支持，核心语义一致 | 允许不同交互和平台专有程序。不因追求界面一致引入新桌面框架。 |
| 3 · B | 标准库和已有依赖优先，新库按总成本评估 | 对照维护活跃度、传递依赖、体积、跨平台构建、许可与供应链风险。新增依赖仍须获批。 |
| 4 · B | 可靠且已存在的系统工具可复用 | 不让新手先配置额外工具。若增加一条路线却仍要完整维护旧路线，先证明净收益。 |
| 5 · B | 覆盖绝大多数常见网络，不追求 100% 下载成功 | 保留大陆网络、代理与可信镜像；限制等待和回退次数。确属网络问题时，失败后给一句可执行的建议，不为极端个例叠加下载器。 |
| 6 · 文字决策 | 优先让用户跑通助手，不做通用环境修复 | 区分「没有可用入口」和「可以覆盖原文件」。能安全走标准安装就直接走，不强迫用户先清理残留。 |
| 7 · B | 兼容已发布的数据，必要时安全迁移 | 能免迁移就不迁移。退出旧格式前评估、公告；不为内部重构改写用户配置。 |
| 8 · A | 按需运行，关闭后不常驻 | 不做托盘守护、开机自启或后台定时更新。用户打开的助手和完成明确操作所需的短时进程不算常驻服务。 |
| 9 · A | 新增支持对象走代码贡献、评审和发版 | 不开放插件、任意脚本或远程安装规则；无需为未来扩展另搭框架。 |
| 10 · B | 有实证价值的自研代码保留 | 替代方案要行为等价或更好、整体维护成本下降。既不因沉没成本拒绝替换，也不因代码长就重写。 |

### 异常环境的最小验收集

先核对目标平台、软件官方文档和成熟开源实现，再按入口实测版本、位置与环境变量范围，不假定所有平台只有一套标准路径。至少对照：

- **已有可用程序，PATH 有其他无效项**：复用当前程序，不整理无关条目。
- **旧入口失效，标准位置可安全使用**：用户选择安装后正常安装，验证实际可调用，不要求先修复历史环境。
- **目标位置有未知文件、旧副本身份不明或无权限**：不覆盖、不清空、不猜测，给出当前操作能采取的下一步。不能把探测失败当作用户授权。
- **网络不可用**：可信来源尝试结束后停止，区分网络、磁盘、权限和完整性失败。一次失败不阻断其他已装助手的本地操作。

最终体验用新手独立完成真实对话来观察。记录用户在哪一步停住、是否需要外部帮助，而不是增加自动问候、遥测或新的登录门槛。真实对话由用户主动发起；自动化回归使用模拟服务。

## 六、第四轮：产品定位、体验与性能

2026-12-14。第四轮已确认。以下是后续各阶段的验收依据，不代表已改动界面。

| 题号 | 决定 | 如何据此取舍 |
| --- | --- | --- |
| 1 · B | 保留单一工作台 | 通过清晰的控件和状态帮助用户，不加新手向导或双模式。 |
| 2 · B | 客户端区别只作短提示 | 「桌面客户端，推荐新手使用」「命令行窗口，不建议新手使用」。不展开教程，不替用户选。 |
| 3 · A | 全新环境默认勾选主程序和必需依赖 | 推荐项默认不勾选。默认值只决定初始选择，不覆盖后续手动选择。 |
| 4 · B | 一个组合入口，文案随实际操作变化 | 全新安装叫「一键安装」，只补缺叫「补齐安装」，只升级叫「一键更新」，两者都有叫「安装并更新」。满足要求且确认无新版时显示「已就绪」。沿用第二轮范围，不新增操作。 |
| 5 · C | 官方账号和 API Key 平等 | 支持两者且尚无配置时不预选、不突出、不推荐。尊重不同社区用户的接入方式，不向任一渠道倾斜。已有配置展示实际方式，不擅自改写。 |
| 6 · B | 常用操作直接显示，高级功能按需展开 | 减少首次使用要理解的内容，不以简洁为由删掉专业能力。 |
| 7 · B | 失败说清原因和处理办法 | 简短提示面向用户，脱敏技术细节供排查，不能把不同故障一概归为网络问题。 |
| 8 · A | 成功只报告本次结果 | 不追加「现在可以启动」等引导，不弹出下一步，也不自动执行。混合结果仍须说明失败项。 |
| 9 · A | 启动助手后保持 Onboard 窗口状态 | 不主动最小化，不自动退出，不增设偏好开关。 |
| 10 · B | 优先优化用户能感受到的性能 | 对照第八阶段指标，先量首屏可操作时间、切换响应、安装期间交互及弱网下的本地操作，再权衡体积、资源与维护成本。 |
| 11 · B | 按需使用的轻量 AI 助手管理工具 | 不止一次性安装，也不追求成为日常必经入口。保留启动能力，不为提高打开频率引入对本体的依赖。 |

**跨阶段验收**：第二阶段检查默认勾选和按钮文案是否与实际执行范围一致；第五阶段分别用无配置、已有官方账号、已有 API Key 验证选择与启动互不干涉；第八阶段用新手独立操作和真机测量检验效果。对确需子进程环境的特定启动方式，按实际能力说明限制，不承诺所有助手均可脱离工具启动。

## 七、第五轮：质量、交付与长期维护

2026-12-14。五轮决策到此结束。第 4 题采纳「只发布正式版」，不采纳此前的双渠道建议。以下约束适用于后续每个阶段。

| 题号 | 决定 | 如何据此取舍 |
| --- | --- | --- |
| 1 · B | 用核心用途和长期成本筛选新功能 | 说明帮助谁完成哪项操作、现有能力为何不够，以及谁能维护和验证；不因有实现就接收。 |
| 2 · B | 接受赞助，产品独立 | 可在 README、官网公开致谢。赞助不影响软件内的默认选择、推荐或功能，不让付费决定接入优先级。 |
| 3 · A | 客户端不做行为统计或遥测 | 通过 GitHub、下载统计、用户反馈和主动测试了解问题。不把查新、下载或主动检测改作埋点。 |
| 4 · A | Onboard 只发布正式版 | 发布前内部验证，不靠让新手试用预览版发现重大问题。现有双渠道流程的收敛见第九阶段。 |
| 5 · B | 按风险决定额外验证范围 | 在既有仓库检查之外，重大安装、卸载、权限、配置和交付变更须在受影响平台的真实隔离环境验证。缺少环境就记录未测并暂停相应正式发布。 |
| 6 · B | 区分不便和损害 | 极端环境可明确限制与替代办法。误删、数据损坏、越权覆盖、凭据泄露不能以概率低为由放行。 |
| 7 · B | 正式维护中英文 | 覆盖界面、错误提示和文档；其他语言按社区审校和持续维护能力纳入，不批量堆入无人维护的翻译。 |
| 8 · B | 少量权威文档，过程记录归档 | 长期行为看产品共识，顺序与进度看路线图，历史证据留在 `docs/audit/`。阶段结束合并重复结论，标明旧建议何时失效。 |
| 9 · B | 先设计取证，再分阶段交付 | 每阶段给出目标、反例、验收、实测与未测项、回退办法，独立提交。不是一次重写，也不把无关优化塞进同一次修改。 |
| 10 · B | 授权范围内独立做工程判断 | 已授权阶段内的技术选型、取证、实现和验证由工程侧负责。产品行为变化、重大兼容性取舍、新增依赖、数据迁移先取得用户确认。讨论完成不等于授权开工。 |

### 现行规则与后续变更的交接

- **第二、三阶段**：全局升级、全量清理已退出。遵守[测试清场规则](../.agents/rules/testing-hygiene.md)，使用隔离目录或恢复快照，不能为了清场恢复产品里的批量删除。
- **第五阶段**：[架构规则](../.agents/rules/architecture-decoupling.md)禁止启动模块读写配置或用凭据校验拦截启动。若确有特定助手需要子进程注入，先核对现有传递路径与边界，不放宽为通用配置读取。
- **第六阶段**：诊断 ZIP 导出已退役；[仓库职责表](../AGENTS.md)、帮助、网站和测试已同步移除，保留体检、`doctor --json`、脱敏日志与主动检测。
- **全程**：继续遵守[减法规则](../.agents/rules/anti-bloat.md)中的 Engine 字段冻结、测试归属和新增依赖审批。约十个程序包括主程序与依赖，不等于要求扩展到十个助手，更不需要插件框架。
