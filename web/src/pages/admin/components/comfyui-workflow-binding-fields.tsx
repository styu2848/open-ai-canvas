import { useEffect, useRef, useState } from "react";
import { Alert, App, AutoComplete, Button, Form, Input, Select } from "antd";
import type { FormInstance } from "antd";
import { Braces, Plus, Server, Trash2 } from "lucide-react";
import { WorkflowGraphEditor } from "@/components/workflow-graph-editor";
import type { ChannelModelFormValues } from "./channel-model-editor-form";
import { comfyUIWorkflowCapability, parseComfyUIWorkflow, probeComfyUIServer, type ComfyUIParseWorkflowResponse, type ComfyUIProbeResponse, type ComfyUIWorkflowBinding, type ComfyUIWorkflowOutput } from "@/services/api/comfyui";
import type { ModelCapabilityChoice } from "@/components/model-protocol-picker";

/**
 * 管理端模型编辑弹窗的「ComfyUI 工作流绑定」区；仅当请求协议为 comfyui-workflow-* 时由父级挂载。
 * 绑定值整体存在表单字段 comfyuiBinding 里（保存时由弹窗拆成 workflowJson / workflowFields / workflowOutputs / audioKind 并入既有保存接口）；
 * 文本域原文、解析警告、拓扑下拉候选、探测结果属于会话内展示态，只留在组件本地。
 */
export function ComfyUIWorkflowBindingFields({
    form,
    protocol,
    capability,
    channelId,
    disabled = false,
    onDirty,
}: {
    form: FormInstance<ChannelModelFormValues>;
    protocol?: string;
    capability?: ModelCapabilityChoice;
    channelId: string;
    disabled?: boolean;
    onDirty: () => void;
}) {
    const { message } = App.useApp();
    // comfyuiBinding 只通过 setFieldValue 写入、没有注册成 Form.Item：
    // antd 的 useWatch 默认用 getFieldsValue()（仅已注册字段）取值，会一直拿到 undefined，
    // 表现为「解析成功后拓扑不刷新」「重新打开编辑页不回显」。preserve:true 改读 getFieldsValue(true)。
    const binding = Form.useWatch("comfyuiBinding", { form, preserve: true }) ?? {};
    const parseCapability = comfyUIWorkflowCapability(protocol);
    const [jsonText, setJsonText] = useState(() => (binding.workflowJson ? JSON.stringify(binding.workflowJson, null, 2) : ""));
    const [parseInfo, setParseInfo] = useState<ComfyUIParseWorkflowResponse | null>(null);
    const [parsing, setParsing] = useState(false);
    const [probing, setProbing] = useState(false);
    const [probeResult, setProbeResult] = useState<ComfyUIProbeResponse | null>(null);
    const [probeError, setProbeError] = useState("");
    const textEditedRef = useRef(false);

    // 换协议/换能力会整体清空绑定（与换协议重置 capabilityConfig 同风格）；本地文本域和解析展示要跟上，避免留下旧图假象。
    // 编辑已有模型时首次挂载用回显的节点图初始化文本；用户自己改过的文本不被覆盖，保持所见即所存。
    useEffect(() => {
        if (!binding.workflowJson) {
            setJsonText("");
            setParseInfo(null);
            return;
        }
        if (!textEditedRef.current) setJsonText(JSON.stringify(binding.workflowJson, null, 2));
    }, [binding.workflowJson]);

    // 提交一律以表单里的当前绑定为基准：useWatch 的值可能落后一帧（解析/失焦在同一个事件里连续提交），
    // 用旧值展开会把刚保存的字段绑定或产物节点冲掉。
    const readBinding = (): ComfyUIWorkflowBinding => (form.getFieldValue("comfyuiBinding") as ComfyUIWorkflowBinding | null | undefined) ?? {};

    const commit = (next: ComfyUIWorkflowBinding) => {
        onDirty();
        form.setFieldValue("comfyuiBinding", next);
    };

    // 与个人设置页同风格：移出输入框即把可解析的 JSON 同步进绑定值；解析失败只提示、不覆盖已保存的节点图。
    const syncJsonText = () => {
        const text = jsonText.trim();
        if (!text) {
            if (readBinding().workflowJson) commit({ ...readBinding(), workflowJson: undefined });
            return;
        }
        let graph: unknown;
        try {
            graph = JSON.parse(text);
        } catch {
            message.warning("JSON 解析失败，未更新已保存的节点图；请修正后重新解析。");
            return;
        }
        if (!graph || typeof graph !== "object" || Array.isArray(graph)) {
            message.warning("工作流 JSON 需要是 API 格式节点图对象，未更新已保存的节点图。");
            return;
        }
        commit({ ...readBinding(), workflowJson: graph as Record<string, unknown> });
    };

    const parse = async () => {
        if (!parseCapability) {
            message.warning("无法从当前协议识别 ComfyUI 工作流能力，请确认已选择 comfyui-workflow-* 协议。");
            return;
        }
        let graph: unknown;
        try {
            graph = JSON.parse(jsonText);
        } catch {
            message.error("JSON 解析失败：请粘贴 ComfyUI 的 API 格式节点图（{节点id: {class_type, inputs}}）。");
            return;
        }
        if (!graph || typeof graph !== "object" || Array.isArray(graph)) {
            message.error("工作流 JSON 需要是 API 格式节点图对象（{节点id: {class_type, inputs}}）。");
            return;
        }
        setParsing(true);
        try {
            const result = await parseComfyUIWorkflow({ workflowJson: graph as Record<string, unknown>, capability: parseCapability });
            const base = readBinding();
            const seededOutputs = Array.isArray(base.workflowOutputs) ? [...base.workflowOutputs] : [];
            // 主产物默认恰好一个：解析成功且产物区还是空的时候，把第一个保存节点种为 primary；已有行保留用户编辑。
            if (!seededOutputs.length && result.saveNodes?.length) seededOutputs.push({ nodeId: result.saveNodes[0].nodeId, kind: "", role: "primary", label: result.saveNodes[0].title || "" });
            setParseInfo(result);
            commit({ ...base, workflowJson: graph as Record<string, unknown>, workflowFields: result.fields ?? [], workflowOutputs: seededOutputs, audioKind: parseCapability === "audio" ? base.audioKind || "speech" : base.audioKind });
            if (!result.warnings?.length) message.success(`解析成功：${result.nodeCount} 个节点，${result.fieldCount} 个可绑定字段`);
        } catch (error) {
            // 解析失败展示后端 msg（http 已把非零 code 转成 ApiError）。
            message.error(error instanceof Error ? error.message : "工作流解析失败");
        } finally {
            setParsing(false);
        }
    };

    const probe = async () => {
        setProbing(true);
        setProbeResult(null);
        setProbeError("");
        try {
            setProbeResult(await probeComfyUIServer({ channelId }));
        } catch (error) {
            setProbeError(error instanceof Error ? error.message : "ComfyUI 探测失败");
        } finally {
            setProbing(false);
        }
    };

    const fields = Array.isArray(binding.workflowFields) ? binding.workflowFields : [];
    const outputs = Array.isArray(binding.workflowOutputs) ? binding.workflowOutputs : [];
    const currentOutputs = () => {
        const stored = readBinding().workflowOutputs;
        return Array.isArray(stored) ? stored : outputs;
    };
    const updateOutput = (index: number, patch: Partial<ComfyUIWorkflowOutput>) => commit({ ...readBinding(), workflowOutputs: currentOutputs().map((item, itemIndex) => (itemIndex === index ? { ...item, ...patch } : item)) });
    const addOutput = () => commit({ ...readBinding(), workflowOutputs: [...currentOutputs(), { nodeId: "", kind: "", role: "", label: "" }] });
    const removeOutput = (index: number) => commit({ ...readBinding(), workflowOutputs: currentOutputs().filter((_, itemIndex) => itemIndex !== index) });
    const primaryCount = outputs.filter((item) => item.role === "primary").length;

    return (
        <div className="comfyui-workflow-binding grid gap-4">
            <section className="admin-model-editor-section">
                <header className="admin-model-editor-section-heading">
                    <h2>ComfyUI 工作流绑定</h2>
                    <p>粘贴 ComfyUI 的 API 格式工作流 JSON（{"{节点id: {class_type, inputs}}"})，解析后编辑字段绑定与产物节点；保存时随模型一并写入。</p>
                </header>
                <div className="admin-model-editor-section-content">
                    <label className="grid gap-1 text-xs text-foreground/60">
                        工作流 JSON（API 格式）
                        <Input.TextArea
                            rows={10}
                            spellCheck={false}
                            className="font-mono text-xs"
                            placeholder={'{"3":{"class_type":"...","inputs":{}}}'}
                            value={jsonText}
                            disabled={disabled || parsing}
                            onChange={(event) => {
                                textEditedRef.current = true;
                                setJsonText(event.target.value);
                            }}
                            onBlur={syncJsonText}
                        />
                    </label>
                    <div className="flex flex-wrap items-center gap-2">
                        <Button type="primary" icon={<Braces className="size-4" />} loading={parsing} disabled={disabled || !parseCapability || !jsonText.trim()} onClick={() => void parse()}>
                            解析
                        </Button>
                        <Button icon={<Server className="size-4" />} loading={probing} disabled={disabled || !channelId} onClick={() => void probe()}>
                            探测服务器
                        </Button>
                    </div>
                    {parseInfo ? (
                        <p className="text-xs text-foreground/60">
                            节点 {parseInfo.nodeCount} · 可绑定字段 {parseInfo.fieldCount} · 能力 {parseInfo.capability}
                            <code className="ml-2" title="解析摘要（节点数 / 字节数 / SHA 前 8 位），仅用于确认保存的是这份图">
                                {parseInfo.workflowSha}
                            </code>
                        </p>
                    ) : null}
                    {parseInfo?.warnings?.length ? (
                        <Alert
                            type="warning"
                            showIcon
                            title="解析警告"
                            description={
                                <ul className="list-disc pl-4">
                                    {parseInfo.warnings.map((warning, index) => (
                                        <li key={index}>{warning}</li>
                                    ))}
                                </ul>
                            }
                        />
                    ) : null}
                    {probeResult ? (
                        <Alert
                            type="success"
                            showIcon
                            title={`ComfyUI 在线 · ${probeResult.baseUrl}`}
                            description={
                                <>
                                    <p>
                                        版本 {String(probeResult.system?.comfui_version ?? probeResult.system?.comfyui_version ?? probeResult.system?.commit ?? "未知")} · 队列 {probeResult.queueLength ?? 0} 个任务
                                        {Array.isArray(probeResult.devices) && probeResult.devices.length ? ` · ${probeResult.devices.length} 个设备` : ""}
                                    </p>
                                    {probeResult.warning ? <p>{probeResult.warning}</p> : null}
                                </>
                            }
                        />
                    ) : null}
                    {probeError ? <Alert type="error" showIcon title="探测失败" description={`${probeError}；若目标是私网地址，请确认部署侧已通过 CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS 精确放行。`} /> : null}
                </div>
            </section>

            <section className="admin-model-editor-section">
                <header className="admin-model-editor-section-heading">
                    <h2>节点拓扑与字段绑定</h2>
                    <p>点击拓扑节点筛选其可绑定字段；关闭开关即断链（执行时从该节点 inputs 移除对应键）；来源支持提示词、画面比例、时长、参考图（含槽位顺序）以及 metadata:&lt;key&gt; 从任务元数据取值。</p>
                </header>
                <WorkflowGraphEditor workflowJson={binding.workflowJson ?? undefined} fields={fields} disabled={disabled} onChange={(next) => commit({ ...binding, workflowFields: next })} emptyDescription="解析成功后这里会显示节点拓扑与可绑定字段" />
            </section>

            <section className="admin-model-editor-section">
                <header className="admin-model-editor-section-heading">
                    <h2>产物节点</h2>
                    <p>主产物（role=primary）应恰好一个；tail_frame 这类辅助角色现阶段只做记录，供后续尾帧衔接使用。kind 留空时按节点产物的实际类型推断。</p>
                </header>
                <div className="admin-model-editor-section-content">
                    <div className="grid gap-2">
                        {outputs.length ? (
                            <>
                                <div className="grid grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)_minmax(0,1.2fr)_minmax(0,1fr)_auto] items-center gap-2 text-xs text-foreground/60">
                                    <span>节点 ID</span>
                                    <span>kind</span>
                                    <span>role</span>
                                    <span>展示名</span>
                                    <span />
                                </div>
                                {outputs.map((output, index) => (
                                    <div key={index} className="grid grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)_minmax(0,1.2fr)_minmax(0,1fr)_auto] items-center gap-2">
                                        <AutoComplete
                                            value={output.nodeId}
                                            disabled={disabled}
                                            placeholder="选择 Save 节点或手输"
                                            options={(parseInfo?.saveNodes ?? []).map((node) => ({ value: node.nodeId, label: `${node.nodeId} · ${node.title || node.classType}` }))}
                                            onChange={(nodeId) => updateOutput(index, { nodeId })}
                                        />
                                        <AutoComplete value={output.kind} disabled={disabled} placeholder="留空自动推断" options={[{ value: "image" }, { value: "video" }, { value: "audio" }]} onChange={(kind) => updateOutput(index, { kind })} />
                                        <AutoComplete
                                            value={output.role}
                                            disabled={disabled}
                                            placeholder="role"
                                            options={[
                                                { value: "primary", label: "primary（主产物）" },
                                                { value: "tail_frame", label: "tail_frame（尾帧）" },
                                            ]}
                                            onChange={(role) => updateOutput(index, { role })}
                                        />
                                        <Input value={output.label} disabled={disabled} placeholder="可选" onChange={(event) => updateOutput(index, { label: event.target.value })} />
                                        <Button type="text" danger aria-label={`删除产物节点 ${index + 1}`} icon={<Trash2 className="size-4" />} disabled={disabled} onClick={() => removeOutput(index)} />
                                    </div>
                                ))}
                            </>
                        ) : null}
                        <div>
                            <Button type="dashed" icon={<Plus className="size-4" />} disabled={disabled} onClick={addOutput}>
                                添加产物节点
                            </Button>
                        </div>
                        {outputs.length && primaryCount !== 1 ? <Alert type="warning" showIcon title={primaryCount === 0 ? "尚未指定主产物（role=primary）" : `主产物有 ${primaryCount} 个，建议保留恰好一个`} /> : null}
                    </div>
                </div>
            </section>

            {capability === "audio" ? (
                <section className="admin-model-editor-section">
                    <header className="admin-model-editor-section-heading">
                        <h2>音频用途</h2>
                        <p>背景音乐与配音共用音频能力，仅靠用途标记区分创作端入口；保存缺省时按配音处理。</p>
                    </header>
                    <div className="admin-model-editor-section-content">
                        <label className="grid gap-1 text-xs text-foreground/60">
                            用途（audioKind）
                            <Select
                                value={binding.audioKind || undefined}
                                disabled={disabled}
                                allowClear
                                placeholder="默认：配音（speech）"
                                options={[
                                    { value: "speech", label: "配音（speech）" },
                                    { value: "music", label: "背景音乐（music）" },
                                ]}
                                onChange={(next) => commit({ ...binding, audioKind: next === "music" ? "music" : next === "speech" ? "speech" : undefined })}
                            />
                        </label>
                    </div>
                </section>
            ) : null}
        </div>
    );
}
