# Sub2API Cost Console v0.4.12

## 主要更新

- 合并 Sub2API v0.2.26。修复 Chat Completions、Responses 和 Anthropic 互转时的并行工具调用、工具参数解析和用量统计。
- 渠道可选择向用户显示实际响应模型，默认关闭。管理员可以在账号今日统计和用量趋势中查看上游错误次数，并在代理列表中查看出口 IP 和最近检测时间。
- Codex 账号可以指定支持图片输入的模型，内置提示词同步到 Codex CLI 0.172.0，并提前兼容 Codex 0.173/0.174 新增的 Responses 流精简与兼容请求头（`x-codex-exclude`、`x-codex-exclude-stream-fields`、`x-openai-memgen-request`、`x-responsesapi-include-timing-metrics`）以及 WS v2 握手 `X-Reasoning-Included` 透传。支持 Kimi K3.1 Pro 路由和参考定价。
- 减少长会话和大请求的内存占用。Antigravity 账号配额耗尽时会立即冷却，并尝试切换账号。[Sub2API v0.2.26 更新说明](https://github.com/Wei-Shaw/sub2api/releases/tag/v0.2.26)

## 当前兼容内核

| 组件 | 版本 |
| --- | --- |
| Windows x64 桌面安装包 | 0.4.12 |
| 兼容内核 | v0.2.26 |
| 上游源码 | `9494105c7e350937a61bd78b3f913a5a10867f58` |
| 宿主扩展 | 1.3.31 |
| 成本算法 | 1.7.0 |

## 技术变更

Chat Completions 转 Responses 时，达到长度上限的流现在以 `response.incomplete` 结束。原生 Anthropic 流中断时，服务会记录并计费已经在 `message_start` 上报的输出 token。裸模型 ID `k3.1-pro` 按参考价计费。

Antigravity 全部候选账号配额耗尽时返回 HTTP 503 或 502。依赖原始 429 透传的客户端需覆盖这种错误路径。

## 升级行为

Windows 10 / 11 x64 用户可在「版本与更新」中升级，也可退出控制台后运行 v0.4.12 安装器。桌面模式首次启动新版本时会停用已安装插件并保留配置。管理员可在检查兼容性后重新启用插件。Windows 原生一键启动继续沿用「API 接入中心」中选定的桌面应用或 CLI。[v0.4.12 下载页](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.12)

## 验证结果

合并源码已通过后端全量单测、仓储集成、前端构建和插件 V1/V2 兼容回归。插件端到端测试覆盖拒绝和超时零扣费、热升级、回滚、停用回退及并发请求的计费去重。桌面发布流程会对发布提交执行完整 CI 和插件契约检查，并核对已上传内核的版本与 SHA-256。

## 回滚说明

若需回退桌面，退出控制台后安装 v0.4.11 的 Windows x64 安装包。若仅需回退内核，可在「版本与更新」中选择已保留的 v0.2.25 / 扩展 1.3.30 回滚槽位。回滚后核对插件启用状态。[v0.4.11 发布页](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.11)

QQ 用户交流群 **960663114**。[插件开发指南](https://github.com/rw0104/sub2api-cost-console/blob/v0.4.12/docs/PLUGIN_DEVELOPMENT.md)
