# Sub2API Cost Console v0.4.13

## 主要更新

- 兼容内核升级到 Sub2API v0.2.27。Codex 模型目录会复用与响应元数据一致的 ETag，减少重复下载。分组可选择向客户端显示上游隐藏的自动模式，默认关闭；开启后，相关请求按实际模型计费。
- 修复 Codex 的浏览器标签页等没有 `call_id` 的上下文项被拒绝的问题。WebSocket 输入为字符串时也可正常转发。桌面生成的接入配置沿用用户自己的沙箱网络设置。
- OpenAI Codex CLI 0.174.0 新增云端会话的启动与恢复、终端推理摘要选项，以及从兼容 HTTPS 网关发现模型的能力。[Codex CLI 0.174.0 发行说明](https://github.com/openai/codex/releases/tag/rust-v0.174.0)

## 当前兼容内核

| 组件 | 版本 |
| --- | --- |
| Windows x64 桌面安装包 | 0.4.13 |
| 兼容内核 | v0.2.27 |
| 上游源码 | `4f41f253f4422753ce7ba16f7ad7ab5d0bdf05e5` |
| 宿主扩展 | 1.3.32 |
| 成本算法 | 1.7.0 |

## 技术变更

- 上游给出可用的限流等待时间，或所有候选账号处于冷却且已知恢复时间时，网关可通过 `Retry-After` 提示客户端稍后重试，默认上限为 300 秒。OpenAI 上游连接在向客户端输出前被重置时，网关可在同一账号上重试一次可重放的请求。如果上游已接收首次请求，上游可能重复计费。[上游重试条件与回归用例](https://github.com/Wei-Shaw/sub2api/blob/4f41f253f4422753ce7ba16f7ad7ab5d0bdf05e5/backend/internal/service/openai_upstream_connection_reset_retry_test.go)
- 内置 Gemini 4 Argon / Carbon 参考价调整为每百万 token 输入 4 美元、输出 20 美元、缓存读取 0.20 美元，均为上一版的两倍。[Sub2API v0.2.27 发行说明](https://github.com/Wei-Shaw/sub2api/releases/tag/v0.2.27)

## 升级行为

Windows 10 / 11 x64 用户可在「版本与更新」中升级，也可退出控制台后运行 v0.4.13 安装器。桌面模式首次启动新版本时会停用已安装插件并保留其配置。管理员可在检查兼容性后重新启用。Windows 原生一键启动沿用「API 接入中心」选定的应用或 CLI。[v0.4.13 下载页](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.13)

## 验证结果

发行流程按本版标签的源码提交检查后端单元测试与集成测试、插件契约、前端和 Windows 桌面。内核上传后，工作流重新下载归档，核对能力清单和 SHA-256。各项结果可在该标签的运行记录中查看。[v0.4.13 工作流记录](https://github.com/rw0104/sub2api-cost-console/actions?query=branch%3Av0.4.13)

## 回滚说明

若需回退桌面，退出控制台后安装 v0.4.12 的 Windows x64 安装包。若仅需回退内核，可在「版本与更新」中选择已保留的 v0.2.26 / 扩展 1.3.31 回滚槽位。回滚后核对插件启用状态。[v0.4.12 发布页](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.12)

QQ 用户交流群 **960663114**。[插件开发指南](https://github.com/rw0104/sub2api-cost-console/blob/v0.4.13/docs/PLUGIN_DEVELOPMENT.md)
