# ComfyUI 工作流作为系统模型服务（管理端配置 + 创作页/短剧复用）

目标：把自部署 ComfyUI 的图片、视频、语音（TTS）、背景音乐四类工作流，封装成**系统渠道模型**，让管理员在「模型与渠道」里配置服务器与工作流绑定，用户在任何既有「选择模型」下拉（创作页、短剧制作、画布配置节点）里像选普通模型一样选到它们，并在创作页新增「音乐」入口。

结论先行：**不新增用户页面概念，改造集中在协议层**。影策已经有为 RunningHub（托管 ComfyUI）准备的宿主内工作流 Provider 与节点绑定合同，ComfyUI 原生 API 沿同一条缝接入即可，模型目录、价格档、分组可见性、素材落库、计费与任务恢复全部复用。

## 1. 现状事实（代码证据）

| 事实 | 位置 |
| --- | --- |
| 渠道模型是能力/协议/价格的真相来源，前端下拉按 capability 过滤 | [models_channel.go](../backend/internal/model/models_channel.go) `ChannelModel`（Capability、Protocol、CapabilityConfigJSON、PriceTiers） |
| 已有工作流类接口类型：`runninghub-workflow-image/video/audio` | [models.go:87-89](../backend/internal/model/models.go) |
| 已有工作流 Provider 执行路径：上传素材 → 提交图 → 轮询 → 下载产物 | [workflow_provider.go](../backend/internal/app/workflow_provider.go)、[workflow_provider_outputs.go](../backend/internal/app/workflow_provider_outputs.go) |
| 已有节点字段绑定合同（nodeId / classType / fieldName / role / bindPrompt / imageOrder / source…） | [types.go:108-134](../backend/internal/generation/types.go) `WorkflowField`；解析与别名兼容在 [workflow_provider_field.go](../backend/internal/app/workflow_provider_field.go)、取值换算在 [workflow_provider_values.go](../backend/internal/app/workflow_provider_values.go) |
| 已有「从工作流 JSON 推断可绑定字段」的后端能力（管理页用） | `collectManagementWorkflowFields` [runninghub_management.go:143](../backend/internal/app/runninghub_management.go) |
| 工作流能力由插件运行时治理（开关、平台可用性、按接口校验） | [workflow_plugins.go](../backend/internal/app/workflow_plugins.go) `WorkflowPluginRunningHub`、`RequireWorkflowPluginForInterface` |
| 声明式协议插件（`*.yingce-plugin`）支持 create/poll/response 映射与 `contributes.workflows`，但**表达不了**「按节点 id 改写图 + 动态输出 key + 二进制回取」 | [autodl-comfyui.yingce-plugin](../plugin-packages/autodl-comfyui.yingce-plugin)（AutoDL 网关把 ComfyUI 包成扁平参数 API）、[runninghub-workflow.yingce-plugin](../plugin-packages/runninghub-workflow.yingce-plugin) |
| 短剧出片已在用 ComfyUI 语义（经 AutoDL 网关），含 9 参考图/首尾帧/按秒分辨率 | [logical_models.go:714](../backend/internal/app/logical_models.go)、[model_capability_screen_spec.go](../backend/internal/app/model_capability_screen_spec.go)、[drama_video_provider_continuity_test.go](../backend/internal/app/drama_video_provider_continuity_test.go) |
| 前端已有 ComfyUI 拓扑编辑/测试组件可复用 | [workflow-graph-editor.tsx](../web/src/components/workflow-graph-editor.tsx)、[model-capabilities-workflow.ts](../web/src/lib/model-capabilities-workflow.ts)、[workflow-test-workbench.tsx](../web/src/components/workflow-test-workbench.tsx)、[runninghub-settings-pane.tsx](../web/src/pages/settings/runninghub-settings-pane.tsx) |
| 出站安全：私网/本机默认拒绝，需按主机精确放行 | [outbound.go:54](../backend/internal/outbound/outbound.go) `ValidateOutboundURL` / `AllowedPrivateUpstreamHost` |

真机核对（`http://192.15.38.180:8188`、`http://192.15.38.34:8188`、`http://192.15.38.34:8189`，ComfyUI 0.45.0）：

- 提交体就是 API 格式节点图（`{"13": {"inputs": {...}, "class_type": "ResolutionSelector"}}`，分组节点 id 带冒号如 `459:474`）。
- 结果在 `/history/{prompt_id}` → `outputs[节点id]`，**视频也放在 `images[]`**，靠 `metadata.kind`（`image` / `video`，含 width/height/duration/fps/frame_count）区分；文件位置是 `filename` + `subfolder`（如 `video/MiniMax_H3_00620_.mp4`、`image/MiniMax_H3_00604.png`），下载走 `/view?filename=&subfolder=&type=output`。
- H3 视频工作流的**尾帧由工作流自身输出**（node 161 → `image/…png`），可直接作为下一段首帧，不需要本地抽帧。
- 图片工作流的 `ResolutionSelector` 需要 `custom_size: true` 才能改画幅（历史里可见），与「switch：自定义大小=true」的说明一致。

## 2. 架构决定

### 2.1 一台 ComfyUI 服务器 = 一个系统渠道；一个工作流 = 一个渠道模型

- `ModelChannel`：`BaseURL=http://<机>:8188`、`HeadersJSON`（可选 token 头）、`ConcurrencyLimit`（视频/音频机设 1，见风险 §6）。
- `ChannelModel`：`ModelKey`=工作流 slug（如 `qwen-image-2.1-edit`）、`Capability`=`image|video|audio`、`Protocol`=`comfyui-workflow-<capability>`、价格档/启停/分组沿用现状。

这样「选择图片模型」「选择视频模型」「短剧默认图片模型 / 剧情段视频模型」等**所有既有选择器自动可见**，不需要前端逐处适配。

### 2.2 绑定存到渠道模型上（新增两列，一次迁移）

工作流 JSON 与字段绑定目前只存在于浏览器本地（RunningHub 走用户设置 → 每次任务把 `workflowJson`/`workflowFields` 塞进请求）。系统级服务必须由后端按模型加载，因此：

- `channel_models.workflow_json`（text）：ComfyUI API 格式节点图原文。
- `channel_models.workflow_fields`（text，JSON 数组）：绑定合同，直接复用 `generation.WorkflowField` 结构。
- `channel_models.workflow_outputs`（text，JSON）：输出选择与语义，例如
  `[{"nodeId":"92","kind":"video","primary":true},{"nodeId":"161","kind":"image","role":"tail_frame"}]`
- 迁移：`internal/database/migrations.go` 追加 v110；同步 [backend-database.mdx](../docs/content/docs/backend/backend-database.mdx)。

`resolveProviderConfig`（[provider.go:364-479](../backend/internal/app/provider.go)）在读到 `channelModel.Protocol` 为 comfyui 时，把这三列灌进 `providerConfig.WorkflowJSON/WorkflowFields`（现字段已存在，见 provider.go:105-107），执行分支交给工作流 Provider。

### 2.3 执行走宿主内工作流 Provider，不走声明式插件

新增接口类型与插件（与 RunningHub 对称）：

- `model.ChannelInterfaceComfyUIImage/Video/Audio = "comfyui-workflow-image|video|audio"`
- `app.WorkflowPluginComfyUI = "comfyui-workflow-provider"`，在 `bundledWorkflowPluginManifests()`、`workflowPluginIDForInterface()`、`WorkflowPluginStatuses*()` 注册；管理端在插件中心开通，用户侧按分组开通（沿用 `RequireWorkflowPluginForUser`）。
- 新文件 `backend/internal/app/comfyui_provider.go`：
  1. `POST /upload/image`（multipart 字段名 `image`；同名文件返回 500 但已入库 → 失败后按文件名回退引用）
  2. 节点图注入：深拷贝 `workflow_json`，按 `workflow_fields` 写值；媒体绑定写回上传返回的 `filename`（含 `subfolder` 时用 `subfolder/filename`）
  3. 断链：`enabled:false` 的媒体槽位删除该节点的入边或整个可选节点（对齐 AutoDL/`143:136.ref_images.ref_image_N` 的做法）
  4. `POST /prompt`（`{"prompt": graph, "client_id": <taskID>`）；失败时解析 `error`/`node_errors` 成可操作文案
  5. 轮询 `GET /history/{prompt_id}`（+ `GET /queue` 供排队位次/进度），复用 `videoPollPolicy` 与 `updateWorkflowProviderState`
  6. `GET /view?filename=&subfolder=&type=output` 下载字节 → 复用 `downloadWorkflowOutputsWithPolicy` 归一成 `{mode, images|video|audio}`，之后素材入库、计费、SSE 全部照旧
  7. 辅助输出（尾帧）以 `auxiliary` 形式返回，供短剧连续性使用

### 2.4 「音乐」用 audio 能力 + 子类型，不新增 capability

新增 `music` capability 会波及任务类型、计费、素材分类、历史筛选、i18n 全套。方案是：

- 后端仍 `capability=audio`、`mode=audio`；在 `workflow_fields`/`workflow_outputs` 旁边加一个模型级标记 `audioKind`（`music` / `speech`），随模型目录下发。
- 前端创作页新增「音乐」tab：提交 `mode=audio`，但模型目录按 `audioKind=music` 过滤；参数面板给出 歌词(lyrics) / 风格描述(caption) / 时长(seconds)。
- TTS（Qwen3-TTS）走 `audioKind=speech`，参数面板给 台词/角色名/音色描述/性别/保存音色/项目名。
- 统一字段通过 `providerOptions` 命名空间传给绑定（`{"role":"lyrics"}` 之类），避免为每个工作流写死代码。

## 3. 四类工作流的绑定样例（对照你给的说明）

| 能力 | 工作流 | 统一字段 → 节点 |
| --- | --- | --- |
| 图片（无参考：角色图/场景图） | `image_qwen_image_2_1_image_edit` | `13.aspect_ratio` + `13.megapixels` + **`13.custom_size=true`**；`459:474.prompt/negative_prompt`；`459:468.switch=true`（走 T2I）；输出 node `461` |
| 图片（有参考：分镜首帧/宣传图 Edit） | 同上 | `459:468.switch=false`；`470/479/480`(image1..3) 绑 `reference_image` 且 `imageOrder=1..3`；prompt 内用 `<image1>` 引用 |
| 视频（H3 R2V） | `video_minimax_h3_r2v_v2` | `138.value`←prompt；`132.value`←duration；`115.aspect_ratio/megapixels`；`158.image`←`first_frame`；`137/139/142/145/146/147/151/152/157`←`ref_image_0..8`（未用槽位断链）；输出 node `92`(video) + `161`(tail_frame) |
| 背景音乐 | `audio_minimax_music_3` | `37:13.caption`←风格描述；`37:15.seconds`←时长；`37:38.seed`；输出 node `35`；歌词节点按工作流实际 id 绑定 |
| 语音 TTS | `Qwen3-TTS Save Voice Design` | `2.switch`(单/多模式)、`2.prompt`、`2.speaker`、`2.sex`、`2.instruct`、`2.save_voice`、`2.speaker_custom`、`5.value`(script_title)；输出 `3` |

绑定项统一形状（管理员可编辑，前端已有解析与图形化组件）：

```json
{
  "id": "first_frame",
  "nodeId": "158",
  "classType": "LoadImage",
  "fieldName": "image",
  "role": "first_frame",
  "fieldType": "image",
  "required": true,
  "label": "首帧图片",
  "imageOrder": 0
}
```

## 4. 管理端改动（用户要求 1）

1. 插件中心出现「ComfyUI 工作流」条目（开关 + 平台可用性 + 用户分组开通），生命周期与 RunningHub 一致。
2. 「模型与渠道 → 新增渠道」表单里协议候选增加 `comfyui-workflow-image/video/audio`（候选来自协议注册表 `Metadata.Categories`，不硬编码）。
3. 渠道保存后，「模型」页新增 **ComfyUI 工作流** 入口：粘贴/上传 ComfyUI API JSON → 后端 `collectManagementWorkflowFields` 推断可绑定节点 → 管理员映射统一字段、选择输出节点与主/辅角色 → 保存为渠道模型（含价格档）。
4. 「测试」按钮复用 `/admin/channels/:id/models/test`，真跑一次工作流并把产物/错误返回管理页。
5. 渠道 Base URL 校验复用 `ValidateOutboundURL`；文档要求部署者把 ComfyUI 主机加入 `CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS`（精确主机，不放开全私网）。

## 5. 用户端改动（用户要求 2、3、4）

| 要求 | 落地 |
| --- | --- |
| 2 创作页 视频/图片 下拉可见 | 无需改：ComfyUI 已是普通渠道模型；仅需补模型 logo/标签（`model-logo-catalog.ts` 已含 ComfyUI） |
| 3 新增「音乐」创作 tab | 前端新增 tab + 参数面板（歌词/风格/时长）+ 目录过滤 `audioKind=music`；后端 `mode=audio` 已有分支（provider.go:307） |
| 4 图片/视频模型引用点复用（短剧制作「默认图片模型」「剧情段视频模型」等） | 已复用同一目录与选择器；需要额外做的是：把 ComfyUI 模型纳入**逻辑模型/规格档**（`EnsureSystemChannelModels`、`logical_models.go`），并让分辨率/比例/时长档位从绑定里的 `options` 推导（`FixedScreenSpec` 同构），避免为每个工作流手写档位 |

画布配置节点的 `workflowProvider`（`"model" | "runninghub"`）增加 `"comfyui"` 属于可选增强：默认走 `"model"` 分支就已经能用系统渠道模型出图/出片。

## 6. 风险与对策

- **自定义节点版本漂移**（`SaveImageAdvanced`/`ComfySwitchNode`/`ResolutionSelector` 非官方；`autodl` 的经验是枚举值带展示文案，如 `16:9 (Widescreen)`）：绑定保存时校验节点/字段存在，运行时把 ComfyUI 的 `error`/`node_errors` 翻译成可操作提示（对齐 `runningHubActionableFailureMessage`）。
- **显存 OOM / 并发**：视频机与音频机共用 34 主机不同端口，工作流必须串行 → 渠道 `ConcurrencyLimit=1`，并在 worker 侧沿用 `task_worker.go:509` 的轮询租约语义。
- **长任务**：H3 单条 2–8 分钟，`megapixels`/时长影响耗时 → 复用 `defaultVideoPollPolicy`，并把 ComfyUI 的 `/queue` 位次映射成 `QueueAhead`。
- **同名素材上传 500**：huobao 实测文件其实已入库 → 上传失败先按预期文件名引用一次。
- **尾帧→下一段首帧**：需要把 `tail_frame` 辅助输出登记为素材并在短剧装配时回填 `first_frame`；与现有 `drama_video_provider_continuity_test.go` 的连续性合同对齐，避免重复实现。
- **密钥边界**：ComfyUI 通常无鉴权；若加 token，只能放渠道 Header（`HeadersJSON`），不得进浏览器 URL。

## 7. 实施阶段（状态）

- **P0 后端骨架** ✓ 完成：接口类型 + 插件 provider 三协议 + `comfyui_provider.go`（upload/prompt/history/view/断链/`metadata:` 来源/tail_frame 辅助产物） + 迁移 v110 + 单测（`comfyui_provider_test.go` 假 ComfyUI 端到与 2 case、`comfyui_workflow_plugin_test.go`），目标 `go test` 里通过。
- **P1 管理端** ✓ 完成：`comfyui_management.go`（parse-workflow/probe） + `handler/comfyui.go` 路由 + 渠道模型绑定三列保存（`channel_model_workflow_binding.go`） + 协议候选 `/plugins/catalog`里出现（验证 admin 接口里 3 项）。
- **P2 用户端** ✓ 完成：音乐 tab 与 `audioKind` 目录过滤（music 只列 `audioKind=music`）；image/video/short-drama 选择位无需 per-site 改动。
- **P3 真机联调** ✓ 三条各出一条：生图（参考图 Edit + 比例 + 断链）、H3 视频（6s + tail_frame 辅助产物）、Music3（caption/lyrics/seconds 通过 metadata）；dramas/models 里两个视频 ComfyUI 选项（`tailFrameChain: true`）后出现。
- **P4 文档**：features.mdx 一节、backend-database schema 110 一节、http-api audioKind/绑定字段、plan 状态标记。✓（本文件与三个专题里）

## 8. 待确认（不阻塞 P0）

1. 「音乐」是否接受复用 `audio` 能力 + `audioKind` 标记（方案 B），还是要求平台层面新增 `music` capability（方案 A，改动面大一倍）。
2. 管理端绑定编辑是放在「模型与渠道 → 模型详情」内，还是像 RunningHub 那样单独一个设置分区（本方案选前者，避免两处配置源）。
3. 自部署 ComfyUI 的参考素材是否需要走「公网签名 URL」而非上传字节（`requiresPublicMediaUrls` 语义；当前方案用上传字节，不依赖 `CANVAS_PUBLIC_BASE_URL`）。
