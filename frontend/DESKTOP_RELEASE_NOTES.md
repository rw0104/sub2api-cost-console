# Sub2API Cost Console v0.4.15

## 主要更新

- 新增 [GPT-6.3 Astra](https://developers.openai.com/api/docs/models/gpt-6.3-astra)。在「账号管理」中编辑 OpenAI 账号，获取该账号的模型目录。确认包含 `gpt-6.3-astra` 后再保存映射，并检查分组与渠道设置。
- 在「使用密钥」中获取模型目录后，如果该密钥可用 GPT-6.3 Astra，新生成的 Codex HTTP 和 WebSocket 配置会优先选用它。OpenCode 配置也新增此模型。
- 网关内置版本和控制台的模型目录请求同步至 [Codex 0.177.3](https://github.com/openai/codex/releases/tag/rust-v0.177.3)。管理员手动指定的版本仍然优先。

## 当前兼容内核

| 组件 | 版本 |
| --- | --- |
| Windows x64 桌面安装包 | 0.4.15 |
| 兼容内核 | `v0.2.27` |
| 上游源码 | `4f41f253f4422753ce7ba16f7ad7ab5d0bdf05e5` |
| 宿主扩展 | 1.3.34 |
| 成本算法 | 1.7.0 |

## 技术变更

- HTTP、透传和 WebSocket 的 Responses 请求按上游地址和认证状态处理 `x-codex-installation-id`，仅在发往官方端点且已鉴权时保留该请求头。保留流字段排除和推理相关请求头的兼容处理。
- 内置 [Codex 官方模型描述](https://github.com/openai/codex/blob/rust-v0.177.3/codex-rs/models-manager/models.json)。GPT-6.3 Astra 的 Codex 窗口默认 272,000，最高 872,000。公开 API 窗口为 1,050,000，最大输出 128,000。实际可用能力取决于账号和上游协议。
- API 固定推理强度支持 low、medium、high、xhigh 和 max。分组强制 Ultrafast 时会跳过该模型，同时启用 Fast 时采用 Fast。
- 按[官方价格表](https://developers.openai.com/api/docs/models/gpt-6.3-astra)补充内置价卡。标准短上下文每百万输入、缓存读取、输出令牌分别为 8、0.40、40 美元。超过 272,000 输入令牌时，整次请求分别为 16、0.80、60 美元。Fast 按相应标准价的两倍计算。自定义渠道价格仍按现有配置生效。

## 升级行为

Windows 10 / 11 x64 用户可在「版本与更新」中升级，或退出控制台后运行 [v0.4.15 安装器](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.15)。Windows 原生一键启动沿用「API 接入中心」选定的应用或 CLI。桌面首次启动新版本时会停用已安装插件并保留配置，确认兼容后可重新启用。

从 v0.4.14 升级无需新增数据库迁移。请在升级前备份数据库。升级保留已有账号、模型映射、密钥与客户端配置，不会替换本机 Codex 程序。

## 验证结果

回归测试覆盖模型发现、HTTP 与 WebSocket 请求头、推理强度、服务档位、长上下文计价和配置导出。测试采用受控数据，实际授权和配额以供应商返回为准。详见[本版构建与测试记录](https://github.com/rw0104/sub2api-cost-console/actions?query=branch%3Av0.4.15)。

## 回滚说明

如需退回 [v0.4.14](https://github.com/rw0104/sub2api-cost-console/releases/tag/v0.4.14)，先将使用 6.3 Astra 的客户端和映射切回账号已有模型，等在途请求结束后备份数据库。退出控制台，安装旧版并核对兼容内核、插件状态和模型价卡。

QQ 用户交流群 **960663114**。[插件开发指南](https://github.com/rw0104/sub2api-cost-console/blob/v0.4.15/docs/PLUGIN_DEVELOPMENT.md)
