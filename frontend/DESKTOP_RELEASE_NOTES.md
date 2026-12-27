# Sub2API Cost Console v0.4.18

## 主要更新

- 兼容内核升级到 [Sub2API v0.2.33](https://github.com/Wei-Shaw/sub2api/releases/tag/v0.2.33)。修复普通 8K 图片用量无法写入数据库的问题。OpenAI 计费区分确认未出图和无法测量出图数，补齐 WebSocket 分轮出图记录。
- Chat 和 Messages 在首段内容前断流时可以切换账号。排队期间的保活心跳不再算作首字。流内额度耗尽按 429 处理，回退冷却不会缩短已有的长冷却。
- 使用记录支持 GPT-6.3 Persistent。Antigravity 将分散在多帧的输入、缓存和输出计数合并到最终用量。Gemini 3 及以上原生文本请求支持按分组设置联网搜索价格。

## 当前兼容内核

| 组件 | 版本 |
| --- | --- |
| Windows x64 桌面 | 0.4.18 |
| 兼容内核 | `v0.2.33` |
| 上游源码 | `efc24fdc0bc22376cb0c5652960c4637269155b9` |
| 宿主扩展 | 1.3.37 |
| 成本算法 | 1.7.0 |

## 技术变更

- 保留 Codex 0.180.0 元数据和 Ultra 兼容处理。授权账号的 HTTP 转发仍按每次尝试生成保护传输快照。插件协议继续兼容 V1/V2，七项必需能力保持不变。
- OpenAI 在获取并发名额后重新核对账号状态和利润条件。配置跨主机过滤重试后，目标、计费倍率或模型映射发生变化会阻止重放。
- Antigravity 原生文本请求在管理员开启模型回退后可回退到目录中受支持的 Claude 模型，保留真实思考签名，并继续检查冷却和配额。综合分组、Gemini 分组和图片请求不因此扩大路由范围。

## 升级行为

升级前请备份数据库并检查风控策略。首次启动运行 `254_allow_8k_image_usage.sql`，保留原有的 Antigravity 生命周期迁移。升级不会自动补录历史上未写入的用量。桌面首次启动新版本时停用已安装插件并保留配置，确认兼容后可重新启用。Windows 原生一键启动沿用「API 接入中心」选定的应用或 CLI。

- 开启自动封号后，非生图 OpenAI 安全拒绝默认参与计次。需要排除时开启「上游安全拒绝不计入封号次数」。生图安全拒绝仍仅留证。
- `/alpha/search` 默认每用户并发 3，等待上限 15 秒。可将 `gateway.alpha_search.max_concurrent_per_user` 设为 0 关闭此限制。
- Antigravity 流式请求默认使用 gzip，系统和架构信息来自运行主机。接入自定义代理时请检查其压缩请求兼容性。

## 验证结果

已使用隔离数据库和受控上游验证旧库迁移、零出图计费、WebSocket 重复结束帧、插件路由及升级回滚，并验证 Windows 托盘恢复。真实供应商的权限和额度以账号返回为准。[本版构建与测试记录](https://github.com/rw0104/sub2api-cost-console/actions?query=branch%3Av0.4.18)

Windows 10 / 11 x64 用户可在「版本与更新」中升级桌面或独立更新兼容内核，也可退出程序后运行 [v0.4.18 安装器](https://github.com/rw0104/sub2api-cost-console/releases/download/v0.4.18/Sub2API.Cost.Console_0.4.18_x64-setup.exe)。仅更新内核不会替换桌面程序。

## 回滚说明

回退到 [v0.4.17](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.17) 前，暂停依赖新计费规则和重试策略的流量，等待在途请求结束并备份数据。退出控制台后安装旧版本，在「版本与更新」核对实际运行的内核和扩展。回退桌面不会撤销数据库迁移。恢复流量前请复核配置、风控和插件状态。

QQ 用户交流群 **960663114**。[插件开发指南](https://github.com/rw0104/sub2api-cost-console/blob/v0.4.18/docs/PLUGIN_DEVELOPMENT.md)
