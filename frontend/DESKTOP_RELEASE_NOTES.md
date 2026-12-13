# Sub2API Cost Console v0.4.16

## 主要更新

- 兼容内核升级至 [Sub2API v0.2.29](https://github.com/Wei-Shaw/sub2api/releases/tag/v0.2.29)，包含 v0.2.28 的更新。新增 Ollama Cloud 账号、模型和用量展示，支持在渠道监控中配置该平台。
- 综合分组可让多个平台共同提供同一个公开模型。显式路由优先，账号精确映射优先于通配映射。升级后建议检查跨平台同名模型的可用账号和渠道定价。
- OpenAI 账号新增服务档位计费配置，自动重置额度可选择触发窗口。使用模型映射或透传时，调度按照实际转发模型判断冷却状态。
- GPT-6.3 Astra 支持日期快照与 Persistent 推理策略。上游模型目录不可用时可展示本地清单。生成 Codex 配置时，控制台会区分上游发现与本地回退，避免误判账号权限。

## 当前兼容内核

| 组件 | 版本 |
| --- | --- |
| Windows x64 桌面安装包 | 0.4.16 |
| 兼容内核 | `v0.2.29` |
| 上游源码 | `b0d97176144fddc6e860a011bb43e10397650165` |
| 宿主扩展 | 1.3.35 |
| 成本算法 | 1.7.0 |

## 技术变更

- 保留 Codex 0.177.3 的请求头兼容处理。启用 Zstd 压缩后，先执行插件预处理、请求头观察和保护传输，再对宿主直接发送的适用 Responses 请求压缩。请求诊断记录压缩后的发送长度。
- Antigravity 账号启用检查与综合分组的候选池、模型归属和混合调度设置保持一致。访问令牌轮换后，旧的配额缓存不再复用。上游返回的重试等待时间会参与调度。
- 稳定内核保留七项必需能力，包含 `antigravity.native_manager.v1`、插件 V1/V2 兼容、OAuth 保护传输和请求头观察。插件开发包随本版更新。

## 升级行为

Windows 10 / 11 x64 用户可在「版本与更新」中升级，或退出控制台后运行 [v0.4.16 安装器](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.16)。Windows 原生一键启动沿用「API 接入中心」选定的应用或 CLI。只更新兼容内核时，客户端可从[稳定通道](https://github.com/rw0104/sub2api-cost-console/releases/tag/core-stable)获取 v0.2.29。

升级前请备份数据库。首次运行新内核会应用 `243_ollama_cloud_channel_monitor_provider.sql`，扩展渠道监控和请求模板支持的平台范围。桌面首次启动新版本时会停用已安装插件并保留配置，确认兼容后可重新启用。

## 验证结果

回归覆盖 GPT-6.3 模型与推理策略、跨平台路由、Antigravity 验证及重试计费、插件升级回滚和停用回退。验证使用受控测试数据，供应商账号权限与额度以实际返回为准。详见[本版构建与测试记录](https://github.com/rw0104/sub2api-cost-console/actions?query=branch%3Av0.4.16)。

## 回滚说明

如需回退到 [v0.4.15](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.15)，请先停用旧内核不支持的 Ollama Cloud 账号与监控任务，检查跨平台同名模型的路由，等待在途请求结束并备份数据库。退出控制台后安装旧版，核实实际运行的兼容内核、插件状态和计费配置。

QQ 用户交流群 **960663114**。[插件开发指南](https://github.com/rw0104/sub2api-cost-console/blob/v0.4.16/docs/PLUGIN_DEVELOPMENT.md)
