# Sub2API Cost Console v0.4.17

## 主要更新

- 兼容内核从 v0.2.29 升至 [Sub2API v0.2.32](https://github.com/Wei-Shaw/sub2api/releases/tag/v0.2.32)，适配 Codex 0.180.0 的请求头和多轮会话。修复部分工具声明会导致请求被拒绝的问题。
- 新增 Claude Opus 5.6 和 Sonnet 5.6 模型及定价支持。分组可以单独设置 8K 图片生成单价。
- 更新 Kimi、智谱和 MiniMax 的模型目录与兜底价格。使用默认价格的渠道请复核 `kimi-k2.7-code` 的输入输出价、`kimi-k3` 的缓存写入费和 `glm-4.6v-flash` 的免费定价。
- 综合分组找不到可用账号时，可在错误透传规则中用 `composite_no_available_accounts` 自定义响应。修正账号连通性测试误报成功和并发刷新时余额显示回退的问题。

## 当前兼容内核

| 组件 | 版本 |
| --- | --- |
| Windows x64 桌面安装包 | 0.4.17 |
| 兼容内核 | `v0.2.32` |
| 上游源码 | `998890b2d8841464191cea06a297b27d39adb2f6` |
| 宿主扩展 | 1.3.36 |
| 成本算法 | 1.7.0 |

## 技术变更

- Codex 内置兼容版本更新为 0.180.0，保留管理员手动指定的有效版本。WebSocket 预热与正式请求分开处理，采样标识和前序响应信息仅用于当前步骤，HTTP 转发和重试会移除 WebSocket 专用会话字段。
- 保护传输插件按每次 HTTP 尝试接收处理后的正文，保留插件预处理、请求头观察和可选压缩的顺序。继续兼容 V1/V2 插件协议和全部七项必需能力。
- 桌面托管进程继续通过标准输入感知退出。服务器支持在重载时等待 HTTP 请求和 WebSocket 连接结束。

## 升级行为

升级前请备份数据库。从 v0.4.16 升级后，首次启动内核会运行 `253_group_image_price_8k.sql`，为分组新增可空的 8K 图片单价。桌面首次启动新版本时会停用已安装插件并保留配置，确认兼容后可重新启用。

Windows 10 / 11 x64 用户可通过「版本与更新」升级，或退出控制台后运行 [v0.4.17 安装器](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.17)。Windows 原生一键启动沿用「API 接入中心」选定的应用或 CLI。仅更新内核可使用[稳定通道](https://github.com/rw0104/sub2api-cost-console/releases/tag/core-stable)。

## 验证结果

使用受控数据验证了 Codex 多轮转发、重试与计费、旧库升级和重复启动、插件路由、升级、回滚和停用。供应商账号权限和额度以实际返回为准。详见[本版构建与测试记录](https://github.com/rw0104/sub2api-cost-console/actions?query=branch%3Av0.4.17)。

## 回滚说明

回退到 [v0.4.16](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.16) 前，请暂停依赖新版模型和 8K 定价的流量，等待在途请求结束并备份数据库。退出控制台后安装旧版，在「版本与更新」中核对实际运行的内核和扩展。旧版安装器不会撤销数据库迁移。恢复流量前请核对计费配置和插件状态。

QQ 用户交流群 **960663114**。[插件开发指南](https://github.com/rw0104/sub2api-cost-console/blob/v0.4.17/docs/PLUGIN_DEVELOPMENT.md)
