package app

import (
	"encoding/json"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/protocol"
)

// TestComfyUIWorkflowPluginRegistersSelectableProtocols 锁住一条容易回退的约束：
// 管理员把 ComfyUI 工作流保存成渠道模型时，service 会用请求插件注册表校验协议
// （normalizeChannelModelContractWithRegistry → registry.Resolve）。
// 只登记 model.ChannelInterfaceType 常量而不贡献 provider，会让保存直接报
// 「请选择有效的模型请求协议」，整个功能在管理端不可用。
func TestComfyUIWorkflowPluginRegistersSelectableProtocols(t *testing.T) {
	var manifest protocol.Manifest
	for _, candidate := range bundledWorkflowPluginManifests() {
		if candidate.Metadata.ID == WorkflowPluginComfyUI {
			manifest = candidate
			break
		}
	}
	if manifest.Metadata.ID == "" {
		t.Fatal("内置插件清单缺少 ComfyUI 工作流")
	}
	if err := protocol.ValidateManifest(manifest); err != nil {
		t.Fatalf("ComfyUI 插件清单不合法: %v", err)
	}
	if len(manifest.Contributes.Providers) != 3 {
		t.Fatalf("ComfyUI 应贡献 3 个协议 provider，实际 %d", len(manifest.Contributes.Providers))
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	adapters, err := protocol.LoadInstalledProviders(raw, nil)
	if err != nil {
		t.Fatalf("ComfyUI provider 加载失败: %v", err)
	}
	byID := map[string]protocol.Metadata{}
	for _, adapter := range adapters {
		byID[adapter.Metadata().ID] = adapter.Metadata()
	}
	for _, interfaceType := range []model.ChannelInterfaceType{model.ChannelInterfaceComfyUIImage, model.ChannelInterfaceComfyUIVideo, model.ChannelInterfaceComfyUIAudio} {
		metadata, ok := byID[string(interfaceType)]
		if !ok {
			t.Fatalf("协议 %s 未被注册，渠道模型无法选择", interfaceType)
		}
		if len(metadata.Categories) != 1 {
			t.Fatalf("协议 %s 能力应唯一，实际 %v", interfaceType, metadata.Categories)
		}
		want := protocol.Capability(string(interfaceType)[len("comfyui-workflow-"):])
		if metadata.Categories[0] != want {
			t.Fatalf("协议 %s 能力 = %v，期望 %s", interfaceType, metadata.Categories[0], want)
		}
		if pluginID, mapped := workflowPluginIDForInterface(string(interfaceType)); !mapped || pluginID != WorkflowPluginComfyUI {
			t.Fatalf("协议 %s 没有映射到 ComfyUI 工作流插件", interfaceType)
		}
	}
}

// TestComfyUIWorkflowPluginScopeIsSystemManaged 固定开通语义：
// 服务器与绑定属于系统配置，由管理员统一开通，用户侧不需要再逐个配置。
func TestComfyUIWorkflowPluginScopeIsSystemManaged(t *testing.T) {
	policy, ok := officialApplicationPolicies[WorkflowPluginComfyUI]
	if !ok {
		t.Fatal("ComfyUI 工作流插件缺少管理策略")
	}
	if policy.ActivationScope != PluginScopeSystem || policy.ConfigurationScope != PluginConfigurationSystem {
		t.Fatalf("ComfyUI 应由系统管理，实际 %#v", policy)
	}
}
