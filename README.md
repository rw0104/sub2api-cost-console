<div align="center">

<img src="assets/cost-console-logo.png" alt="Sub2API Cost Console" width="144" />

# Sub2API Cost Console

**把 AI 账号、调用成本和日常运维，放在一个 Windows 桌面窗口里。**

[![Windows](https://img.shields.io/badge/Windows-10%2F11_x64-0078D4?logo=windows)](https://github.com/rw0104/sub2api-cost-console/releases/latest)
[![Release](https://img.shields.io/github/v/release/rw0104/sub2api-cost-console?label=最新版本)](https://github.com/rw0104/sub2api-cost-console/releases/latest)
[![License](https://img.shields.io/badge/License-LGPL--3.0--or--later-blue)](LICENSE)

[下载 Windows 版](https://github.com/rw0104/sub2api-cost-console/releases/latest) · [开始使用](#getting-started) · [完整功能](#features) · [插件与开发者](#plugin-development) · [常见问题](#faq) · [用户交流群](#community) · [反馈问题](https://github.com/rw0104/sub2api-cost-console/issues)

</div>

当你同时使用几个 AI 账号、几家 API 服务，最难掌握的往往是每天的实际情况：哪个账号还能用，今天的调用花了多少，买来的订阅有没有用起来，某个渠道为什么突然变慢。

**Sub2API Cost Console 是面向这些日常问题的桌面成本运营工具。** 它把 Sub2API 的账号管理和调用记录，与采购成本、号池统计、模型核对、客户端启动整合在一起。你可以在这里查看整体情况，找到需要处理的账号，也可以把已经配置好的接口接到自己的编程工具里。

本项目是基于 [Sub2API](https://github.com/Wei-Shaw/sub2api) 的社区衍生项目，由本仓库独立维护。桌面安装包、成本功能与更新通道均来自 **rw0104/sub2api-cost-console**；上游项目为它提供网关与管理能力。

**桌面 v0.4.18 内置 Sub2API v0.2.33 和宿主扩展 1.3.37，继续兼容 Codex 0.180.0。** 此次更新修复 8K 图片用量写入、OpenAI 零出图计费和流式切号问题。升级前请备份数据库，并检查风控计次和搜索并发设置。

在「账号管理」中编辑 OpenAI 账号，获取官方模型目录。确认其中有 `gpt-6.3-astra` 后再保存映射，并检查分组和渠道是否放行该模型。生成 Codex 配置时，若上游目录包含 6.3 Astra，会优先选用它。上游目录暂时不可用时，控制台仍可显示本地模型列表。已有配置保持不变。[v0.4.18 更新说明](frontend/DESKTOP_RELEASE_NOTES.md)

在「账号管理 → 更多操作 → 导入」中选择 Antigravity-Manager，先预览，再验证并手动启用账号。用量栏展示各模型和共享窗口的剩余额度。配额保护默认关闭，可先观察阈值对调度的影响。

v0.4.9 已支持 GPT-6.2 Sol 和 Astra，补齐 Codex WebSocket 消息上限与子代理请求头。编辑 OpenAI 账号时可获取该账号的官方模型目录，将确认可用的模型补到草稿后保存。渠道可设置 Ultra Fast 倍率；账号用量分别展示用户扣款和账号成本。

v0.4.7 起提供的功能包括：

- 增加默认关闭的 OAuth 管理 MCP、授权确认/撤销与细粒度权限，配置公开 HTTPS 地址后可用于授权运维查询。[管理 MCP 使用说明](docs/mcp.md)。
- 补齐 Responses 的空 instructions、非流式终态、WebSocket 逐轮首响和安全重放，加入请求体预算及有界断开排空。
- 跟进 GPT Image 2.6 原生图片和尺寸路由；Terra 的 Codex 目录使用 500k 默认/872k 最大窗口，API 上限与订阅计费继续按独立合同处理。
- 配额刷新不覆盖新 429，等待名额后重新校验账号与模型；重置卡已兑换但恢复未确认时明确提示，避免重复兑换。
- 显示 ChatGPT/Codex 实际安装版本、来源和发行通道；配置导出统一使用 `sub2api` provider、Sol 默认模型和模型目录。
- 增加不含正文的 HTTP 体积/传输尝试诊断，并明确本地成本数据尚未与 OpenAI 官方组织账单对账。

gpt-6.1-sol 的 Ultrafast 继续按 6 倍标准价计算，成本算法 1.7.0 保留以下行为：

- Spark 影子账号不再重复计入母账号的订阅费。
- 前后端对成本档案的拼写统一处理。
- 单条损坏的成本档案不再让号池经济面板整体报错。
- 本月开始计费、之后已删除的按日、按周或按小时付费账号，按已付周期数计入本月采购。
- 汇率回退时，数据标为“部分可用”。
- 号池预测：
  - 至少参考最近 1 小时的采样；
  - 剔除超过 30 分钟的采样中断；
  - 稳定采样不足 15 分钟时只显示实测速率，不输出剩余产出预测。

v0.4.5 的上游 v0.2.19 同步、Codex 0.162+ 基础提示词对齐、冷模型目录缓存修复、官方模型补齐、GPT-6.1 Terra 支持、作用域管理员 API Key 和 Codex `env_key` 接入方式继续保留。

管理员可以安装、配置、启停和卸载插件。开发者可以使用公开 SDK 自行编译、签名和分发。[查看开发指南](docs/PLUGIN_DEVELOPMENT.md)，或从 [v0.4.18 发布页](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.18) 下载配套 SDK 与示例。

作用域管理员 API Key 的权限目录、响应边界、轮换、IP 限制和 Codex 导入方式见 [管理员 API Key 文档](docs/admin-api-keys.md)。

## 你可以用它做什么

- **每天看一眼运行情况。** 查看可用账号、请求量、调用成本、计费产出和延迟，发现异常后继续查看具体账号或请求。
- **把订阅和按量 API 的账分清楚。** 买账号的费用、每次调用的费用、对外计费的金额各自记录，方便按自己的真实账单核算。
- **比较账号和渠道。** 将账号放在同一张表里，按可用性、产出、请求量或成本排序，再决定下一步怎么调整。
- **了解一个号池的投入与使用情况。** 看看哪些账号已经产生调用、当前采购费率是多少、历史损失有没有被计入。
- **检查模型调用经过了哪里。** 同时查看你请求的模型、网关发往上游的模型，以及上游响应中声明的模型。
- **少重复配置几次客户端。** 选择 API Key 和模型后生成接入配置，并从桌面启动已经安装的 Codex CLI、Claude Code 等工具。
- **按需要扩展请求处理。** 安装第三方插件，设置独立配置、账号/用户/分组范围和灰度；不再使用时可以停用或卸载。


无论是自己用几个账号，还是帮小团队维护一批上游，都可以从最简单的“接入一个账号、跑通一次调用”开始，再逐步用到成本和运维功能。

<a id="getting-started"></a>

## 开始使用

### 1. 下载并安装

前往 [最新版本下载页](https://github.com/rw0104/sub2api-cost-console/releases/latest)，在附件中下载名称以 **`_x64-setup.exe`** 结尾的安装包，按照安装向导完成安装。

普通用户选择这个安装包即可。下载页里的源代码压缩包、签名文件和校验文件主要用于开发或核验，不需要逐个安装。

当前正式桌面包面向 **Windows 10 / 11 的 x64 电脑**。安装包已包含桌面界面和兼容的 Sub2API 内核，无需自己编译 Go、Rust 或前端代码。界面运行依赖 Microsoft Edge WebView2；如果安装或启动时提示缺少该组件，请按提示补齐。

### 2. 准备保存数据的环境

账号、配置和调用历史需要数据库保存，服务运行还需要缓存。首次打开时，向导会检查环境，并提供两种方式：

| 你的情况 | 选择方式 | 接下来会发生什么 |
| --- | --- | --- |
| 想在这台电脑上新建一套环境，已经安装并启动 Docker | **快速安装** | 程序创建 PostgreSQL 和 Valkey 服务，生成连接密码，并衔接后续初始化 |
| 已有数据库，放在本机、NAS、服务器或云端 | **高级连接** | 填写现有 PostgreSQL 与 Redis / Valkey 的地址和凭据，再测试连接 |

**快速安装需要一个已经运行的 Docker 引擎。** 它会帮你准备数据库和缓存，不会代替你安装 Docker。第一次需要下载相关组件，耗时取决于网络情况。

高级连接支持 PostgreSQL 15+ 和 Redis 7+ / 兼容的 Valkey 服务。已有环境的用户可以直接填写连接信息，不必再建一套数据库。

### 3. 完成初始化并登录

按照向导完成连接测试，创建管理员账号，然后登录。

桌面程序默认使用本机 `127.0.0.1:18765` 上的服务；没有现有可用服务时，会启动安装包内置的受管内核。启动页会显示当前连接方式和状态。如果没有成功进入界面，也能在这里看到原因并重试。

### 4. 接入第一个上游账号

进入 **「上游排行」→「新增上游」**，或点击顶部 **「账号管理」** 直接进入账号列表。

按你实际使用的服务添加账号：支持的平台可通过 OAuth 授权，按量服务可填写 API Key；使用中转服务时，填写对应的接口地址和凭据。再将账号分配到适合的分组，检查状态是否可用。

如果是购买的订阅账号，顺手打开它的成本配置，填写实际采购金额、币种和计费周期。这样后面的成本面板才更接近你的实际情况。

### 5. 跑通一次调用

进入 **「API 接入」**，创建或选择一个启用中的 API Key，选择客户端，然后点击 **「测试本地接口」** 获取可用模型。

选择模型后，可以复制接入配置，或直接启动支持的本机客户端。完成一次正常调用，再回到资产总览，就能逐步看到请求、Token 和成本记录。

这里有两个不同的检查：**“测试本地接口”只读取模型清单，不发起模型推理；账号上的真实连接探测会发送一条最小请求，可能产生少量调用费用。** 刚接入的环境没有历史数据是正常的，无需为了让图表有数字反复探测。

<a id="features"></a>

## 完整功能

日常操作主要集中在四个工作区：**资产总览、上游排行、渠道号池、API 接入**。顶部「账号管理」直接进入账号列表，也可以从管理界面的导航进入分组、代理、用量或系统设置。

### 资产总览：先了解今天的整体情况

打开总览，就可以看到当前可调度的账号数量、请求情况、质量指标，以及所选时间范围内的计费产出和账号调用成本。

财务趋势图把**用户计费产出、上游账号成本和调用贡献**放在同一时间轴上，方便观察变化。固定账号采购、当期新增采购和账号资产损失也有各自的展示位置，你可以从总览继续判断是哪一部分发生了变化。

观察范围可以选择当天，也可以切换到最近 1 分钟、5 分钟、30 分钟、1 小时、6 小时、24 小时、7 天或 1 个月。自动刷新支持 5、10、15、30 秒，也可以暂停，停下来查看某一组数据。

平时看总览即可。需要排查时，再点 **「展开诊断数据」**，查看请求质量、账号健康、首个 Token 等待时间、Token 与缓存、模型贡献和路由明细，避免一打开就被大量统计淹没。

### 上游排行：找到值得关注的账号

账号多了以后，逐个打开详情会很费时间。上游排行把日常巡检需要的信息集中在一张表里：

- 账号名称、所属平台、分组和备注。
- 当前调度状态、优先级，以及内核提供的账号评分。
- 上游能够提供的额度窗口、使用比例与重置时间。
- 加入时间、采购费率、累计采购成本和已确认的损失。
- 当天账号调用成本、用户计费产出、请求量和 Token。
- 真实连接探测结果与完整测试耗时。

你可以按平台筛选，搜索账号、分组或备注，再按综合评分、可用性、产出、请求量或成本排序。排行会区分是否已有请求、探测或异常证据；没有足够信息的账号不会凭空获得一个可信名次。

在这里既能单独调整采购成本，也能选择一批账号，统一保存成本档案。导入导出、授权、编辑和更多账号操作，则可以继续进入账号管理页面完成。

**额度信息取决于上游是否提供。** 某个账号没有显示余额或使用窗口，可能是还没有收到可用数据；不要仅凭一个空白格判断它已经用完。

### 成本档案：按自己的账单来算

买来的账号和按 Token 付费的 API，费用结构不同。控制台会按账号类型区分处理。

**订阅或固定采购账号**可以填写采购金额，选择人民币或美元，以及每小时、每日、每周、每月或一次性的计费方式。默认从账号加入时开始计算，也可以设定较晚的起算时间。

例如，你购买了一个月费账号，填入实际支付金额后，控制台会把这笔费用折算到使用时间里。月费按 **730 小时**计算；一次性费用则在起算时全额计入，不会一直重复产生小时费用。

部分账号能根据套餐得到默认成本，界面会标明这是估算。优惠价、年付价格、渠道报价与默认套餐价可能不同，**请用自己的实际账单覆盖默认值**。填得越准确，后面的采购成本和号池分析越有参考价值。

**按量 API 账号**通常不需要填写固定采购金额。调用成本根据请求用量、模型或渠道价格和账号倍率计算。如果另外支付了月租、手续费或专线费，也可以添加固定附加成本，与调用费用一起观察。

人民币和美元会保留各自的金额含义；需要折算时，页面会显示参考汇率及其来源。这里的换算用于观察成本，并不代表银行实际结算汇率。

### 渠道号池：看清一批账号的投入和产出

渠道号池适合把同一平台的一批账号放在一起看。你可以了解当前有多少账号、多少已经产生请求、哪些处于限流或错误状态，以及它们累计产生了多少调用和计费产出。

号池还会展示采购费率、经济成本、封禁净损失，以及每 1 美元计费产出对应的采购经济成本，方便比较不同账号组合的使用情况。

在有足够稳定采样时，面板会提供产出速率和当日剩余产出的预测，并标明数据完整度。账号成员变化或样本不足时，预测需要重新积累；部分分组没有独立预测数据时会直接显示无数据。

**预测是根据近期使用情况作出的推算，不是账号剩余额度，也不是收益承诺。** 用它观察趋势会更合适，不宜当成已经发生的收入。

当前号池只展示仍然存在的账号，但历史调用和已经确认的资产损失会继续保留，避免删掉一个账号就让过去的投入消失。

### 损失账本：让失效、退款和恢复都有记录

采购账号出现临时限流、网络错误或授权刷新问题时，并不一定意味着这笔采购已经损失。控制台会将运行异常和已确认的终局失效分开处理。

只有被确认无法自动恢复的采购账号失效，才会按对应规则计入损失。损失关注的是当前已付周期里尚未摊销、又无法退款的部分，相关事件会保留发生时的账号和成本信息。

退款和恢复冲销也有对应记录，不会靠直接清零来抹掉过去的变化。删除账号后，已确认损失仍会留在历史账本和相关经济统计中。

这样，你看到的既有当前还能使用的账号，也有过去付出过的成本。

### 模型成本与核对：了解每一次调用的去向

一个客户端请求的模型名，可能经过分组或渠道映射后再发送给上游。模型核对把这条路径分开呈现：

| 页面里的模型 | 表示什么 |
| --- | --- |
| 用户请求模型 | 客户端最初选择的模型 |
| 实际发往上游模型 | 网关经过映射后发送给上游的模型 |
| 上游响应声明模型 | 上游返回结果时，在响应中声明的模型 |

你可以按时间、账号和模型审计状态筛选，查看一致、不一致及未观测的请求，并继续展开渠道、账号、分组、接口、Token、缓存和成本明细。

模型成本统计会分别汇总所选时间里的实际调用，所以即使当前账号池换了平台，之前调用过的模型仍然可能出现在历史里。这样的记录有助于回看过去，不会随着账号变化而重新改写。

这里也有一个边界：**上游响应中的模型名称是对方的声明，不能单凭它证明底层模型身份。** 不一致记录是进一步核查的线索；没有声明时会显示未观测，不会被自动算成“验证一致”。

价格目录可以手动同步。更新后的价格用于后续请求，历史成本尽量保留当时的请求快照；缺少账号成本快照、需要回退到标准价的旧记录，会明确标记为估算。

### API 接入：把账号用到自己的工具里

在 API 接入中心，你可以选择启用中的 API Key、读取当前可用模型、复制网关地址，并生成对应客户端的配置。

桌面默认提供的本地接口地址是 **`http://127.0.0.1:18765/v1`**。界面会区分本地接口响应时间、上游首个 Token 等待时间和上游总耗时，帮助判断慢在连接、排队还是模型响应阶段。

接入与启动支持如下：

| 客户端或使用方式 | 控制台可以帮你完成 |
| --- | --- |
| Codex CLI | 生成 Windows 或 macOS 的配置和密钥命令，检查 CLI 版本，并在所选工作目录启动 |
| Claude Code | 准备连接所需的环境配置，检查并启动本机客户端 |
| OpenCode | 生成配置，检查并启动本机客户端 |
| Cursor | 提供兼容接口配置；原生启动入口对应 Cursor Agent |
| Grok CLI | 提供环境配置，检查并启动本机客户端 |
| Cline | 提供兼容接口配置，复制后在客户端中设置 |
| Python、Node.js、curl / SDK | 提供可复制的接入示例，方便接入自己的脚本或工具 |
| ChatGPT Desktop / Codex 桌面版 | 检查并打开已安装的 Windows 或 macOS 应用，显示桌面版本与安装来源 |

使用原生启动功能前，需要先安装对应客户端。工作目录可以浏览选择，也可以手动填写；有效目录和客户端路径会在本机记住，减少重复操作。

对支持接入的命令行客户端，控制台会把 API Key 和连接配置传给新启动的进程，不接管已有账号配置文件。Claude Code 首次进入某个目录时可能要求确认目录信任，在它自己的窗口完成即可。

**ChatGPT / Codex 桌面应用使用自己的登录状态。** 要在终端中通过 Sub2API 运行 Codex，请选择 **Codex CLI**。手动配置时，选择目标系统并复制配置，然后在 PowerShell（Windows）或终端（macOS）中运行复制的密钥命令，再启动 CLI。

### 数据来源与历史：知道数字从哪里来

点击工具栏的 **「数据治理」**，可以看到各项数据来源是否可用、最近一次成功读取时间，以及缺少数据的原因。

控制台会尽量保留最近成功的结果。某次刷新失败时，已有数据会标成旧数据；首次读取就失败的项目会显示无数据，避免把网络问题误看成没有成本。

| 你看到的状态 | 可以怎样理解 |
| --- | --- |
| 0 | 查询成功，在这段时间里确实没有相应金额或次数 |
| 无数据 | 当前没有取得可用结果，需要查看来源状态 |
| 无样本 | 还没有足够的延迟等观测值 |
| 估算 | 使用了默认价格、回退数据或配置推算 |
| 旧数据 | 保留的是上次成功读取的结果 |

“当天”按你设备的自然日计算，跨日后开始新的一天；“最近 24 小时”则一直向前滚动。采购累计和损失账本不随当天统计一起归零。

需要查账时，可以进入用量记录，按条件筛选并导出 Excel。历史清理有独立入口；用于趋势预测的经济样本与实际调用记录也分开管理，不能把清理某类样本理解为清空全部账本。

### 保留完整的 Sub2API 管理入口

点击 **「账号管理」** 进入管理界面后，还可以从导航使用内核提供的其他管理功能，包括：

- 账号的新增、授权、编辑、导入导出和分组安排。
- API Key、用户、分组及访问额度管理。
- 渠道、模型映射、自定义价格与代理配置。
- 用量记录、请求与错误监控、系统日志和审计记录。
- 根据环境启用的订阅、订单、兑换码、公告、图片任务等功能。

上游接入包含 OpenAI / Codex、Claude、Gemini、Grok 等平台，也能通过相应兼容接口接入 DeepSeek、Kimi、智谱、MiniMax 等服务。具体可用模型、图片能力、授权方式和额度信息，取决于你的账号、分组配置以及服务提供方。

部分管理入口需要管理员权限或在设置中启用。日常自用时，可以先完成账号、分组和 API Key 的配置，其余功能按需要使用。

<a id="plugin-development"></a>

## 插件与开发者

从 **v0.3.0 / 内核 0.2.5 / 扩展 1.3.0** 开始，正式版提供插件管理和 v2 SDK，并包含上游通用插件宿主服务。开发插件不需要修改或重新编译桌面程序；插件的静态配置页通过宿主 UI Bridge 加载。

| 你想做什么 | 从这里开始 |
| --- | --- |
| 开发第一个插件 | [插件开发指南](docs/PLUGIN_DEVELOPMENT.md)：编译、签名、公钥配置、安装、调试和分发 |
| 下载可以直接编译的 SDK 与示例 | [v0.4.18 开发包](https://github.com/rw0104/sub2api-cost-console/releases/download/v0.4.18/sub2api-plugin-devkit-v0.4.18.zip)含 SDK、proto、清单 Schema、示例 UI、打包器及依赖源码 |
| 限制生成参数或执行请求准入 | [v2 请求预处理示例](backend/pkg/pluginapi/examples/preprocess/README.md) |
| 自行实现 OpenAI OAuth HTTP/TLS 传输 | [v2 保护传输接口](backend/pkg/pluginapi/docs/protection-transport.md) |
| 添加配置界面或调用宿主服务 | [UI Bridge](backend/pkg/pluginapi/docs/ui-bridge.md)、[Host API](backend/pkg/pluginapi/docs/host-api.md) |

普通用户只需要开发者提供的**已编译 `.s2plugin` 安装包**：导入后，首次遇到发布者时会显示插件权限和签名信息，确认信任后即可安装，再按需配置并启用。同一发布者后续无需重复确认，不需要 Go、SDK 或手动修改公钥配置。SDK ZIP 是给开发者的源码资料，不能作为插件导入。

开发者的流程是：**下载开发包 → 修改公开示例 → 编译自己的二进制 → 用自己的发布者密钥签名 → 分发 `.s2plugin`**。打包器会把公钥附在签名元数据中，私钥仍由开发者自己保管；不需要项目维护者代开发或代签名。宿主先验证签名和文件，再由安装者确认来源，不会自动信任包内任意公钥。

管理员在「系统设置」中显示「插件管理」菜单后，可以上传 `.s2plugin`，打开配置页，再选择路由范围并启用。安装后默认停用；**停用保留安装和配置，卸载移除该插件及其配置/历史**。升级支持保留最近 5 个版本快照，回滚窗口为 24 小时。

目前公开能力包括 v2 请求预处理、v2 OpenAI OAuth 保护传输以及兼容的 v1 OAuth 传输。新 Provider、任意响应改写、后台任务尚未开放；同一能力的请求只选中首个匹配插件。具体权限、修改白名单、容器边界和故障行为见开发指南。

## 第一次看成本面板，先分清这几笔钱

| 名称 | 它回答的问题 |
| --- | --- |
| 用户 API 计费产出 | 这些请求按本站计费规则记了多少金额？ |
| 上游账号调用成本 | 这些调用按账号价格与倍率计算，消耗了多少成本？ |
| API 调用毛利 | 计费产出减去上游账号调用成本，还剩多少？ |
| 账号采购投入 | 为取得账号使用权，投入了多少固定采购费用？ |
| 账号资产损失 | 账号终局失效后，有多少未消耗的采购价值确认损失？ |

例如，一段时间里计费产出为 **10 美元**，账号调用成本为 **6 美元**，页面上的 API 调用毛利就是 **4 美元**。如果另外购买了订阅账号，这部分采购和可能发生的损失仍需单独考虑，不能把 4 美元直接当成最终利润。

同样，**“计费产出”不等于已经收到的现金**。它描述的是请求的计费金额；自己使用时，也可以把它看作按当前规则记录的调用价值，而不是实际卖出了这么多钱。

<a id="updates"></a>

## 更新与日常使用

桌面 v0.3.7 使用上游 v0.2.8 兼容内核和持久化加密密钥，插件设置保存后可跨重启读取。桌面或兼容内核升级后的首次启动会停用旧插件一次并保留配置，请确认后重新启用；普通重启不重复停用。旧密钥丢失时，停用插件、重新填写配置，在宿主界面确认备份旧密文后保存；无需重新打包或更换原有 `.s2plugin`。导入提示不认识 `failure_mode` 时，请检查实际连接的服务是否为本项目的 v2 兼容内核。

### 桌面和内核可以分别更新

打开 **「版本与更新」**，可以查看桌面版本、兼容内核、成本扩展和成本算法，也可以手动点击「检查全部更新」。程序启动后会检查更新，运行期间也会定期检查。

桌面整包更新包含界面和桌面功能；独立内核更新主要更新本地网关与兼容能力。上游发布新版本后，本项目会先构建并验证保留成本扩展的兼容内核，通过后才提供给客户端。

发现新的兼容内核时，程序会自动下载并校验。准备完成后，你可以选择立即重启启用，也可以等下一次正常启动。上游已经更新、兼容版本还在验证时，面板会说明等待状态。

桌面安装包通过更新签名验证；兼容内核会核对版本、身份、必需能力和文件校验值。新内核首次启动健康检查失败时会尝试恢复上一版，有可用历史版本时也提供内核回滚入口。

重启启用更新会影响正在使用本地网关的请求，适合在手头任务结束后进行。

### 关掉窗口后，程序会留在托盘

点击关闭或最小化时，程序会隐藏到 Windows 系统托盘，方便继续保持本地服务运行。点击托盘图标可以回到主窗口；需要完全停止时，在托盘菜单里选择 **「退出 Sub2API」**。

重复打开程序会唤回已有窗口，不会再创建一份桌面实例。正常退出或桌面异常结束后，受管内核进程也会被清理。

完全退出后，依赖程序受管内核的本地客户端将无法继续通过它发送请求。

### 几个常用快捷键

| 快捷键 | 操作 |
| --- | --- |
| `Ctrl + 1 / 2 / 3 / 4` | 切换资产总览、上游排行、渠道号池、API 接入 |
| `Ctrl + R` | 刷新成本中心数据 |
| `F11` | 切换全屏 |
| `Esc` | 关闭正在打开的成本配置面板 |

## 数据保存在哪里

桌面配置与受管内核文件保存在 Windows 用户应用数据目录，通常位于 **`%APPDATA%\com.sub2api.cost-console`**。启动页会显示实际使用的后端数据目录。

账号、调用记录等业务数据保存在你连接的 PostgreSQL 中。使用快速安装时，数据库内容放在 Docker 的持久化数据卷里；使用高级连接时，则保存在你提供的数据库中。

**备份时需要同时考虑桌面配置和数据库。** 只复制安装目录，并不等于备份了账号和历史用量；删除数据库或 Docker 数据卷也不等于普通卸载。涉及数据库迁移的更新，回滚内核文件不会自动撤销数据库变化。

模型请求仍会发送到你配置的上游服务。桌面运行在本机，并不意味着模型也在本机离线运行。账号导出、配置文件和反馈截图可能包含凭据，分享前请隐藏 API Key、Token、密码等信息。

<a id="faq"></a>

## 常见问题

### 安装后就能直接使用 AI 吗？

你还需要可用的上游账号或 API Key，以及初始化所需的数据库和缓存。控制台负责管理、接入和统计，不附送模型额度或付费订阅。

### 一定要安装 Docker 吗？

使用「快速安装」时需要。如果已经有 PostgreSQL 和 Redis / Valkey，可以选择「高级连接」，Docker 就不是必需条件。

### 仪表盘提示登录失效或加载失败怎么办？

登录凭据失效且无法刷新时，客户端会清除旧的登录状态并返回登录页，请重新登录。多个请求同时失败时，登录失效提示与登录页跳转只触发一次；网络中断或刷新服务暂时不可用时保留会话，恢复连接后可重试。

### 一直停留在启动页怎么办？

如果提示 Docker 尚未启动，请打开 Docker Desktop 并等待引擎就绪。应用会检查并恢复已有的本产品数据容器，服务就绪后自动继续启动；也可以点击 **「重新检测并启动」**，无需退出整个程序。等待期间不会反复创建内核进程。

如果使用高级连接，请检查所配置的 PostgreSQL、Redis / Valkey 地址、端口和连接权限；也要留意 `18765` 端口是否被其他程序占用。完整错误日志在 **「查看技术详情」** 中，恢复操作不会重建数据库或重置密码。

### 明明添加了账号，为什么模型列表还是空的？

先确认账号可用，并已分配到相应分组，再检查 API Key 绑定的分组。模型列表受这些设置影响，也需要上游账号具有实际访问权限。完成配置后，回到 API 接入中心重新测试。

### 成本与我的采购账单对不上，应该改哪里？

先看账号是否正在使用默认套餐价。打开成本配置，填入真实采购金额、币种、周期和起算时间；按量 API 还需要核对账号倍率与渠道价格。随后确认自己比较的是调用成本、采购累计还是资产损失，以及时间范围是否一致。

### 为什么有些模型显示“未观测”，或与请求模型不同？

模型映射会让请求模型与实际发往上游模型不同；上游也可能没有返回模型声明。打开路由明细分别看这三项，结合自己的分组和渠道设置判断。“未观测”表示信息不足，不能据此确认一致或替换。

### 测试接口很快，实际回答却很慢？

读取本地模型清单和等待上游生成回答是两件事。继续查看首个 Token 等待时间、总耗时、账号状态和错误记录，才能分清上游排队、代理连接、切换账号或生成速度的影响。

### 为什么删掉账号后，历史里还有它的成本？

因为这些调用和已确认损失曾经发生过。当前账号池会移除它，历史记录仍然保留，方便核对过去的投入与使用情况。

### 点了关闭，客户端为什么还能调用？

关闭按钮会把程序收进托盘，受管内核继续运行。需要停止时，请使用托盘里的「退出 Sub2API」。

### 更新失败会清空数据吗？

下载或校验失败本身不会清空业务数据，可以先继续使用当前版本，再检查网络与更新提示。数据库连接故障和新版本迁移问题需要根据具体错误处理；如需恢复数据，仍应使用事先保留的数据库备份。

### 有 macOS 或 Linux 桌面版吗？

本项目的桌面安装包适用于 Windows x64。macOS 和 Linux 用户可下载对应操作系统和处理器架构的后端服务压缩包，通过浏览器访问。macOS 上从源码运行控制台时也可以使用本机 Codex 启动器。

## 版本说明与反馈

桌面 v0.4.18 内置兼容内核 **v0.2.33**、宿主扩展 **1.3.37** 和成本算法 **1.7.0**。内核可独立更新，已安装版本见「版本与更新」。[v0.4.18 发布页](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.18)

- [下载最新桌面版](https://github.com/rw0104/sub2api-cost-console/releases/latest)
- [查看更新记录](https://github.com/rw0104/sub2api-cost-console/releases)
- [提交问题或功能建议](https://github.com/rw0104/sub2api-cost-console/issues)

反馈时，带上桌面与内核版本、出问题前的操作、报错内容和脱敏截图，会更容易复现。成本问题还可以补充观察时间范围和账号计费方式，无需提供真实密钥。

<a id="community"></a>

## 用户交流群

欢迎加入 **Sub2API Cost Console QQ 用户交流群**，交流安装使用、账号管理、插件配置和日常运维经验。

**QQ群号：960663114**。使用 QQ 扫描下方二维码加入，也可以按群号搜索；点击图片可查看原图。

<a href="assets/qq-community-qrcode.jpg"><img src="assets/qq-community-qrcode.jpg" alt="Sub2API Cost Console QQ 用户交流群二维码，群号 960663114" width="320" /></a>

需要持续跟进的错误或功能建议，也欢迎提交到 [GitHub Issues](https://github.com/rw0104/sub2api-cost-console/issues)。

## 致谢与许可

感谢 [Sub2API](https://github.com/Wei-Shaw/sub2api) 的作者及贡献者。本项目在其基础上增加桌面体验、成本分析和相关运维能力，独立维护这些改动，不代表上游官方桌面产品，也不代表上游与本项目之间存在赞助或背书关系。

项目遵循 [LGPL-3.0-or-later 许可证](LICENSE)，保留原项目和第三方组件的版权及许可声明。详细归属说明见 [NOTICE.md](NOTICE.md)。

## TypeSafe / Jev Support

Sub2API supports TypeSafe and Ollama Cloud API-key accounts through the native, non-streaming System One protocol.

- Platforms: `typesafe` and `ollama_cloud`; account type: API Key
- Default upstream: `https://api.typesafe.ai` for TypeSafe; Ollama Cloud accounts use their configured Ollama Cloud upstream
- Public endpoint: `POST /v1/systemone`, the native System One protocol endpoint; it is not limited to a single model name
- Models: for TypeSafe accounts, public models are the keys of `credentials.model_mapping` (an empty mapping defaults to `jev-latest`, which `/v1/models` also returns for TypeSafe groups). This allows e.g. `jev-1.16.0` as a public model, or mapping `jev-latest` → `jev-1.16.0`.
- Ollama Cloud API-key accounts can also serve `/v1/systemone` for models declared via `model_mapping` keys or `extra.allowed_models` (for example the System One model `clef-2`).
- Models must be priceable (base, group, or channel pricing); unpriced models are rejected with HTTP `400` before any upstream call.
- Questions: `noul`, `choice`, and `score`

Requests and successful responses retain the native System One JSON structure. This endpoint is not compatible with Chat Completions, Responses, Anthropic Messages, or streaming clients.

Question validation follows the TypeSafe OpenAPI wire schema (also used by SDK v0.5.7). `instructions` may be omitted or `null` for all question types. Noul `criteria` may be omitted or `null`; its `true`/`false` descriptions and Choice descriptions accept strings, objects, arrays, or `null`. Score `criteria` must be a non-empty array of string, object, or array descriptions; a single level is valid. SDK integer-keyed Score maps are normalized to arrays by the SDK before sending.

```bash
curl https://your-sub2api.example.com/v1/systemone \
  -H 'Authorization: Bearer sk-your-sub2api-key' \
  -H 'Content-Type: application/json' \
  --data '{"model":"jev-latest","state":"Text to evaluate","questions":{"safety":{"type":"noul","instructions":"Evaluate whether the text is unsafe"}}}'
```

The built-in price for `jev-latest`, versioned `jev-*` IDs (for example `jev-1.16.0`, `jev-1.14.0`, `jev-1.13.0`), and the `jev-preview` alias is the standard `$0.042` per million input tokens, with `$0` for output tokens; Clef and Clef-2 are `$0.24` per million input tokens, with output free. Base (LiteLLM/fallback), group, or channel pricing can override these prices. Models without pricing on the billing resolution chain are rejected with HTTP `400` before any upstream call. Credential, billing, permission, rate-limit, overload, server, and network failures (`401`, `402`, `403`, `429`, `529`, `5xx`, transport errors) use the existing account error policy (including custom error codes and temporary-unschedulable rules) and fail over to another account; request errors (`400`, `413`, and `422`) are returned without retrying another account and never change account state. TypeSafe groups (and Composite requests routed to TypeSafe) reject Messages, Chat Completions, Responses, and count_tokens requests with `404`.

---

## Antigravity Support

The v0.2.12 core also includes Antigravity accounts with dedicated Claude and Gemini endpoints:

| Endpoint | Model |
| --- | --- |
| `/antigravity/v1/messages` | Claude |
| `/antigravity/v1beta/` | Gemini |

Antigravity accounts can optionally participate in hybrid scheduling through the general Claude and Gemini endpoints. Keep Anthropic Claude and Antigravity Claude accounts in separate groups when a conversation must remain on one provider.

See [Codex image endpoints](docs/OPENAI_IMAGES_CODEX.md) for native image routes, output formats, and fallback behavior.
