# agent-onboard 宏观架构审计：助手、依赖与工具本体

2026-12-13 · 代码基线 `2d5e178` · 按[产品与工程共识](../product-decisions.md)评审。本文是工程建议，不替代产品决策，也不恢复旧架构提案的实施顺序。

> 2026-12-14 续注：以下保留审计当时的证据与建议。第二轮已取消全局「全部更新」及所有组合卸载。单项更新不顺带升级合格依赖；当前助手的「一键更新」则包含已有新版的必需依赖。下文涉及「一起卸载」的设计与验收建议不再执行。以[工程路线与决策记录](../engineering-roadmap.md)为准。

**结论：保留当前项目骨架，收回散落在各入口和安装渠道里的管理决策。** 目前最值得做的减法，是让一次点击只做用户要求的事：看本机不等网络，更新助手不顺带升级可用的依赖，卸载工具不还原配置。搬目录不能解决这些问题。

## 一、哪些结构值得保留

按 Git 跟踪的 `cmd`、`internal` 全平台非测试 Go 文件统计，共 149 个文件、31 个包目录。当前 [catalog](../../internal/catalog/catalog.go#L277) 已用五种安装方式覆盖八个组件：npm、原生程序、Store、便携 ZIP 和便携 Git。十个左右的规模不值得另建包仓库、插件协议、通用依赖求解器或常驻服务。

| 现有设计 | 判断及原因 |
| --- | --- |
| 单 Go 模块、`cmd/agent-onboard` 和 `internal` | 保留。入口已在[主程序](../../cmd/agent-onboard/main.go#L67)注册助手。没有第二个独立发布的库或服务要拆出去。`web`、`scripts`、`winres` 等交付资源也不必为对称而搬家。 |
| 助手、组件和账号可分别识别 | 保留。`72f38bc` 拆开目标；Codex CLI 与 App 共享账号不等于共享安装。实测共享配置契约通过。不能把“助手品牌”当成卸载单位。 |
| `inspect`、`setup`、`cfgflow`、`netprobe`、`launch` | 保留 `dbf4a6d` 建立的五个业务边界。导入检查通过，但回调仍能让安装间接执行完整体检。要测实际副作用，不能只看包名。 |
| `engine`、`state.json`、各平台安装代码 | 保留协调、记录和平台差异。不要把状态文件换成数据库，也不要再造一层总控。路径归属、共享依赖、备份、原子写入、下载校验不是多余防御。 |

## 二、三个会改变用户结果的结构问题

### 1. 只看本机也会启动完整体检

[GUI 启动](../../internal/gui/assets/app.js#L2672)已经先取本机概览、再异步查新，方向正确。问题在下一层：[`InspectDeviceWithOptions(false)`](../../internal/inspect/inspect.go#L284) 仍通过 [Doctor](../../internal/inspect/doctor.go#L118) 调用 `RunHost`，后者会[等待镜像结果](../../internal/detect/detect.go#L331)。[查新接口](../../internal/gui/server.go#L911)先查版本，又重建概览。按正常成功路径，启动两次请求涉及三轮组件枚举、两次完整体检；这不是说每个程序一定执行了三次。

**本轮实测**：Windows，Go 1.27.4，临时 `go test -overlay`，空助手注册表、八项模拟组件、模拟磁盘和权限、单一回环 HTTP 镜像。每组调用 `InspectDeviceWithOptions(CheckUpdates:false)` 三次。

| 镜像响应延迟 | 三次概览耗时（毫秒） | 每次镜像请求 | 每次组件探测回调 |
| --- | --- | ---: | ---: |
| 0 ms | 6.84 / 1.10 / 1.10 | 1 | 8 |
| 200 ms | 202.00 / 201.16 / 201.75 | 1 | 8 |

这证明概览在等待网络，不是实际整机启动性能报告。即使给查新加六小时缓存，第一次打开仍会等待。

**建议**：在 `inspect` 内复用[本机探测](../../internal/inspect/probe.go#L143)和[版本结果合并](../../internal/inspect/inspect.go#L588)。先读一次本机信息，前台直接显示；后台只为已安装项查新，返回版本结果，不再为合并结果重跑体检。安装或卸载后，丢弃与当前安装位置、版本不匹配的旧结果。完整体检保留为主动操作，必要的磁盘、权限检查仍在写入前做。配置页需要的信息按需读取，不让安装或启动借体检读取账号。

### 2. 操作范围由按钮入口和安装来源共同决定

- **实测**：[同一组测试](../../internal/engine/flow_components_test.go#L119)设 npm 要求为 Node `>=20`，现有版本同为 `20.18.0`。外部版本下载 Node 包 **0 次**，托管版本下载 **1 次**，升级至模拟的 `24.14.0`。推荐项都没有安装，值得保留。`2d5e178` 已修正外部复用，但[允许补依赖仍连带允许追新](../../internal/setup/components.go#L161)，[实际升级分支](../../internal/setup/install.go#L431)不要求版本不兼容。
- **源码**：[GUI](../../internal/gui/server.go#L972)按目标或组件走不同安装策略；[一键更新](../../internal/gui/assets/app.js#L2134)只发当前助手 ID，不是勾选列表。[CLI 全部更新](../../internal/cli/menu.go#L478)则把本体放在最后更新。CLI 还可能在单项远端查询无结果时[把空列表当成全部最新](../../internal/cli/menu.go#L395)。[GUI 自动检查本体](../../internal/gui/server.go#L865)在符合条件时进入 `Stage`，有可用新版就可能[下载安装包](../../internal/selfupdate/update.go#L415)，并非仅检查，也不等于已经安装。
- **源码**：[外部 npm 程序有新版](../../internal/setup/install.go#L376)时，现有路线可能保留旧版、另装托管版并改变优先顺序。单项详情已有提示；不能把这种操作在批量列表里伪装成原地更新。

**建议**：由 `setup` 共用一套简单判断，GUI 和 CLI 仅收集选择并呈现结果。安装时补缺；更新时只处理勾选项，兼容依赖不动；如果新版确实需要已取消勾选的依赖，事先标明冲突，不能悄悄勾回。若只能另装一份，应明确叫“另装并切换”，不冒充可直接更新。查新未知、已最新版、有新版分开表达。本体复用已有 [`CheckSelfUpdate`](../../internal/setup/update.go#L208)，用户点击后才 `Stage`，沿用校验和替换流程。

### 3. 只卸载本体与清空所有内容共用一条路径

| 证据 | 为什么不能直接去掉拦截 |
| --- | --- |
| [GUI 测试](../../internal/gui/server_test.go#L2026)和[引擎](../../internal/engine/flow_uninstall.go#L157) | 实测有托管组件就拒绝卸载本体。解除拦截后，旧路径仍调用完整清理。 |
| [整机清理流程](../../internal/engine/flow_uninstall.go#L127)与[最终清理](../../internal/install/uninstall.go#L364) | 先检查备份、移除程序、还原配置，再清理所有记录的 PATH、助手、依赖、档案和状态。实测备份异常能阻断旧流程。单项卸载本来就不需要做这些事。 |
| [Store 升级测试](../../internal/setup/store_test.go#L127)与[一起卸载](../../internal/setup/uninstall.go#L198) | 给已安装但无托管记录的模拟 App 升级后，测试要求写入托管标记；后续清理依据该标记选中它。证明有误纳入范围的路径，并未在真实系统上删除软件。 |
| [确认框](../../internal/gui/assets/app.js#L2499)与[请求](../../internal/gui/assets/app.js#L2564) | 界面显示位置，但只提交组件 ID；[执行层](../../internal/setup/uninstall.go#L172)重新选副本。不能证明它总是用户看到的那一份。 |

**建议**：先分开“移除本体”和“移除明确选中的程序”，再开放按钮。「一起卸载」是两者的组合，不是清空应用根目录。配置还原从所有卸载路径退出，备份校验保留给主动还原。无需额外询问配置。

只卸载本体时，仅移除其专属文件与独占 PATH；保留程序、依赖、必要的启动入口、共享路径和后续仍有用的记录。使用原有目录布局，不强制迁移。先区分下载后直接运行的 EXE 与已安装副本，不能把陌生目录当作本体目录清理。不能因为卸载不再还原配置，就顺手删除历史备份或用户档案。

来源只回答“怎么操作、能否默认列入一起清理”。新装与升级分开记，升级不改变原归属。历史 Store 记录如无法证明是新装，不默认连带删除，仍可由用户单独卸载。执行前复核确认时的路径或系统包标识；只有对象发生变化时才要求重新选择。若已装成功但[记录保存失败](../../internal/setup/store.go#L220)，要报告部分成功，不能假称已完整托管。

**一个必须验证的反例**：[Antigravity 的一种启动方式](../../internal/agents/antigravity/adapter.go#L178)依赖[本工具给子进程传入环境](../../internal/launch/launch.go#L359)。保留文件不证明离开工具后直接运行仍可用。应在隔离环境从新终端验证不同登录方式；不借卸载修改用户配置、写全局密钥或暗留常驻进程。暂没有证据证明所有模式均能独立使用，也不能据此禁止用户卸载。

## 三、职责怎么收拢，不重排目录

| 位置 | 保留的工作 | 可以合并或删除的工作 |
| --- | --- | --- |
| `catalog`、`agent`、`agents/*` | 前者定义组件和依赖，助手适配器处理真正不同的行为 | 包名、命令和目录只维护一次。现在 [catalog](../../internal/catalog/catalog.go#L289) 与 [Codex 默认值](../../internal/agents/codex/defaults.go#L18)重复，适配器又分别组装 [Meta 和 npmSpec](../../internal/agents/codex/adapter.go#L36)。优先消除重复定义，不强求所有结构体合一。 |
| `inspect`、`detect` | 本机事实、远端查新和主动体检分开调用 | 删除查新后的重复体检；不新建常驻缓存、扫描服务或 `inventory` 包。 |
| `setup`、`install`、`state` | `setup` 决定这次处理谁，`install` 执行渠道动作，`state` 保存事实 | 删除“能补缺就追新”和“更新即接管”。先用现有记录和普通函数，不把每次操作存成工作流。检查点与最终结果分开，不能把所有保存一律推到最后。 |
| `engine`、`gui`、`cli` | 协调业务、收集用户选择、显示结果 | 两个入口不各写一份更新策略。复用已有单组件探测回调，逐步退出[宽泛的 Doctor 回调](../../internal/engine/engine.go#L539)，不增加 Engine 字段。 |
| `launch`、`cfgflow`、`netprobe` | 启动、离线配置与主动网络检测继续独立 | `bfe8abd` 移除旧引导后，[启动](../../internal/launch/launch.go#L324)是 `WrapUpHints` 唯一生产调用处。核实桌面端分支后，CLI 可直接使用已有命令名，删除无人消费的收尾提示。诊断 ZIP 单独退出，不删除体检。 |

`state.Save` 有 24 处直接调用，分布在五个包，不代表 24 个缺陷。更好的审查标准是：同一操作由谁负责报告成功、哪一步失败可以重试。`c63196e` 增加一个助手改动了 45 个文件，但也同时引入新协议和安装渠道，不能把它当成目录失败的证据。

## 四、官方做法与开源反例

以下为本轮直接核对的上游文档、源码或锁定版本。在线默认分支会变化，以文件名和函数名定位。

| 来源 | 采纳什么，拒绝什么 |
| --- | --- |
| [Go 官方模块布局](https://go.dev/doc/modules/layout) | `cmd` 和 `internal` 足以组织命令与私有实现。文档没有要求一个小工具按企业框架增加目录层级。 |
| [微软 WinGet 升级文档](https://learn.microsoft.com/en-us/windows/package-manager/winget/upgrade)及 [UpgradeCommand.cpp](https://github.com/microsoft/winget-cli/blob/master/src/AppInstallerCLICore/Commands/UpgradeCommand.cpp) | 源码区分 `UpdateAllApplicable`、单项和明确多项。用户勾选的列表属于明确多项；不能直接调用全机 `upgrade --all`。适配单个支持的包即可。不把 WinGet 设为必装，也不在地区和渠道对照完成前删除现有回退。 |
| Scoop 的[应用卸载](https://github.com/ScoopInstaller/Scoop/blob/master/libexec/scoop-uninstall.ps1)与[本体卸载](https://github.com/ScoopInstaller/Scoop/blob/master/bin/uninstall.ps1) | 参考安装信息和持久数据分离；不照搬其卸载本体时卸掉全部应用的策略。我们的用户明确要求可独立离开。 |
| [Anthropic 官方安装文档](https://code.claude.com/docs/en/setup.md) | 当前 npm 安装需要 Node，但安装好的原生 `claude` 并不调用 Node。[本项目的安装下限](../../internal/catalog/catalog.go#L472)还被[启动检查](../../internal/launch/launch.go#L802)复用。按实际入口区分安装、更新和启动需求；旧 JS 和包装命令仍需验证，不能直接删 Node 或切换默认渠道。 |
| [项目已锁定的 x/sys/windows v0.30.0](https://pkg.go.dev/golang.org/x/sys/windows@v0.30.0) | 本机源码核实已有 `GetUserPreferredUILanguages`、`IsWow64Process2`、版本资源读取函数和 `VS_FIXEDFILEINFO`。可以替代三处手写 Windows 绑定，不新增依赖。保留旧系统回退、长度检查和 ARM64 判断。这是次要维护收益，不是首屏提速依据。 |

## 五、建议验证顺序

第一阶段的[工作笔记与续接卡](2026-12-13-inspection-notes.md)记录了调用关系、重复扫描和查新乱序的复现实验。实施状态以笔记为准。

1. **先做本机概览与主动体检分离。** 把上面的延迟对照改成回归测试，要求本机概览零外网请求，查新不触发第二次完整体检，查不到不能显示最新，离线能打开已有助手。只改查询，不碰磁盘布局和卸载逻辑；如信息缺失，逐项补回本地字段，保留完整体检入口。
2. **统一安装和更新的选择规则。** 用同版本不同来源、取消勾选依赖、另装副本、仅本体有更新四组样例对照 GUI 和 CLI。先统一结果，再退出旧分支；不同时更换下载渠道。
3. **分离本体、组件和配置生命周期。** 先验证现有文件与路径归属，再启用新卸载行为。用干净 VM 快照验证仅卸本体后新终端可用、一起卸载不越界、配置逐字节不变、重新打开工具仍能识别旧安装。同步修订当前仍依赖 `uninstall --all` 还原配置的[测试清理约定](../../.agents/rules/testing-hygiene.md#L15)及交付测试。验证失败恢复快照，不拿真实用户机器试错。

**验证范围**：Windows 下 8 项仓库专项测试通过（架构边界、Engine 限制、共享账号、Node 五组情形、Store 升级、版本合并、本体卸载限制、旧备份预检）。首次精简 PATH 时，两组外部 Node 用例因找不到 npm 失败；仅给临时 PATH 增加空 `npm.cmd` 供查找，执行仍由模拟器接管，随后全部通过。说明测试依赖命令可发现性，不能据此认定真实 npm 可用。另做三轮概览对照，临时文件已清理。没有执行真实安装卸载、全量测试或跨平台交付验证。
