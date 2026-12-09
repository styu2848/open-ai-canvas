// ComfyUI 的管理端支撑：解析粘贴进来的工作流 JSON、探测服务器可达性。
//
// 这两件事都只服务「模型与渠道」配置流程，不参与生成执行路径；
// 字段推断复用 RunningHub 已经形成的 collectManagementWorkflowFields，
// 避免同一个节点图在两套代码里被解析成不同的绑定。
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

type ComfyUIWorkflowParseRequest struct {
	WorkflowJSON map[string]interface{} `json:"workflowJson"`
	Capability   string                 `json:"capability"`
}

type ComfyUIProbeRequest struct {
	ChannelID string           `json:"channelId"`
	BaseURL   string           `json:"baseUrl"`
	Headers   []OutboundHeader `json:"headers"`
}

// ParseComfyUIWorkflow 把 ComfyUI 的 API 格式节点图展开成可绑定字段与结构提示。
// 返回的 fields 与渠道模型上保存的 workflowFields 同构，前端可以直接喂给绑定编辑器。
func (s *Service) ParseComfyUIWorkflow(req ComfyUIWorkflowParseRequest) (map[string]interface{}, error) {
	graph := req.WorkflowJSON
	if len(graph) == 0 {
		return nil, BadAuthRequest("请先粘贴 ComfyUI 的工作流 JSON（API 格式，即 {节点id: {class_type, inputs}} 那种）")
	}
	capability := strings.ToLower(strings.TrimSpace(req.Capability))
	if capability == "" {
		capability = "video"
	}
	if capability != "image" && capability != "video" && capability != "audio" {
		return nil, BadAuthRequest("工作流能力只支持 image、video 或 audio")
	}
	normalized := map[string]comfyUINodeSummary{}
	saveNodes := make([]map[string]interface{}, 0)
	loadNodes := make([]map[string]interface{}, 0)
	missingInputs := make([]string, 0)
	for _, nodeID := range sortedMapKeys(graph) {
		node, ok := graph[nodeID].(map[string]interface{})
		if !ok {
			missingInputs = append(missingInputs, nodeID)
			continue
		}
		classType := strings.TrimSpace(fmt.Sprint(node["class_type"]))
		inputs, _ := node["inputs"].(map[string]interface{})
		title := ""
		if meta, ok := node["_meta"].(map[string]interface{}); ok {
			title = strings.TrimSpace(fmt.Sprint(meta["title"]))
		}
		normalized[nodeID] = comfyUINodeSummary{classType: classType, inputCount: len(inputs)}
		switch {
		case strings.HasPrefix(classType, "Save") || strings.HasPrefix(classType, "Record"):
			saveNodes = append(saveNodes, map[string]interface{}{"nodeId": nodeID, "classType": classType, "title": title})
		case classType == "LoadImage" || classType == "LoadImageMask" || classType == "LoadVideo" || classType == "LoadAudio":
			loadNodes = append(loadNodes, map[string]interface{}{"nodeId": nodeID, "classType": classType, "title": title, "inputName": comfyUIMediaInputName(classType)})
		}
	}
	fields := collectManagementWorkflowFields(graph, capability)
	warnings := make([]string, 0)
	if len(saveNodes) == 0 {
		warnings = append(warnings, "节点图里没有保存类节点（SaveImage / SaveVideo / SaveAudio 等），执行时不会产出可下载结果。")
	}
	if !comfyUIFieldsBindAnyText(fields) {
		warnings = append(warnings, "没有识别到可绑定的提示词输入；请在绑定里手工指定文本节点（例如 PrimitiveStringMultiline 的 value）。")
	}
	if len(loadNodes) > 0 && capability == "audio" {
		warnings = append(warnings, "音频工作流里存在素材输入节点，请确认服务器 input 目录已有对应文件。")
	}
	if len(missingInputs) > 0 {
		warnings = append(warnings, fmt.Sprintf("有 %d 个节点不是对象结构，可能被截断或不是 API 格式。", len(missingInputs)))
	}
	return map[string]interface{}{
		"capability":  capability,
		"nodeCount":   len(normalized),
		"fields":      fields,
		"saveNodes":   saveNodes,
		"mediaNodes":  loadNodes,
		"warnings":    warnings,
		"fieldCount":  len(fields),
		"workflowSha": comfyUIGraphDigest(graph),
	}, nil
}

// ProbeComfyUIServer 只做只读探测：地址合法性（含出站 SSRF 策略）、版本与队列长度。
// 管理员保存渠道前就能确认地址写错或没被 CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS 放行。
func (s *Service) ProbeComfyUIServer(ctx context.Context, req ComfyUIProbeRequest) (map[string]interface{}, error) {
	root := comfyServerRoot(req.BaseURL)
	if root == "" && strings.TrimSpace(req.ChannelID) != "" {
		channel, err := s.SystemChannel(strings.TrimSpace(req.ChannelID))
		if err != nil {
			return nil, err
		}
		root = comfyServerRoot(channel.BaseURL)
	}
	if root == "" {
		return nil, BadAuthRequest("请先填写 ComfyUI 服务器地址")
	}
	if _, err := ValidateOutboundURL(root); err != nil {
		return nil, err
	}
	headers, err := NormalizeOutboundHeaders(req.Headers)
	if err != nil {
		return nil, err
	}
	config := providerConfig{BaseURL: root, Headers: headers}
	var stats map[string]interface{}
	if err := s.comfyUIJSON(withProviderRequestKind(ctx, "probe"), config, http.MethodGet, root+"/system_stats", nil, &stats); err != nil {
		return nil, fmt.Errorf("ComfyUI 探测失败：%w", err)
	}
	warning := ""
	if _, ok := stats["system"]; !ok {
		warning = "响应里没有 system 字段，可能不是 ComfyUI 服务。"
	}
	queueLength := 0
	if queue, err := func() (map[string]interface{}, error) {
		var payload map[string]interface{}
		if err := s.comfyUIJSON(withProviderRequestKind(ctx, "probe"), config, http.MethodGet, root+"/queue", nil, &payload); err != nil {
			return nil, err
		}
		return payload, nil
	}(); err == nil {
		if pending, ok := queue["queue_pending"].([]interface{}); ok {
			queueLength += len(pending)
		}
		if running, ok := queue["queue_running"].([]interface{}); ok {
			queueLength += len(running)
		}
	}
	return map[string]interface{}{
		"ok":          true,
		"baseUrl":     root,
		"system":      stats["system"],
		"devices":     stats["devices"],
		"queueLength": queueLength,
		"warning":     warning,
	}, nil
}

type comfyUINodeSummary struct {
	classType  string
	inputCount int
}

func comfyUIMediaInputName(classType string) string {
	switch classType {
	case "LoadVideo":
		return "video"
	case "LoadAudio":
		return "audio"
	default:
		return "image"
	}
}

func comfyUIFieldsBindAnyText(fields []map[string]interface{}) bool {
	for _, raw := range fields {
		source := strings.ToLower(strings.TrimSpace(fmt.Sprint(raw["source"])))
		if source == "prompt" || source == "positive_prompt" || source == "text" {
			return true
		}
		if bind, ok := raw["bindPrompt"].(bool); ok && bind {
			return true
		}
	}
	return false
}

// comfyUIGraphDigest 用于管理端确认「保存的就是我粘的这份图」，只作展示，不做幂等判定。
func comfyUIGraphDigest(graph map[string]interface{}) string {
	encoded, err := json.Marshal(graph)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return fmt.Sprintf("nodes=%d bytes=%d sha256=%s", len(graph), len(encoded), hex.EncodeToString(sum[:8]))
}

// validateComfyUIWorkflowAdmission 在任务入队前按系统渠道模型解析服务器地址与节点图，
// 让「模型没配好」在提交时就报出来，而不是排队后才发现执行分支缺配置。
// 客户端提交的 baseUrl / workflowJson 在这里一律不采信。
func (s *Service) validateComfyUIWorkflowAdmission(taskInput canvasGenerationInput) error {
	channelID := strings.TrimSpace(taskInput.Config.ChannelID)
	if channelID == "" {
		return BadAuthRequest("ComfyUI 工作流任务必须指定系统渠道")
	}
	channel, err := s.SystemChannel(channelID)
	if err != nil {
		return err
	}
	item, err := s.repo.ChannelModelByKey(channelID, providerChannelModelKey(taskInput.Config))
	if err != nil || !item.Enabled {
		return BadAuthRequest("当前系统渠道模型未配置或已停用")
	}
	if !isComfyUIInterface(string(item.Protocol)) {
		return BadAuthRequest("系统渠道模型的请求协议与任务不一致")
	}
	if normalizeCapability(item.Capability) != strings.TrimSpace(taskInput.Mode) {
		return BadAuthRequest("系统渠道模型能力与任务类型不符")
	}
	graph, err := decodeChannelModelWorkflow(item.WorkflowJSON)
	if err != nil {
		return err
	}
	fields, err := decodeChannelModelWorkflowFields(item.WorkflowFieldsJSON)
	if err != nil {
		return err
	}
	outputs, err := decodeChannelModelWorkflowOutputs(item.WorkflowOutputsJSON)
	if err != nil {
		return err
	}
	config := taskInput.Config
	config.ChannelID = channel.ID
	config.BaseURL = channel.BaseURL
	config.WorkflowJSON = graph
	config.WorkflowFields = fields
	config.WorkflowOutputs = outputs
	return validateWorkflowProviderConfig(taskInput.Mode, config)
}
