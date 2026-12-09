// ComfyUI 管理端支撑接口：解析粘贴进来的工作流 JSON、探测服务可达性。
//
// 生成执行仍走渠道模型 + 工作流 Provider 这条缝；本模块只服务模型编辑界面的
// 「ComfyUI 工作流绑定」区，字段命名与后端 ChannelModelRequest / parse / probe 响应对齐。

import { http, type HttpRequestConfig } from "@/services/api/request";
import type { WorkflowFieldMapping } from "@/stores/use-config-store";

export type ComfyUIWorkflowCapability = "image" | "video" | "audio";

/** 与后端 model.ChannelInterfaceComfyUI* 一致；协议选择器选项由插件目录提供，这里只做判定。 */
export const COMFYUI_WORKFLOW_PROTOCOL_PREFIX = "comfyui-workflow-";

export function isComfyUIWorkflowProtocol(protocol?: string) {
    return typeof protocol === "string" && protocol.startsWith(COMFYUI_WORKFLOW_PROTOCOL_PREFIX);
}

/** 协议后缀即解析能力；解析请求按当前模型的请求协议发送。 */
export function comfyUIWorkflowCapability(protocol: string | undefined): ComfyUIWorkflowCapability | undefined {
    if (!protocol || !isComfyUIWorkflowProtocol(protocol)) return undefined;
    const suffix = protocol.slice(COMFYUI_WORKFLOW_PROTOCOL_PREFIX.length);
    return suffix === "image" || suffix === "video" || suffix === "audio" ? suffix : undefined;
}

/** 仅音频能力可设置；与后端 ModelAudioKind 一致，保存缺省时按配音（speech）处理。 */
export type ComfyUIAudioKind = "music" | "speech";

/** 产物节点声明；role=primary 为主产物，tail_frame 这类辅助角色现阶段只做记录。 */
export type ComfyUIWorkflowOutput = {
    nodeId: string;
    kind?: string;
    role?: string;
    label?: string;
};

/** 管理端模型 GET 回显与保存请求共用的工作流绑定四件套（字段名与后端 ChannelModelRequest 一致）。 */
export type ComfyUIWorkflowBinding = {
    /** ComfyUI API 格式节点图：{节点id: {class_type, inputs}}。 */
    workflowJson?: Record<string, unknown> | null;
    workflowFields?: WorkflowFieldMapping[] | null;
    workflowOutputs?: ComfyUIWorkflowOutput[] | null;
    audioKind?: ComfyUIAudioKind | "" | null;
};

export type ComfyUIParseWorkflowRequest = {
    workflowJson: Record<string, unknown>;
    capability: ComfyUIWorkflowCapability;
};

export type ComfyUINodeRef = {
    nodeId: string;
    classType: string;
    title: string;
};

export type ComfyUIMediaNodeRef = ComfyUINodeRef & { inputName: string };

export type ComfyUIParseWorkflowResponse = {
    capability: string;
    nodeCount: number;
    fields: WorkflowFieldMapping[];
    saveNodes: ComfyUINodeRef[];
    mediaNodes: ComfyUIMediaNodeRef[];
    warnings: string[];
    fieldCount: number;
    workflowSha: string;
};

export function parseComfyUIWorkflow(input: ComfyUIParseWorkflowRequest, config?: HttpRequestConfig) {
    return http.post<ComfyUIParseWorkflowResponse>("/comfyui/parse-workflow", input, config);
}

export type ComfyUIProbeRequest = {
    channelId: string;
    /** 可选覆盖地址；留空时后端按当前渠道已保存的 Base URL 探测。 */
    baseUrl?: string;
};

export type ComfyUIProbeResponse = {
    ok: boolean;
    baseUrl: string;
    system?: Record<string, unknown> | null;
    devices?: unknown;
    queueLength?: number;
    warning?: string;
};

export function probeComfyUIServer(input: ComfyUIProbeRequest, config?: HttpRequestConfig) {
    return http.post<ComfyUIProbeResponse>("/comfyui/probe", input, config);
}
