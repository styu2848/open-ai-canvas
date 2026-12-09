package app

import (
	"net/http"
	"strings"

	"yingce/backend/internal/model"
	"yingce/backend/internal/protocol"
)

const (
	WorkflowPluginRunningHub = "runninghub-workflow-provider"
	WorkflowPluginComfyUI    = "comfyui-workflow-provider"
)

// bundledWorkflowPluginIDs 决定状态查询与开通校验覆盖的工作流插件集合。
var bundledWorkflowPluginIDs = []string{WorkflowPluginRunningHub, WorkflowPluginComfyUI}

func workflowPluginDisplayName(pluginID string) string {
	if pluginID == WorkflowPluginComfyUI {
		return "ComfyUI"
	}
	return "RunningHub"
}

// bundledWorkflowPluginManifests keeps workflow capabilities in the same
// runtime registry as protocol plugins. The execution implementation remains
// in the workflow provider adapter for now, but lifecycle and availability are
// governed by the plugin runtime rather than by individual UI consumers.
func bundledWorkflowPluginManifests() []protocol.Manifest {
	return []protocol.Manifest{
		workflowPluginManifest(WorkflowPluginRunningHub, "RunningHub 工作流", "在画布中拉取并执行 RunningHub Workflow 与 App。"),
		comfyUIWorkflowPluginManifest(),
	}
}

// comfyUIWorkflowPluginManifest 同时贡献「协议 provider」和「插件中心 workflow 条目」：
// provider 让管理员能在「模型与渠道」里把 ComfyUI 工作流选成渠道模型的请求协议，
// 真实执行仍由 internal/app/comfyui_provider.go 的工作流 Provider 完成
// （节点图注入、素材上传、/history 轮询、/view 回取字节无法用声明式模板表达）。
func comfyUIWorkflowPluginManifest() protocol.Manifest {
	capabilities := []protocol.Capability{protocol.CapabilityImage, protocol.CapabilityVideo, protocol.CapabilityAudio}
	labels := map[protocol.Capability]string{protocol.CapabilityImage: "图片", protocol.CapabilityVideo: "视频", protocol.CapabilityAudio: "音频"}
	providers := make([]protocol.ManifestProvider, 0, len(capabilities))
	workflows := make([]protocol.ManifestWorkflow, 0, len(capabilities))
	for _, capability := range capabilities {
		providerID := "comfyui-workflow-" + string(capability)
		label := "ComfyUI 工作流 · " + labels[capability]
		poll := protocol.ManifestOperation{Method: http.MethodGet, Path: "/history/{prompt_id}", ContentType: "application/json"}
		upload := protocol.ManifestUpload{
			ManifestOperation: protocol.ManifestOperation{Method: http.MethodPost, Path: "/upload/image", ContentType: "multipart/form-data", Fields: map[string]string{"overwrite": "true"}},
			Kinds:             []string{"image", "video", "audio"},
			ID:                map[string]any{"$ref": "response.name"},
		}
		providers = append(providers, protocol.ManifestProvider{
			ID:           providerID,
			Label:        label,
			Kind:         protocol.ProviderKindGeneration,
			Capabilities: []protocol.Capability{capability},
			Scopes:       []protocol.Surface{protocol.SurfaceAdminSystemChannel, protocol.SurfaceUserCustomChannel, protocol.SurfaceCanvas, protocol.SurfaceCreation},
			// ComfyUI 默认无鉴权；需要时在渠道 Header 里配置，不能把密钥写进 URL。
			Auth:       protocol.ManifestAuth{Type: "none"},
			Create:     protocol.ManifestOperation{Method: http.MethodPost, Path: "/prompt", ContentType: "application/json"},
			Poll:       &poll,
			Upload:     &upload,
			Response:   protocol.ManifestResponse{TaskIDPaths: []string{"prompt_id"}, StatusPaths: []string{"status.status_str"}, MessagePaths: []string{"error.message"}, ErrorPaths: []string{"error.type"}},
			Parameters: comfyUIManifestParameters(capability),
		})
		workflows = append(workflows, protocol.ManifestWorkflow{
			ID:         WorkflowPluginComfyUI + "-" + string(capability),
			Label:      label,
			ProviderID: providerID,
			Capability: capability,
			Parameters: []protocol.Parameter{},
		})
	}
	return protocol.Manifest{
		APIVersion: "yingce.plugin/v2",
		Metadata: protocol.Metadata{
			ID:          WorkflowPluginComfyUI,
			Version:     "1.0.0",
			Name:        "ComfyUI 工作流",
			Vendor:      "自部署 ComfyUI",
			Description: "把自部署 ComfyUI 工作流绑定为系统模型，供创作页、画布与短剧按普通模型引用。",
			Documentation: "# ComfyUI 工作流\n\n" +
				"一个渠道 = 一台 ComfyUI 服务器（Base URL，默认 8188；音频机常用 8189）。一个渠道模型 = 一份 ComfyUI **API 格式**节点图 + 节点字段绑定 + 产物节点声明，" +
				"保存在 `channel_models.workflow_json` / `workflow_fields` / `workflow_outputs`，执行时由后端加载；客户端提交的 `workflowJson` 一律忽略，避免向自有服务器注入任意节点图。\n\n" +
				"## 上游接口\n\n" +
				"- `POST /prompt`：`{\"prompt\": 节点图, \"client_id\": 任务号}`；校验失败返回 HTTP 400 + `{\"error\",\"node_errors\"}`，宿主翻译成「节点 X：原因」。\n" +
				"- `POST /upload/image`：multipart 字段名固定 `image`（图片/音频/视频都走这里），响应给出 `name`/`subfolder`，注入时使用 `subfolder/name`。\n" +
				"- `GET /history/{prompt_id}`：任务未完成返回空对象；完成后 `status.status_str` 为 `success`/`error`。\n" +
				"- `GET /view?filename=&subfolder=&type=output`：回取产物字节；`SaveVideo` 也把 mp4 放在 `images[]`，类型按 `metadata.kind` 或 Content-Type 判定。\n\n" +
				"## 绑定合同\n\n" +
				"绑定项与 RunningHub 共用结构：`{nodeId, fieldName, source|fieldValue, role, imageOrder, options, min/max/step, randomEnabled, enabled}`。" +
				"`fieldName` 允许复合字面键（`ref_images.ref_image_3`、`images.image_2`）；`enabled=false` 表示断链（从消费节点 inputs 删除该键），用于禁用没用到的参考槽。" +
				"额外来源：`hasReferenceImages` / `noReferenceImages`（ComfySwitchNode 的 Edit/T2I 开关）、`firstFrame`（取第一张参考图作首帧引导）、`metadata:<key>`（歌词、caption、seed、speaker、instruct、script_title 等工作流专属参数从任务 metadata 取值）。\n\n" +
				"## 已知陷阱\n\n" +
				"- `ResolutionSelector` 只有 `custom_size=true` 才采纳 `aspect_ratio`/`megapixels`；宿主检测到比例或像素绑定会自动置位。\n" +
				"- 比例必须发送完整枚举原值（如 `9:16 (Portrait Widescreen)`），界面简称会被拒绝或静默回落。\n" +
				"- 同名素材重复上传在部分版本返回 500 但文件已落盘；宿主带 `overwrite=true`，失败时按已有文件名回退引用。\n" +
				"- 视频/音频机显存有限，多条并发会 OOM：渠道并发设 1；单条视频 2–8 分钟，沿用视频任务的轮询租约与暂态重试。\n" +
				"- 服务器在私网时，部署者必须用 `CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS` 精确放行主机，不能放开整段私网。\n\n" +
				"## 音乐与配音\n\n" +
				"两者都用 `comfyui-workflow-audio`，靠渠道模型的 `audio_kind`（`music` / `speech`）区分用户入口，不新增 capability；创作页「音乐」tab 只列 `audio_kind=music` 的模型。",
			Enabled:     false,
			Installable: true,
		},
		Surfaces:    []string{"settings", "model-channel"},
		Runtime:     protocol.ManifestRuntime{Backend: "trusted-backend", Web: "trusted-backend"},
		Permissions: []string{"generation.run", "media.read", "external.open"},
		Contributes: protocol.ManifestContributions{Providers: providers, Workflows: workflows},
	}
}

func comfyUIManifestParameters(capability protocol.Capability) []protocol.Parameter {
	parameters := []protocol.Parameter{
		{Name: "prompt", Type: "string", Required: true, Mapping: "绑定到文本节点（source=prompt）", Description: "生成提示词；H3 视频按六段式语法，图片用 <imageN> 引用参考图。"},
		{Name: "images", Type: "media[]", Mapping: "LoadImage 节点 image 字段（source=referenceImage + imageOrder）", Description: "参考图先上传，再把返回文件名注入节点；未用槽位用断链禁用。"},
		{Name: "videos", Type: "media[]", Mapping: "source=referenceVideo", Description: "参考视频，仅在对应工作流存在槽位时使用。"},
		{Name: "audios", Type: "media[]", Mapping: "source=referenceAudio", Description: "参考音频或音色素材。"},
		{Name: "aspectRatio", Type: "string", Mapping: "ResolutionSelector.aspect_ratio", Description: "画幅比例，必须使用工作流枚举完整原值。"},
	}
	switch capability {
	case protocol.CapabilityVideo:
		parameters = append(parameters, protocol.Parameter{Name: "duration", Type: "integer", Mapping: "PrimitiveFloat 时长节点（source=videoSeconds）", Description: "时长秒数，H3 按 24fps 网格取整。"}, protocol.Parameter{Name: "resolution", Type: "string", Mapping: "ResolutionSelector.megapixels", Description: "百万像素档位。"})
	case protocol.CapabilityImage:
		parameters = append(parameters, protocol.Parameter{Name: "resolution", Type: "string", Mapping: "ResolutionSelector.megapixels", Description: "百万像素档位。"}, protocol.Parameter{Name: "imageCount", Type: "integer", Mapping: "EmptyLatentImage.batch_size", Description: "单次产出张数，默认 1。"})
	case protocol.CapabilityAudio:
		parameters = append(parameters, protocol.Parameter{Name: "duration", Type: "integer", Mapping: "source=metadata:seconds", Description: "音乐目标时长（秒）。"}, protocol.Parameter{Name: "audioInstructions", Type: "string", Mapping: "source=metadata:caption / metadata:instruct", Description: "音乐风格描述（caption）或音色设计描述（instruct）。"}, protocol.Parameter{Name: "providerOptions", Type: "object", Mapping: "source=metadata:<key>", Description: "工作流专属参数：lyrics、speaker、speaker_custom、sex、save_voice、script_title 等。"})
	}
	return parameters
}

func workflowPluginManifest(id, name, description string) protocol.Manifest {
	capabilities := []protocol.Capability{protocol.CapabilityImage, protocol.CapabilityVideo, protocol.CapabilityAudio}
	workflows := make([]protocol.ManifestWorkflow, 0, len(capabilities))
	for _, capability := range capabilities {
		workflows = append(workflows, protocol.ManifestWorkflow{
			ID:         id + "-" + string(capability),
			Label:      name + " · " + string(capability),
			ProviderID: id,
			Capability: capability,
			Parameters: []protocol.Parameter{},
		})
	}
	return protocol.Manifest{
		APIVersion: "yingce.plugin/v1",
		Metadata: protocol.Metadata{
			ID:            id,
			Version:       "1.0.0",
			Name:          name,
			Vendor:        "内置工作流",
			Description:   description,
			Documentation: "# " + name + "\n\n## 宿主运行时合同\n\n该工作流能力由插件运行时统一管理。",
			Enabled:       false,
			Installable:   true,
		},
		Surfaces:    []string{"node", "settings"},
		Runtime:     protocol.ManifestRuntime{Backend: "trusted-backend", Web: "trusted-backend"},
		Permissions: []string{"generation.run", "external.open"},
		Contributes: protocol.ManifestContributions{Workflows: workflows},
	}
}

func workflowPluginIDForInterface(value string) (string, bool) {
	switch value {
	case "runninghub-workflow-image", "runninghub-workflow-video", "runninghub-workflow-audio":
		return WorkflowPluginRunningHub, true
	case "comfyui-workflow-image", "comfyui-workflow-video", "comfyui-workflow-audio":
		return WorkflowPluginComfyUI, true
	default:
		return "", false
	}
}

func (s *Service) WorkflowPluginStatuses() map[string]string {
	statuses := make(map[string]string, len(bundledWorkflowPluginIDs))
	for _, pluginID := range bundledWorkflowPluginIDs {
		state, err := s.pluginStateForUser(nil, pluginID, s.Plugins())
		if err == nil && state.PlatformAvailable {
			statuses[pluginID] = "enabled"
		} else {
			statuses[pluginID] = "disabled"
		}
	}
	return statuses
}

func (s *Service) WorkflowPluginStatusesForUser(userID string) (map[string]string, error) {
	statuses := make(map[string]string, len(bundledWorkflowPluginIDs))
	actor := &model.User{ID: strings.TrimSpace(userID)}
	for _, pluginID := range bundledWorkflowPluginIDs {
		state, err := s.pluginStateForUser(actor, pluginID, s.Plugins())
		if err != nil {
			return nil, err
		}
		if state.EffectiveEnabled {
			statuses[pluginID] = "enabled"
		} else {
			statuses[pluginID] = "disabled"
		}
	}
	return statuses, nil
}

func (s *Service) RequireWorkflowPluginForInterface(interfaceType string) error {
	pluginID, ok := workflowPluginIDForInterface(normalizeWorkflowInterfaceType(interfaceType))
	if !ok {
		return Forbidden("未知工作流插件")
	}
	status, exists := s.WorkflowPluginStatuses()[pluginID]
	if !exists || status != "enabled" {
		return Forbidden(workflowPluginDisplayName(pluginID) + " 工作流插件未启用")
	}
	return nil
}

func (s *Service) RequireWorkflowPluginForUser(userID string, interfaceType string) error {
	pluginID, ok := workflowPluginIDForInterface(normalizeWorkflowInterfaceType(interfaceType))
	if !ok {
		return Forbidden("未知工作流插件")
	}
	if err := s.RequirePluginForUser(userID, pluginID); err != nil {
		return Forbidden(workflowPluginDisplayName(pluginID) + " 工作流插件未启用")
	}
	return nil
}

func normalizeWorkflowInterfaceType(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	return value
}
