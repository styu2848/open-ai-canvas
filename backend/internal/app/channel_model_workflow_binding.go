// 自部署工作流（ComfyUI）的绑定持久化在渠道模型上：节点图 + 字段绑定 + 产物节点。
//
// 之所以入库而不是沿用前端配置：系统渠道模型必须能在后端复原请求，
// 否则任务恢复、并发出片和计费重试都要依赖浏览器带上一份 JSON。
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"yingce/backend/internal/model"
)

// applyChannelModelWorkflowBinding 写入或清空渠道模型上的工作流绑定。
// 非工作流协议一律清掉，避免管理员把模型从 ComfyUI 换成普通协议后，
// 旧节点图仍被下发到执行路径。
func applyChannelModelWorkflowBinding(item *model.ChannelModel, capability string, req ChannelModelRequest, updating bool) error {
	if !isComfyUIInterface(string(item.Protocol)) {
		item.WorkflowJSON, item.WorkflowFieldsJSON, item.WorkflowOutputsJSON, item.AudioKind = "", "", "", ""
		return nil
	}
	graph := req.WorkflowJSON
	graphRaw := ""
	if len(graph) > 0 {
		encoded, err := json.Marshal(graph)
		if err != nil {
			return BadAuthRequest("ComfyUI 工作流节点图无法保存：" + err.Error())
		}
		graphRaw = string(encoded)
	} else if updating {
		graphRaw = strings.TrimSpace(item.WorkflowJSON)
		if graphRaw != "" {
			var existing map[string]interface{}
			if err := json.Unmarshal([]byte(graphRaw), &existing); err != nil {
				return BadAuthRequest("已保存的 ComfyUI 工作流节点图无法解析，请重新粘贴后再保存")
			}
			graph = existing
		}
	}
	if len(graph) == 0 {
		return BadAuthRequest("ComfyUI 模型缺少工作流节点图：请在模型详情里粘贴 ComfyUI 的 API 格式 JSON")
	}
	fields := req.WorkflowFields
	if len(fields) == 0 {
		// 管理员只粘图不配绑定时，按与 RunningHub 相同的规则推断一份默认绑定，
		// 让「先能用、再微调」成立；推断结果一并入库，下次编辑可见。
		inferred, err := workflowFieldsFromManagement(graph, capability)
		if err != nil {
			return BadAuthRequest("ComfyUI 工作流字段推断失败：" + err.Error())
		}
		fields = inferred
	}
	if err := validateComfyUIWorkflowBinding(graph, fields, req.WorkflowOutputs); err != nil {
		return err
	}
	audioKind, err := normalizeModelAudioKind(capability, req.AudioKind)
	if err != nil {
		return err
	}
	item.WorkflowJSON = graphRaw
	if encoded, err := json.Marshal(fields); err != nil {
		return BadAuthRequest("ComfyUI 字段绑定无法保存：" + err.Error())
	} else {
		item.WorkflowFieldsJSON = string(encoded)
	}
	if len(req.WorkflowOutputs) == 0 {
		item.WorkflowOutputsJSON = ""
	} else if encoded, err := json.Marshal(req.WorkflowOutputs); err != nil {
		return BadAuthRequest("ComfyUI 产物节点配置无法保存：" + err.Error())
	} else {
		item.WorkflowOutputsJSON = string(encoded)
	}
	item.AudioKind = audioKind
	return nil
}

// validateComfyUIWorkflowBinding 只做结构性校验：引用的节点必须存在于节点图里。
// 字段名写错交给 ComfyUI 的 node_errors 反馈（它给出的类名和原因比我们自己猜更准），
// 这样保存不会因为可选输入没出现在 JSON 里而误伤。
func validateComfyUIWorkflowBinding(graph map[string]interface{}, fields []WorkflowField, outputs []WorkflowOutput) error {
	missing := make([]string, 0)
	for _, field := range fields {
		nodeID := strings.TrimSpace(field.NodeID)
		if nodeID == "" {
			continue
		}
		if _, ok := graph[nodeID].(map[string]interface{}); !ok {
			missing = append(missing, nodeID)
		}
	}
	for _, output := range outputs {
		nodeID := strings.TrimSpace(output.NodeID)
		if nodeID == "" {
			continue
		}
		if _, ok := graph[nodeID].(map[string]interface{}); !ok {
			missing = append(missing, nodeID)
		}
	}
	if len(missing) > 0 {
		return BadAuthRequest("工作流绑定引用了节点图里不存在的节点：" + strings.Join(dedupeComfyUIStrings(missing), "、") + "；请重新粘贴工作流 JSON 或修正节点编号")
	}
	return nil
}

func dedupeComfyUIStrings(values []string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(values))
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

const (
	ModelAudioKindMusic  = "music"
	ModelAudioKindSpeech = "speech"
)

// normalizeModelAudioKind 约束音频模型的用途标记；非音频模型一律清空，
// 防止文本/图片/视频模型带着无意义的 audioKind 进入目录过滤。
func normalizeModelAudioKind(capability string, value string) (string, error) {
	kind := strings.ToLower(strings.TrimSpace(value))
	if strings.TrimSpace(capability) != "audio" {
		if kind != "" {
			return "", errors.New("只有音频模型可以设置用途标记（背景音乐 / 配音）")
		}
		return "", nil
	}
	switch kind {
	case "", ModelAudioKindMusic, ModelAudioKindSpeech:
		return kind, nil
	default:
		return "", fmt.Errorf("音频用途标记只支持 %s 或 %s", ModelAudioKindMusic, ModelAudioKindSpeech)
	}
}

// normalizeAudioKindForResponse 给目录一个稳定值：音频模型缺省按配音（speech），
// 前端只需要判断 audioKind === "music"，不必处理空值三态。
func normalizeAudioKindForResponse(capability string, value string) string {
	if strings.ToLower(strings.TrimSpace(capability)) != "audio" {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(value), ModelAudioKindMusic) {
		return ModelAudioKindMusic
	}
	return ModelAudioKindSpeech
}

// ComfyUIModelCapabilityDefault 为自部署工作流模型补一份能力默认。
//
// 管理员粘完节点图就直接保存时，不必再照抄一遍能力参数：参考槽数量按节点图里的
// LoadImage / LoadAudio / LoadVideo 节点数推断，其余沿用该能力的通用默认。
// 管理员显式提交的能力配置始终优先，不会被覆盖。
func ComfyUIModelCapabilityDefault(protocol string, capability string, modelKey string, graph map[string]interface{}) *ModelCapabilityConfig {
	profile := DefaultModelCapabilityConfigForModel(protocol, modelKey)
	if profile == nil || len(graph) == 0 {
		return profile
	}
	images, audios, videos := 0, 0, 0
	for _, raw := range graph {
		node, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		switch strings.TrimSpace(fmt.Sprint(node["class_type"])) {
		case "LoadImage", "LoadImageMask":
			images++
		case "LoadAudio":
			audios++
		case "LoadVideo":
			videos++
		}
	}
	switch capability {
	case "image":
		if profile.Image != nil && images > 0 {
			profile.Image.References.MaxImages = images
		}
	case "video":
		if profile.Video != nil {
			if images > 0 {
				profile.Video.References.MaxImages = images
			}
			profile.Video.References.MaxAudios = audios
			profile.Video.References.MaxVideos = videos
		}
	}
	return profile
}

// AttachChannelModelWorkflowBindings 把三列 JSON 原样回给管理端编辑器。
// 用 json.RawMessage 而不是解析后的结构，是为了让 model 包不依赖 app 的绑定类型。
func AttachChannelModelWorkflowBindings(items []model.ChannelModel) {
	for index := range items {
		items[index].WorkflowJSONParsed = rawWorkflowJSON(items[index].WorkflowJSON)
		items[index].WorkflowFieldsParsed = rawWorkflowJSON(items[index].WorkflowFieldsJSON)
		items[index].WorkflowOutputsParsed = rawWorkflowJSON(items[index].WorkflowOutputsJSON)
	}
}

func rawWorkflowJSON(value string) json.RawMessage {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	return json.RawMessage(trimmed)
}
