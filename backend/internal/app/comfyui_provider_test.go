package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

// comfyUITestGraph 取自真实工作流的最小结构：ResolutionSelector 的 custom_size 陷阱、
// LoadImage 参考槽、消费节点上的 "ref_images.ref_image_N" 链键，以及保存节点。
func comfyUITestGraph() map[string]interface{} {
	return map[string]interface{}{
		"13": map[string]interface{}{
			"class_type": "ResolutionSelector",
			"inputs":     map[string]interface{}{"aspect_ratio": "16:9 (Widescreen)", "megapixels": 1, "multiple": 32, "custom_size": false},
		},
		"470":     map[string]interface{}{"class_type": "LoadImage", "inputs": map[string]interface{}{"image": "placeholder_a.png"}},
		"479":     map[string]interface{}{"class_type": "LoadImage", "inputs": map[string]interface{}{"image": "placeholder_b.png"}},
		"459:474": map[string]interface{}{"class_type": "TextEncodeQwenImage21", "inputs": map[string]interface{}{"prompt": "旧的示例提示词", "negative_prompt": "old negative"}},
		"459:468": map[string]interface{}{"class_type": "ComfySwitchNode", "inputs": map[string]interface{}{"switch": true}},
		"143:136": map[string]interface{}{"class_type": "MiniMaxH3ReferenceToVideo", "inputs": map[string]interface{}{
			"ref_images.ref_image_0": []interface{}{"470", 0},
			"ref_images.ref_image_3": []interface{}{"479", 0},
		}},
		"461": map[string]interface{}{"class_type": "SaveImageAdvanced", "inputs": map[string]interface{}{"images": []interface{}{"459:457", 0}}},
	}
}

func comfyUITestFields() []WorkflowField {
	disabled := false
	return []WorkflowField{
		{ID: "prompt", NodeID: "459:474", FieldName: "prompt", Source: "prompt"},
		{ID: "negative", NodeID: "459:474", FieldName: "negative_prompt", FieldValue: "watermark, blurry"},
		{ID: "ratio", NodeID: "13", FieldName: "aspect_ratio", Source: "aspectRatio", Options: []interface{}{"16:9 (Widescreen)", "9:16 (Portrait Widescreen)"}},
		{ID: "switch", NodeID: "459:468", FieldName: "switch", Source: "noReferenceImages"},
		{ID: "ref1", NodeID: "470", FieldName: "image", Source: "referenceImage", ImageOrder: 1},
		{ID: "drop_slot_3", NodeID: "143:136", FieldName: "ref_images.ref_image_3", Enabled: &disabled},
	}
}

func TestComfyUIWorkflowUploadsInjectsAndDownloads(t *testing.T) {
	allowLoopbackProviderTest(t)
	var uploadedField string
	var submitted map[string]interface{}
	historyCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload/image":
			_ = r.ParseMultipartForm(1 << 20)
			if files := r.MultipartForm.File["image"]; len(files) > 0 {
				uploadedField = files[0].Filename
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"uploaded_0.png","subfolder":"input","type":"input"}`))
		case "/prompt":
			body := map[string]interface{}{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			submitted = body
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"prompt_id":"prompt-1","number":1}`))
		case "/history/prompt-1":
			historyCalls++
			w.Header().Set("Content-Type", "application/json")
			if historyCalls == 1 {
				// 任务还在排队时 ComfyUI 返回空对象，必须继续轮询而不是判失败。
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"prompt-1":{"outputs":{"461":{"images":[{"filename":"shot_00001.png","subfolder":"xkm","type":"output","metadata":{"kind":"image","width":1088,"height":1920}}]}},"status":{"status_str":"success","completed":true}}}`))
		case "/view":
			if r.URL.Query().Get("subfolder") != "xkm" || r.URL.Query().Get("type") != "output" {
				http.Error(w, "unexpected view query", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("png-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	input := canvasGenerationInput{
		Mode:   "image",
		Prompt: "少女在雨中回头，镜头缓缓推近",
		Config: providerConfig{
			InterfaceType:   string(model.ChannelInterfaceComfyUIImage),
			BaseURL:         server.URL,
			WorkflowJSON:    comfyUITestGraph(),
			WorkflowFields:  comfyUITestFields(),
			WorkflowOutputs: []WorkflowOutput{{NodeID: "461"}},
			Size:            "9:16",
		},
		ReferenceImages: []providerMedia{{ID: "asset-1", Name: "ref.png", DataURL: "data:image/png;base64,aW1n"}},
	}
	result, err := (&Service{}).runComfyUIWorkflow(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if historyCalls < 2 {
		t.Fatalf("expected an empty-history poll before success, got %d calls", historyCalls)
	}
	if uploadedField == "" {
		t.Fatal("参考图没有通过 multipart 字段 image 上传")
	}
	if result["mode"] != "image" {
		t.Fatalf("result mode = %v", result["mode"])
	}
	images, _ := result["images"].([]map[string]interface{})
	if len(images) != 1 || !strings.HasPrefix(images[0]["dataUrl"].(string), "data:image/png") {
		t.Fatalf("images = %#v", result["images"])
	}

	graph, _ := submitted["prompt"].(map[string]interface{})
	if graph == nil {
		t.Fatal("提交体缺少 prompt 节点图")
	}
	node := func(id string) map[string]interface{} {
		value, _ := graph[id].(map[string]interface{})
		inputs, _ := value["inputs"].(map[string]interface{})
		return inputs
	}
	if got := node("459:474")["prompt"]; got != input.Prompt {
		t.Fatalf("prompt 注入 = %v", got)
	}
	if got := node("459:474")["negative_prompt"]; got != "watermark, blurry" {
		t.Fatalf("negative_prompt 注入 = %v", got)
	}
	if got := node("13")["aspect_ratio"]; got != "9:16 (Portrait Widescreen)" {
		t.Fatalf("aspect_ratio 必须使用工作流原始枚举值，得到 %v", got)
	}
	if got := node("13")["custom_size"]; got != true {
		t.Fatalf("ResolutionSelector 需要 custom_size=true 才能采纳比例，得到 %v", got)
	}
	if got := node("459:468")["switch"]; got != false {
		t.Fatalf("有参考图时 switch 应为 false（走 Edit），得到 %v", got)
	}
	if got := node("470")["image"]; got != "input/uploaded_0.png" {
		t.Fatalf("LoadImage 应引用带 subfolder 的上传文件名，得到 %v", got)
	}
	if _, exists := node("143:136")["ref_images.ref_image_3"]; exists {
		t.Fatal("enabled=false 的绑定必须断掉消费节点上的入边")
	}
	if _, exists := node("143:136")["ref_images.ref_image_0"]; !exists {
		t.Fatal("未声明断链的参考槽位不应被删除")
	}
	// 配置真相不能被请求改写。
	if original := comfyUITestGraph(); original["459:474"].(map[string]interface{})["inputs"].(map[string]interface{})["prompt"] != "旧的示例提示词" {
		t.Fatal("fixture 本身被改写")
	}
	if got := input.Config.WorkflowJSON["459:474"].(map[string]interface{})["inputs"].(map[string]interface{})["prompt"]; got != "旧的示例提示词" {
		t.Fatalf("注入污染了渠道模型上的节点图，得到 %v", got)
	}
}

// TestComfyUIWorkflowKeepsLiteralsAndPrunesUnbackedSlots 复现真实故障：管理端解析生成的 internal
// 默认字段（enabled=false 的字面值）不能从节点图删除，否则 ComfyUI 报 "Required input is missing"；
// 没有对应参考素材的槽位节点必须整体摘掉并断开入边，否则占位文件名会触发 "Custom validation failed"。
func TestComfyUIWorkflowKeepsLiteralsAndPrunesUnbackedSlots(t *testing.T) {
	allowLoopbackProviderTest(t)
	disabled := false
	graph := map[string]interface{}{
		"13": map[string]interface{}{
			"class_type": "ResolutionSelector",
			"inputs":     map[string]interface{}{"aspect_ratio": "16:9 (Widescreen)", "megapixels": float64(1), "multiple": float64(32)},
		},
		"470":     map[string]interface{}{"class_type": "LoadImage", "inputs": map[string]interface{}{"image": "placeholder_a.png"}},
		"480":     map[string]interface{}{"class_type": "LoadImage", "inputs": map[string]interface{}{"image": "placeholder_c.png"}},
		"459:474": map[string]interface{}{"class_type": "TextEncodeQwenImageEditPlus", "inputs": map[string]interface{}{"prompt": "seed prompt", "image1": []interface{}{"470", 0}, "image3": []interface{}{"480", 0}}},
		"461":     map[string]interface{}{"class_type": "SaveImage", "inputs": map[string]interface{}{"images": []interface{}{"459:457", 0}}},
	}
	fields := []WorkflowField{
		{ID: "13::aspect_ratio", NodeID: "13", FieldName: "aspect_ratio", Source: "aspectRatio", Options: []interface{}{"16:9 (Widescreen)"}, Enabled: &disabled},
		{ID: "13::megapixels", NodeID: "13", FieldName: "megapixels", FieldValue: float64(1), Enabled: &disabled},
		{ID: "470::image", NodeID: "470", FieldName: "image", Source: "referenceImage", ImageOrder: 1},
		{ID: "480::image", NodeID: "480", FieldName: "image", Source: "referenceImage", ImageOrder: 3},
	}
	var submitted map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload/image":
			_ = r.ParseMultipartForm(1 << 20)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"uploaded_0.png","subfolder":"","type":"input"}`))
		case "/prompt":
			body := map[string]interface{}{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			submitted = body
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"prompt_id":"p1","number":1}`))
		case "/history/p1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"p1":{"outputs":{"461":{"images":[{"filename":"out_00001.png","subfolder":"","type":"output","metadata":{"kind":"image"}}]}},"status":{"status_str":"success","completed":true}}}`))
		case "/view":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("png-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	input := canvasGenerationInput{
		Mode:   "image",
		Prompt: "少女在雨中回头",
		Config: providerConfig{
			InterfaceType:   string(model.ChannelInterfaceComfyUIImage),
			BaseURL:         server.URL,
			WorkflowJSON:    graph,
			WorkflowFields:  fields,
			WorkflowOutputs: []WorkflowOutput{{NodeID: "461"}},
		},
		ReferenceImages: []providerMedia{{ID: "asset-1", Name: "ref.png", DataURL: "data:image/png;base64,aW1n"}},
	}
	if _, err := (&Service{}).runComfyUIWorkflow(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	promptGraph, _ := submitted["prompt"].(map[string]interface{})
	node13, _ := promptGraph["13"].(map[string]interface{})
	inputs13, _ := node13["inputs"].(map[string]interface{})
	if inputs13 == nil || inputs13["megapixels"] == nil {
		t.Fatalf("enabled=false 的字面默认值不应被删除，节点 13 inputs = %#v", inputs13)
	}
	if _, exists := promptGraph["480"]; exists {
		t.Fatal("没有对应参考图的槽位节点应被摘掉")
	}
	encode, _ := promptGraph["459:474"].(map[string]interface{})
	inputsEncode, _ := encode["inputs"].(map[string]interface{})
	if _, exists := inputsEncode["image3"]; exists {
		t.Fatal("指向被摘节点的入边应一并断开")
	}
	if _, exists := inputsEncode["image1"]; !exists {
		t.Fatal("有参考图的槽位入边不应被删除")
	}
}

// 解析器显式标注 sourceAutomatic:false 的字段是「保留字面默认值」，
// 不得再按字段名（resolution/size 等）推断动态来源——否则 INT 输入会被写入 "16:9" 字符串。
func TestWorkflowFieldLiteralDefaultNotReinferred(t *testing.T) {
	var field WorkflowField
	raw := []byte(`{"nodeId":"459:474","fieldName":"resolution","fieldValue":0,"fieldType":"NUMBER","sourceAutomatic":false,"enabled":true}`)
	if err := json.Unmarshal(raw, &field); err != nil {
		t.Fatal(err)
	}
	if field.Source != "" {
		t.Fatalf("字面默认值字段不应被推断出动态来源，得到 %q", field.Source)
	}
	// 显式配置了 source 的字段不受影响。
	var bound WorkflowField
	if err := json.Unmarshal([]byte(`{"nodeId":"459:474","fieldName":"prompt","source":"prompt","sourceAutomatic":true}`), &bound); err != nil {
		t.Fatal(err)
	}
	if bound.Source != "prompt" {
		t.Fatalf("显式来源应保留，得到 %q", bound.Source)
	}
}

func TestComfyUIWorkflowReportsValidationErrors(t *testing.T) {
	allowLoopbackProviderTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload/image":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"uploaded_0.png","subfolder":"","type":"input"}`))
		case "/prompt":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"invalid_prompt","message":"workflow missing node"},"node_errors":{"470":{"errors":[{"message":"image not in input directory"}]}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	input := canvasGenerationInput{
		Mode:   "image",
		Prompt: "测试",
		Config: providerConfig{
			InterfaceType:  string(model.ChannelInterfaceComfyUIImage),
			BaseURL:        server.URL,
			WorkflowJSON:   comfyUITestGraph(),
			WorkflowFields: comfyUITestFields(),
		},
		ReferenceImages: []providerMedia{{ID: "asset-1", Name: "ref.png", DataURL: "data:image/png;base64,aW1n"}},
	}
	_, err := (&Service{}).runComfyUIWorkflow(context.Background(), input)
	if err == nil {
		t.Fatal("ComfyUI 校验失败必须让任务失败")
	}
	if !strings.Contains(err.Error(), "节点 470") || !strings.Contains(err.Error(), "image not in input directory") {
		t.Fatalf("错误没有翻译成可操作提示：%v", err)
	}
}
