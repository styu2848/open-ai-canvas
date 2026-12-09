// 自部署 ComfyUI 的工作流 Provider：一个渠道 = 一台 ComfyUI 服务器，
// 一个渠道模型 = 一份 API 格式节点图 + 节点字段绑定 + 产物节点声明。
//
// ComfyUI 原生接口无法用声明式 create/poll 表达：提交体是整张节点图，参考素材要先
// /upload/image，结果挂在 history 的动态节点 key 下，产物还要按 /view 回取字节。
// 因此沿用 RunningHub 已经形成的工作流 Provider 这条缝，字段绑定合同（WorkflowField）
// 与产物归一化（downloadWorkflowOutputsWithPolicy）保持共用，避免出现第二套节点别名解析。
package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"time"
)

// WorkflowOutput 声明工作流的产物节点与语义。
// Kind 留空时按 ComfyUI 的 metadata.kind 推断；Role 用于尾帧这类辅助产物，
// 主产物以外的节点在 P0 只做记录，供后续短剧连续性（尾帧→下一段首帧）使用。
type WorkflowOutput struct {
	NodeID string `json:"nodeId"`
	Kind   string `json:"kind,omitempty"`
	Role   string `json:"role,omitempty"`
	Label  string `json:"label,omitempty"`
}

const (
	comfyUIPromptPath  = "/prompt"
	comfyUIUploadPath  = "/upload/image"
	comfyUIPollEvery   = 2 * time.Second
	comfyUIHistoryPath = "/history/"
)

// comfyOutputKeys 是 ComfyUI 各保存节点在 history.outputs 下使用的数组键。
// SaveVideo 也把 mp4 放进 images[]，所以只按键收集，类型交给下载后的 MIME 判定。
var comfyOutputKeys = []string{"images", "videos", "audios", "audio", "gifs", "files"}

func comfyServerRoot(value string) string {
	base := strings.TrimRight(strings.TrimSpace(value), "/")
	if base == "" {
		return ""
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	return base
}

func (s *Service) runComfyUIWorkflow(ctx context.Context, input canvasGenerationInput) (map[string]interface{}, error) {
	root := comfyServerRoot(input.Config.BaseURL)
	if root == "" {
		return nil, errors.New("ComfyUI 服务器地址为空，请在管理后台的渠道里填写 Base URL")
	}
	promptID := resumedProviderRequestID(ctx)
	if promptID == "" {
		graph, err := s.buildComfyUIPromptGraph(ctx, input, root)
		if err != nil {
			return nil, err
		}
		body := map[string]interface{}{"prompt": graph}
		if clientID := comfyUIClientID(ctx); clientID != "" {
			body["client_id"] = clientID
		}
		if debugPath := os.Getenv("CANVAS_COMFYUI_DEBUG_GRAPH"); debugPath != "" {
			if encoded, err := json.Marshal(body); err == nil {
				_ = os.WriteFile(debugPath, encoded, 0o644)
			}
		}
		var submitted map[string]interface{}
		if err := s.comfyUIJSON(ctx, input.Config, http.MethodPost, root+comfyUIPromptPath, body, &submitted); err != nil {
			return nil, fmt.Errorf("ComfyUI 工作流提交失败：%w", err)
		}
		promptID = strings.TrimSpace(comfyUINestedString(submitted, "prompt_id"))
		if promptID == "" {
			return nil, fmt.Errorf("ComfyUI 工作流提交失败：%s", comfyUIFailureMessage(submitted))
		}
		if err := s.recordWorkflowProviderRequest(ctx, promptID, "submitted", nil); err != nil {
			// 上游已经接受请求；状态写入失败不能丢掉结果，继续轮询并在日志里留痕。
			metadata, _ := ctx.Value(providerAnalyticsKey{}).(providerAnalyticsContext)
			_ = s.log(metadata.UserID, metadata.TaskID, "error", "ComfyUI 请求状态保存失败", promptID+"："+err.Error())
		}
	}
	return s.pollComfyUIWorkflow(ctx, input, root, promptID)
}

// buildComfyUIPromptGraph 复制节点图并按绑定注入本次任务的值。
// 复制是必须的：渠道模型上的 workflow_json 是配置真相，不能被单次请求改写。
func (s *Service) buildComfyUIPromptGraph(ctx context.Context, input canvasGenerationInput, root string) (map[string]interface{}, error) {
	graph := copyJSONObject(input.Config.WorkflowJSON)
	if len(graph) == 0 {
		return nil, errors.New("ComfyUI 渠道模型缺少工作流节点图，请在管理后台重新粘贴 ComfyUI API JSON")
	}
	fields := input.Config.WorkflowFields
	if len(fields) == 0 {
		inferred, err := workflowFieldsFromManagement(graph, input.Mode)
		if err != nil {
			return nil, err
		}
		fields = inferred
	}
	fields = workflowFieldsForMode(fields, input.Mode)
	if err := validateWorkflowMediaInputs(fields, input); err != nil {
		return nil, err
	}
	files := map[string]string{}
	media := append(append(append([]providerMedia{}, input.ReferenceImages...), input.ReferenceVideos...), input.ReferenceAudios...)
	if input.Mask != nil {
		media = append(media, *input.Mask)
	}
	for _, item := range media {
		name, err := s.uploadComfyUIMedia(ctx, root, input.Config, item)
		if err != nil {
			return nil, err
		}
		files[item.ID] = name
	}
	for _, field := range fields {
		nodeID := strings.TrimSpace(field.NodeID)
		fieldName := strings.TrimSpace(field.FieldName)
		if nodeID == "" || fieldName == "" {
			continue
		}
		// enabled=false 的绑定按“断链”处理：ComfyUI 里没用到的参考槽位必须从消费节点上
		// 摘掉入边（对应参考项目 pipeline 的 drops 语法，例如 143:136.ref_images.ref_image_3），
		// 否则孤立的 LoadImage 会让节点校验失败。只对 LINK 值（["节点id", 端口]）断链：
		// management 生成的 internal 默认（unet_name / megapixels / switch 等带 enabled:false 的
		// Literal）按“不写值”处理，不能从节点图里删必填输入，否则提交报 "Required input is missing"。
		if field.Enabled != nil && !*field.Enabled {
			if node, ok := graph[nodeID].(map[string]interface{}); ok {
				if inputs, ok := node["inputs"].(map[string]interface{}); ok {
					if current, ok := inputs[fieldName].([]interface{}); ok && len(current) == 2 {
						if _, ok := current[0].(string); ok {
							deleteComfyUIInput(graph, nodeID, fieldName)
						}
					}
				}
			}
			continue
		}
		value, ok, err := resolveComfyUIBoundValue(field, files, input)
		if err != nil {
			return nil, err
		}
		if !ok {
			// 参考素材槽没有对应文件：粘进来的 JSON 里带的是别人机器上的占位文件名，
			// 留在图里提交只会被 ComfyUI 判为 "Custom validation failed"。把入边断开并摘掉
			// 孤立节点（对应参考项目 pipeline 的 drops；消费端如 TextEncodeQwenImageEditPlus
			// 的 image3 是可选输入，断链合法）。
			if comfyUIIsMediaSource(field.Source) {
				unlinkComfyUINode(graph, nodeID)
				delete(graph, nodeID)
			}
			continue
		}
		setComfyUIInput(graph, nodeID, fieldName, value)
	}
	enableComfyUICustomSize(graph, fields)
	if !workflowFieldsBindPrompt(fields) && strings.TrimSpace(input.Prompt) != "" {
		if nodeID, fieldName, ok := comfyUIPromptFallback(graph); ok {
			setComfyUIInput(graph, nodeID, fieldName, input.Prompt)
		}
	}
	return graph, nil
}

// resolveComfyUIBoundValue 先处理只有 ComfyUI 需要的来源，其余交给与 RunningHub
// 共用的取值解析（prompt / 比例 / 时长 / 数量 / 参考素材下标 / 随机 Seed…）。
func resolveComfyUIBoundValue(field WorkflowField, files map[string]string, input canvasGenerationInput) (interface{}, bool, error) {
	source := strings.ToLower(strings.TrimSpace(field.Source))
	normalizedSource := strings.ReplaceAll(strings.ReplaceAll(source, "_", ""), "-", "")
	switch normalizedSource {
	case "hasreferenceimages":
		return len(input.ReferenceImages) > 0, true, nil
	case "noreferenceimages":
		return len(input.ReferenceImages) == 0, true, nil
	case "firstframe", "firstframeimage":
		if len(input.ReferenceImages) == 0 {
			return nil, false, nil
		}
		// 首帧约定取参考图的第一张：短剧与创作页都按“关键帧在前”提交。
		field.Source = "referenceImage"
		field.ImageOrder = 0
		field.SourceIndex = 0
		return resolveWorkflowFieldValue(field, files, input)
	}
	// metadata:<key> 让工作流的专属参数（歌词、音色描述、角色名、项目名等）不必新增统一字段，
	// 由用户页面在请求 metadata 里带上，管理员在绑定里引用。
	if strings.HasPrefix(source, "metadata:") {
		key := strings.TrimSpace(source[len("metadata:"):])
		if key == "" || input.Metadata == nil {
			return nil, false, nil
		}
		value, present := input.Metadata[key]
		if !present || value == nil {
			if field.Required {
				return nil, false, fmt.Errorf("ComfyUI 工作流缺少必填参数：%s", firstNonEmpty(strings.TrimSpace(field.Label), key))
			}
			return nil, false, nil
		}
		return value, true, nil
	}
	return resolveWorkflowFieldValue(field, files, input)
}

func (s *Service) uploadComfyUIMedia(ctx context.Context, root string, config providerConfig, media providerMedia) (string, error) {
	raw, mimeType, err := mediaBytes(media)
	if err != nil && isPublicMediaURL(strings.TrimSpace(media.URL)) {
		// 任务里可能只带了可访问 URL；ComfyUI 的 /upload/image 需要字节，
		// 这里在出站策略校验后取一次，不把外部 URL 直接交给工作流。
		raw, mimeType, err = getExternalBinary(withProviderRequestKind(ctx, "upload"), strings.TrimSpace(media.URL))
	}
	if err != nil {
		return "", fmt.Errorf("ComfyUI 参考素材读取失败：%w", err)
	}
	if len(raw) == 0 {
		return "", errors.New("ComfyUI 参考素材为空")
	}
	filename := providerMediaFilename(media, mimeType)
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "image", "filename": filename}))
	header.Set("Content-Type", mimeType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(raw); err != nil {
		return "", err
	}
	// overwrite=true：同名素材重复上传时 ComfyUI 默认报 500，但文件其实已落盘；
	// 显式覆盖比“失败后猜文件名”更可预期。
	if err := writer.WriteField("overwrite", "true"); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(withProviderRequestKind(ctx, "upload"), http.MethodPost, root+comfyUIUploadPath, body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	ApplyOutboundHeaders(req, config.Headers)
	data, _, err := doBinary(req)
	if err != nil {
		// 兼容老版本 ComfyUI 不认 overwrite 字段的情况：同名上传会 500，
		// 但输入目录里已有该文件，按名字引用即可。
		if strings.TrimSpace(media.Name) != "" {
			return strings.TrimSpace(media.Name), nil
		}
		return "", fmt.Errorf("ComfyUI 参考素材上传失败：%w", err)
	}
	var response map[string]interface{}
	if err := json.Unmarshal(data, &response); err != nil {
		return "", errors.New("ComfyUI 上传响应不是有效 JSON")
	}
	name := strings.TrimSpace(comfyUINestedString(response, "name"))
	if name == "" {
		if strings.TrimSpace(media.Name) != "" {
			return strings.TrimSpace(media.Name), nil
		}
		return "", fmt.Errorf("ComfyUI 参考素材上传失败：%s", string(data))
	}
	subfolder := strings.TrimSpace(comfyUINestedString(response, "subfolder"))
	if subfolder != "" {
		return subfolder + "/" + name, nil
	}
	return name, nil
}

func (s *Service) pollComfyUIWorkflow(ctx context.Context, input canvasGenerationInput, root string, promptID string) (map[string]interface{}, error) {
	if strings.EqualFold(strings.TrimSpace(input.Mode), "video") {
		return s.pollComfyUIVideoWorkflow(ctx, input, root, promptID, defaultVideoPollPolicy())
	}
	for deadline := providerPollingDeadline(ctx); time.Now().Before(deadline); {
		entry, err := s.fetchComfyUIHistory(ctx, input.Config, root, promptID)
		if err != nil {
			return nil, err
		}
		if entry == nil {
			next := time.Now().Add(comfyUIPollEvery)
			_ = s.updateWorkflowProviderState(ctx, promptID, "running", &next)
			if err := sleepContext(ctx, comfyUIPollEvery); err != nil {
				return nil, err
			}
			continue
		}
		return s.collectComfyUIResults(ctx, input, root, promptID, entry)
	}
	return nil, fmt.Errorf("ComfyUI 任务超时（%s）", promptID)
}

func (s *Service) pollComfyUIVideoWorkflow(ctx context.Context, input canvasGenerationInput, root string, promptID string, policy videoPollPolicy) (map[string]interface{}, error) {
	return runVideoPollLoop(ctx, promptID, policy, func(ctx context.Context) (videoPollOutcome, error) {
		entry, err := s.fetchComfyUIHistory(ctx, input.Config, root, promptID)
		if err != nil {
			return videoPollOutcome{}, fmt.Errorf("ComfyUI 查询任务失败：%w", err)
		}
		if entry == nil {
			next := time.Now().Add(policy.Interval)
			_ = s.updateWorkflowProviderState(ctx, promptID, "running", &next)
			return videoPollOutcome{}, nil
		}
		result, err := s.collectComfyUIResults(ctx, input, root, promptID, entry)
		if err != nil {
			return videoPollOutcome{}, err
		}
		_ = s.updateWorkflowProviderState(ctx, promptID, "succeeded", nil)
		return videoPollOutcome{Done: true, Result: result}, nil
	})
}

// fetchComfyUIHistory 返回 nil 表示任务尚未结束（history 里还没有该 prompt_id）。
func (s *Service) fetchComfyUIHistory(ctx context.Context, config providerConfig, root string, promptID string) (map[string]interface{}, error) {
	var response map[string]interface{}
	if err := s.comfyUIJSON(ctx, config, http.MethodGet, root+comfyUIHistoryPath+url.PathEscape(promptID), nil, &response); err != nil {
		return nil, err
	}
	entry, ok := response[promptID].(map[string]interface{})
	if !ok || len(entry) == 0 {
		return nil, nil
	}
	return entry, nil
}

func (s *Service) collectComfyUIResults(ctx context.Context, input canvasGenerationInput, root string, promptID string, entry map[string]interface{}) (map[string]interface{}, error) {
	if strings.EqualFold(comfyUINestedString(entry, "status", "status_str"), "error") {
		return nil, fmt.Errorf("ComfyUI 任务失败：%s", comfyUIStatusMessage(entry))
	}
	outputs, _ := entry["outputs"].(map[string]interface{})
	if len(outputs) == 0 {
		return nil, fmt.Errorf("ComfyUI 任务结束但没有产物（%s）", promptID)
	}
	primary, auxiliary := comfyUIOutputURLs(root, outputs, input.Config.WorkflowOutputs)
	if len(primary) == 0 {
		return nil, fmt.Errorf("ComfyUI 任务结束但没有可用产物节点（%s）", promptID)
	}
	policy := (*videoPollPolicy)(nil)
	if strings.EqualFold(strings.TrimSpace(input.Mode), "video") {
		resolved := defaultVideoPollPolicy()
		policy = &resolved
	}
	result, err := s.downloadWorkflowOutputsWithPolicy(ctx, primary, promptID, policy)
	if err != nil {
		return nil, err
	}
	if len(auxiliary) > 0 {
		// 辅助产物（例如 H3 工作流的尾帧节点）先随任务结果留档，
		// 短剧连续性用它把尾帧回填成下一段首帧时再消费，不在这里重复下载。
		result["workflowAuxiliary"] = auxiliary
	}
	return result, nil
}

// comfyUIOutputURLs 决定哪些节点的产物是主结果。
// 管理员声明了 workflow_outputs 就按声明顺序取（并把 role 非 primary 的挪到辅助），
// 没声明时保守地取全部保存节点，保证老配置不会因为漏填而丢产物。
func comfyUIOutputURLs(root string, outputs map[string]interface{}, declared []WorkflowOutput) ([]string, []map[string]interface{}) {
	primary := make([]string, 0, len(outputs))
	auxiliary := make([]map[string]interface{}, 0)
	collected := map[string]bool{}
	appendNode := func(nodeID string) {
		nodeOutput, ok := outputs[nodeID].(map[string]interface{})
		if !ok {
			return
		}
		for _, url := range comfyUINodeViewURLs(root, nodeID, nodeOutput) {
			if collected[url] {
				continue
			}
			collected[url] = true
			primary = append(primary, url)
		}
	}
	if len(declared) > 0 {
		for _, output := range declared {
			nodeID := strings.TrimSpace(output.NodeID)
			if nodeID == "" {
				continue
			}
			role := strings.TrimSpace(output.Role)
			if role != "" && !strings.EqualFold(role, "primary") {
				nodeOutput, ok := outputs[nodeID].(map[string]interface{})
				if !ok {
					continue
				}
				for _, item := range comfyUINodeItems(nodeOutput) {
					record := map[string]interface{}{"role": role, "nodeId": nodeID, "filename": item.filename, "subfolder": item.subfolder}
					if item.kind != "" {
						record["kind"] = item.kind
					}
					if url := comfyUIViewURL(root, item); url != "" {
						record["url"] = url
					}
					auxiliary = append(auxiliary, record)
				}
				continue
			}
			appendNode(nodeID)
		}
		if len(primary) > 0 {
			return primary, auxiliary
		}
	}
	for _, nodeID := range sortedMapKeys(outputs) {
		appendNode(nodeID)
	}
	return primary, auxiliary
}

type comfyOutputItem struct {
	filename  string
	subfolder string
	kind      string
}

func comfyUINodeItems(nodeOutput map[string]interface{}) []comfyOutputItem {
	items := make([]comfyOutputItem, 0, len(comfyOutputKeys))
	for _, key := range comfyOutputKeys {
		list, ok := nodeOutput[key].([]interface{})
		if !ok {
			continue
		}
		for _, raw := range list {
			item, ok := raw.(map[string]interface{})
			if !ok {
				continue
			}
			filename := strings.TrimSpace(fmt.Sprint(item["filename"]))
			if filename == "" || filename == "<nil>" {
				continue
			}
			entry := comfyOutputItem{filename: filename, subfolder: strings.TrimSpace(fmt.Sprint(item["subfolder"]))}
			if entry.subfolder == "<nil>" {
				entry.subfolder = ""
			}
			if metadata, ok := item["metadata"].(map[string]interface{}); ok {
				entry.kind = strings.ToLower(strings.TrimSpace(fmt.Sprint(metadata["kind"])))
			}
			items = append(items, entry)
		}
	}
	return items
}

func comfyUINodeViewURLs(root, nodeID string, nodeOutput map[string]interface{}) []string {
	urls := make([]string, 0)
	for _, item := range comfyUINodeItems(nodeOutput) {
		if url := comfyUIViewURL(root, item); url != "" {
			urls = append(urls, url)
		}
	}
	_ = nodeID
	return urls
}

func comfyUIViewURL(root string, item comfyOutputItem) string {
	if item.filename == "" {
		return ""
	}
	values := url.Values{}
	values.Set("filename", item.filename)
	values.Set("subfolder", item.subfolder)
	values.Set("type", "output")
	return root + "/view?" + values.Encode()
}

func (s *Service) comfyUIJSON(ctx context.Context, config providerConfig, method, endpoint string, body interface{}, target *map[string]interface{}) error {
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	ApplyOutboundHeaders(req, config.Headers)
	data, _, err := doBinary(req)
	if err != nil {
		// ComfyUI 的节点校验失败是 HTTP 400 + {"error","node_errors"}；
		// 直接把它当传输错误抛给上层会丢掉「哪个节点、什么原因」，所以先解析响应体。
		var httpErr providerHTTPError
		if errors.As(err, &httpErr) && strings.TrimSpace(httpErr.Body) != "" {
			var payload map[string]interface{}
			if json.Unmarshal([]byte(httpErr.Body), &payload) == nil {
				if _, hasNodeErrors := payload["node_errors"]; hasNodeErrors {
					*target = payload
					return nil
				}
				if _, hasError := payload["error"]; hasError {
					*target = payload
					return nil
				}
			}
		}
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return errors.New("ComfyUI 返回了空响应")
	}
	return json.Unmarshal(data, target)
}

// comfyUIFailureMessage 把 /prompt 的校验失败翻成可操作提示。
// ComfyUI 的校验错误结构是 {"error": {...}, "node_errors": {节点id: {"errors": [...]}}}，
// 直接吐整段 JSON 用户读不懂，只报第一个 class_type + 原因。
func comfyUIFailureMessage(payload map[string]interface{}) string {
	// 优先报 node_errors：它给出具体节点与原因，比顶层 error.message 更可操作。
	if nodeErrors, ok := payload["node_errors"].(map[string]interface{}); ok && len(nodeErrors) > 0 {
		parts := make([]string, 0, len(nodeErrors))
		for nodeID, raw := range nodeErrors {
			details, _ := raw.(map[string]interface{})
			reason := ""
			if list, ok := details["errors"].([]interface{}); ok && len(list) > 0 {
				if first, ok := list[0].(map[string]interface{}); ok {
					reason = strings.TrimSpace(fmt.Sprint(first["message"]))
				}
			}
			parts = append(parts, fmt.Sprintf("节点 %s：%s", nodeID, firstNonEmpty(reason, "参数不合法")))
		}
		return "工作流校验失败：" + strings.Join(parts, "；")
	}
	if message := comfyUINestedString(payload, "error", "message"); message != "" {
		if types := comfyUINestedString(payload, "error", "type"); types != "" {
			return types + "：" + message
		}
		return message
	}
	if message := comfyUINestedString(payload, "message"); message != "" {
		return message
	}
	data, _ := json.Marshal(payload)
	return firstNonEmpty(string(data), "未知错误")
}

func comfyUIStatusMessage(entry map[string]interface{}) string {
	status, _ := entry["status"].(map[string]interface{})
	messages, _ := status["messages"].([]interface{})
	for _, raw := range messages {
		item, ok := raw.([]interface{})
		if !ok || len(item) < 2 {
			continue
		}
		details, ok := item[1].(map[string]interface{})
		if !ok {
			continue
		}
		message := strings.TrimSpace(fmt.Sprint(details["exception_message"]))
		if message == "" || message == "<nil>" {
			message = strings.TrimSpace(fmt.Sprint(details["error"]))
		}
		if message != "" && message != "<nil>" {
			nodeID := strings.TrimSpace(fmt.Sprint(details["node_id"]))
			if nodeID != "" && nodeID != "<nil>" {
				return fmt.Sprintf("节点 %s：%s", nodeID, message)
			}
			return message
		}
	}
	return "工作流执行失败"
}

// setComfyUIInput / deleteComfyUIInput 只操作节点 inputs，不改写 class_type。
// fieldName 允许带点（ComfyUI 的复合输入就是 "ref_images.ref_image_0"、"format.bit_depth" 这种字面键）。
func setComfyUIInput(graph map[string]interface{}, nodeID, fieldName string, value interface{}) {
	node, ok := graph[nodeID].(map[string]interface{})
	if !ok {
		return
	}
	inputs, ok := node["inputs"].(map[string]interface{})
	if !ok {
		inputs = map[string]interface{}{}
		node["inputs"] = inputs
	}
	inputs[fieldName] = value
}

func deleteComfyUIInput(graph map[string]interface{}, nodeID, fieldName string) {
	node, ok := graph[nodeID].(map[string]interface{})
	if !ok {
		return
	}
	inputs, ok := node["inputs"].(map[string]interface{})
	if !ok {
		return
	}
	delete(inputs, fieldName)
}

// comfyUIIsMediaSource 判断绑定的取值来源是否为参考素材槽（与 resolveComfyUIBoundValue 的口径一致）。
func comfyUIIsMediaSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "referenceimage", "reference_image", "referencevideo", "reference_video", "referenceaudio", "reference_audio", "mask", "firstframe", "first_frame", "firstframeimage", "first_frame_image":
		return true
	}
	return false
}

// unlinkComfyUINode 从其余节点上摘掉指向 nodeID 的入边（LINK 值形如 ["节点id", 端口]），
// 调用方随后把该节点本身移出节点图——被摘掉的多是可选输入的参考素材节点。
func unlinkComfyUINode(graph map[string]interface{}, nodeID string) {
	for _, raw := range graph {
		node, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		inputs, ok := node["inputs"].(map[string]interface{})
		if !ok {
			continue
		}
		for key, value := range inputs {
			link, ok := value.([]interface{})
			if !ok || len(link) != 2 {
				continue
			}
			if from, ok := link[0].(string); ok && from == nodeID {
				delete(inputs, key)
			}
		}
	}
}

// enableComfyUICustomSize 处理 ResolutionSelector 的一个已知陷阱：
// 只有 custom_size=true 时 aspect_ratio / megapixels 的选择才会生效，
// 否则节点输出的宽高沿用固定档位，用户选 9:16 会静默回到默认档位。
func enableComfyUICustomSize(graph map[string]interface{}, fields []WorkflowField) {
	touched := map[string]bool{}
	for _, field := range fields {
		nodeID := strings.TrimSpace(field.NodeID)
		if nodeID == "" || touched[nodeID] {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(field.FieldName))
		if name != "aspect_ratio" && name != "megapixels" {
			continue
		}
		node, ok := graph[nodeID].(map[string]interface{})
		if !ok {
			continue
		}
		inputs, ok := node["inputs"].(map[string]interface{})
		if !ok {
			continue
		}
		if _, exists := inputs["custom_size"]; !exists {
			continue
		}
		inputs["custom_size"] = true
		touched[nodeID] = true
	}
}

// comfyUIPromptFallback 兼容“绑定时没绑提示词”的旧配置：
// 找第一个文本输入节点（PrimitiveString* 或带 prompt 输入的必需节点）写入任务提示词。
func comfyUIPromptFallback(graph map[string]interface{}) (string, string, bool) {
	for _, nodeID := range sortedMapKeys(graph) {
		node, ok := graph[nodeID].(map[string]interface{})
		if !ok {
			continue
		}
		classType := strings.ToLower(strings.TrimSpace(fmt.Sprint(node["class_type"])))
		inputs, ok := node["inputs"].(map[string]interface{})
		if !ok {
			continue
		}
		if strings.HasPrefix(classType, "primitivestring") {
			if _, linked := inputs["value"].([]interface{}); linked {
				continue
			}
			return nodeID, "value", true
		}
		if _, isLink := inputs["prompt"].([]interface{}); isLink {
			continue
		}
		if _, hasPrompt := inputs["prompt"]; hasPrompt {
			return nodeID, "prompt", true
		}
	}
	return "", "", false
}

func comfyUIClientID(ctx context.Context) string {
	if id := strings.TrimSpace(taskExecutionID(ctx)); id != "" {
		return id
	}
	metadata, _ := ctx.Value(providerAnalyticsKey{}).(providerAnalyticsContext)
	return strings.TrimSpace(metadata.TaskID)
}

func comfyUINestedString(payload map[string]interface{}, path ...string) string {
	current := payload
	for index, key := range path {
		value, ok := current[key]
		if !ok {
			return ""
		}
		if index == len(path)-1 {
			text := strings.TrimSpace(fmt.Sprint(value))
			if text == "<nil>" {
				return ""
			}
			return text
		}
		current, ok = value.(map[string]interface{})
		if !ok {
			return ""
		}
	}
	return ""
}

func copyJSONObject(source map[string]interface{}) map[string]interface{} {
	if len(source) == 0 {
		return map[string]interface{}{}
	}
	encoded, err := json.Marshal(source)
	if err != nil {
		return map[string]interface{}{}
	}
	var copied map[string]interface{}
	if err := json.Unmarshal(encoded, &copied); err != nil {
		return map[string]interface{}{}
	}
	return copied
}

func sortedMapKeys(payload map[string]interface{}) []string {
	keys := make([]string, 0, len(payload))
	for key := range payload {
		keys = append(keys, key)
	}
	for index := 1; index < len(keys); index++ {
		for walk := index; walk > 0 && keys[walk] < keys[walk-1]; walk-- {
			keys[walk], keys[walk-1] = keys[walk-1], keys[walk]
		}
	}
	return keys
}
