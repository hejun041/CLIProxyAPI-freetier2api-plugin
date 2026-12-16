package bohrium

// 本文件实现玻尔模型目录：静态表兜底 + 网关 /models 实时合并。
//
// 静态表来自 magpie 玻尔插件 v0.7.3 的 /v1/models 快照（46 个模型中
// protocols 含 chat 的 32 个；生图/音频/视频/embedding/rerank/decision
// 不在此暴露，CPA 只走 chat）。有可用 Key 时实时拉取并整体替换，
// 拉取失败退回静态表（不编清单之外的模型）。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

// Model 是一条玻尔 chat 模型目录条目。
type Model struct {
	ID              string
	Name            string
	ContextLength   int64
	MaxOutputTokens int64
	SupportsImages  bool
	SupportsTools   bool
	Reasoning       bool
	Efforts         []string
}

// staticModels 是 chat 模型静态表（快照日期 2026-12-16，随插件版本更新）。
var staticModels = []Model{
	{ID: "deepseek-v4.1-flash-1214", Name: "DeepSeek V4.1 Flash 1214", ContextLength: 1000000, MaxOutputTokens: 384000, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "high", "max"}},
	{ID: "step-5", Name: "Step-5", ContextLength: 1000000, MaxOutputTokens: 64000, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "high", "max"}},
	{ID: "doubao-seed-2.1-lite", Name: "Doubao Seed 2.1 Lite", ContextLength: 1048576, MaxOutputTokens: 262144, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "medium", "high"}},
	{ID: "glm-5.4", Name: "GLM-5.4", ContextLength: 1000000, MaxOutputTokens: 128000, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "high", "max"}},
	{ID: "hy4-flash", Name: "Hunyuan 4 Flash", ContextLength: 1000000, MaxOutputTokens: 65536, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"high"}},
	{ID: "qwen4-max", Name: "Qwen4-Max", ContextLength: 991000, MaxOutputTokens: 65536, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "medium", "xhigh"}},
	{ID: "kimi-k2.6", Name: "Kimi K2.6", ContextLength: 262144, MaxOutputTokens: 16384, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "medium", "high"}},
	{ID: "doubao-seed-2.1-turbo", Name: "Doubao Seed 2.1 Turbo", ContextLength: 262144, MaxOutputTokens: 262144, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "medium", "high"}},
	{ID: "doubao-seed-2.1-pro", Name: "Doubao Seed 2.1 Pro", ContextLength: 1048576, MaxOutputTokens: 262144, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "medium", "high"}},
	{ID: "hy4", Name: "Hunyuan 4", ContextLength: 1000000, MaxOutputTokens: 65536, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"high"}},
	{ID: "deepseek-v4-flash-0731", Name: "DeepSeek-V4-Flash-0731", ContextLength: 1000000, MaxOutputTokens: 393216, SupportsImages: false, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "glm-5.1", Name: "GLM-5.1", ContextLength: 202745, MaxOutputTokens: 131072, SupportsImages: false, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "glm-5.2", Name: "GLM-5.2", ContextLength: 1048576, MaxOutputTokens: 131072, SupportsImages: false, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "qwen3.6-35b-a3b", Name: "Qwen3.6-35B-A3B", ContextLength: 262144, MaxOutputTokens: 65536, SupportsImages: false, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "qwen3.8-27b", Name: "Qwen3.8-27B", ContextLength: 1000000, MaxOutputTokens: 131072, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "qwen3.7-max", Name: "Qwen3.7-Max 百炼", ContextLength: 991000, MaxOutputTokens: 65536, SupportsImages: false, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "medium", "xhigh"}},
	{ID: "minimax-m3.1-flash", Name: "MiniMax-M3.1-Flash", ContextLength: 1000000, MaxOutputTokens: 524288, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
	{ID: "kimi-k3.1-pro-highspeed", Name: "Kimi K3.1 Pro HighSpeed", ContextLength: 1000000, MaxOutputTokens: 131072, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "high", "max"}},
	{ID: "kimi-k3.1-pro", Name: "Kimi K3.1 Pro", ContextLength: 1000000, MaxOutputTokens: 131072, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "high", "max"}},
	{ID: "qwen3.8-flash", Name: "Qwen3.8-Flash", ContextLength: 1000000, MaxOutputTokens: 131072, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "medium", "xhigh"}},
	{ID: "deepseek-v4.1-flash-1017", Name: "DeepSeek V4.1 Flash 1017", ContextLength: 1000000, MaxOutputTokens: 384000, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "high", "max"}},
	{ID: "mimo-v2.6-flash", Name: "MiMo-V2.6-Flash", ContextLength: 1048576, MaxOutputTokens: 131072, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "mimo-v2.6-pro", Name: "MiMo-V2.6-Pro", ContextLength: 1048576, MaxOutputTokens: 131072, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "deepseek-v4-pro-0813", Name: "DeepSeek V4 Pro 0813", ContextLength: 1000000, MaxOutputTokens: 393216, SupportsImages: false, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "deepseek-v4.1-flash", Name: "DeepSeek V4.1 Flash", ContextLength: 1000000, MaxOutputTokens: 384000, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "high", "max"}},
	{ID: "glm-5.3", Name: "GLM-5.3", ContextLength: 1000000, MaxOutputTokens: 128000, SupportsImages: false, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "high", "max"}},
	{ID: "glm-5.3-flash", Name: "GLM-5.3-Flash", ContextLength: 1000000, MaxOutputTokens: 127995, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "high", "max"}},
	{ID: "kimi-k3", Name: "Kimi K3", ContextLength: 1000000, MaxOutputTokens: 131072, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "minimax-m2.7", Name: "MiniMax-M2.7", ContextLength: 204800, MaxOutputTokens: 131072, SupportsImages: false, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "minimax-m3", Name: "MiniMax-M3", ContextLength: 1000000, MaxOutputTokens: 524288, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "qwen3.7-plus", Name: "Qwen3.7-Plus", ContextLength: 1000000, MaxOutputTokens: 65536, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{}},
	{ID: "qwen3.8-max", Name: "Qwen3.8-Max", ContextLength: 991000, MaxOutputTokens: 65536, SupportsImages: true, SupportsTools: true, Reasoning: true, Efforts: []string{"low", "medium", "xhigh"}}}

// StaticModelList 返回静态表副本。
func StaticModelList() []Model {
	out := make([]Model, len(staticModels))
	copy(out, staticModels)
	return out
}

// FetchLiveModels 用网关 Key 实时拉取模型目录，只保留 protocols 含 chat 的条目。
func (e Endpoints) FetchLiveModels(ctx context.Context, apiKey string) ([]Model, error) {
	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, e.Gateway+"/models", nil)
	if errReq != nil {
		return nil, errReq
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, errDo := hostbridge.Client(ctx, shortTimeout).Do(req)
	if errDo != nil {
		return nil, &core.Failure{Msg: "bohrium models: " + errDo.Error(), Kind: core.FailureKindTransient}
	}
	defer func() { _ = resp.Body.Close() }()
	payload, errRead := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if errRead != nil {
		return nil, &core.Failure{Status: resp.StatusCode, Msg: "read bohrium models: " + errRead.Error(), Kind: core.FailureKindTransient}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, &core.Failure{Status: resp.StatusCode, Msg: "Bohrium API Key 无效或已被删除", Kind: core.FailureKindCredential}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &core.Failure{Status: resp.StatusCode, Msg: fmt.Sprintf("Bohrium /models HTTP %d", resp.StatusCode), Kind: core.ClassifyStatus(resp.StatusCode)}
	}
	var doc struct {
		Data []map[string]any `json:"data"`
	}
	if errUnmarshal := json.Unmarshal(payload, &doc); errUnmarshal != nil {
		return nil, &core.Failure{Msg: "Bohrium /models 返回格式异常", Kind: core.FailureKindTransient}
	}
	staticByID := map[string]Model{}
	for _, model := range staticModels {
		staticByID[model.ID] = model
	}
	models := make([]Model, 0, len(doc.Data))
	for _, entry := range doc.Data {
		id := core.GetString(entry, "id")
		if id == "" {
			continue
		}
		protocols, _ := entry["protocols"].([]any)
		hasChat := false
		for _, protocol := range protocols {
			if value, okValue := protocol.(string); okValue && value == "chat" {
				hasChat = true
			}
		}
		if len(protocols) > 0 && !hasChat {
			continue
		}
		base := staticByID[id]
		model := Model{
			ID:              id,
			Name:            core.FirstNonEmpty(core.GetString(entry, "display_name", "name"), base.Name, id),
			ContextLength:   base.ContextLength,
			MaxOutputTokens: base.MaxOutputTokens,
			SupportsImages:  base.SupportsImages,
			SupportsTools:   true,
			Reasoning:       base.Reasoning,
			Efforts:         base.Efforts,
		}
		if gateway, okGateway := entry["gateway"].(map[string]any); okGateway {
			if limits, okLimits := gateway["limits"].(map[string]any); okLimits {
				if value, okValue := limits["context_window_tokens"].(float64); okValue && value > 0 {
					model.ContextLength = int64(value)
				}
				if value, okValue := limits["max_output_tokens"].(float64); okValue && value > 0 {
					model.MaxOutputTokens = int64(value)
				}
			}
			if capabilities, okCaps := gateway["capabilities"].(map[string]any); okCaps {
				if value, okValue := capabilities["tool_call"].(bool); okValue {
					model.SupportsTools = value
				}
			}
			if modalities, okMod := gateway["modalities"].(map[string]any); okMod {
				if inputs, okInputs := modalities["input"].([]any); okInputs {
					for _, input := range inputs {
						if value, okValue := input.(string); okValue && value == "image" {
							model.SupportsImages = true
						}
					}
				}
			}
			if reasoning, okReasoning := gateway["reasoning"].(map[string]any); okReasoning {
				if value, okValue := reasoning["supported"].(bool); okValue && value {
					model.Reasoning = true
				}
				if effort, okEffort := reasoning["effort"].(map[string]any); okEffort {
					if levels, okLevels := effort["levels"].([]any); okLevels && len(levels) > 0 {
						efforts := make([]string, 0, len(levels))
						for _, level := range levels {
							if value, okValue := level.(string); okValue && strings.TrimSpace(value) != "" {
								efforts = append(efforts, value)
							}
						}
						if len(efforts) > 0 {
							model.Efforts = efforts
						}
					}
				}
			}
		}
		if model.ContextLength == 0 {
			if value, okValue := entry["context_length"].(float64); okValue {
				model.ContextLength = int64(value)
			}
		}
		if model.MaxOutputTokens == 0 {
			if value, okValue := entry["max_tokens"].(float64); okValue {
				model.MaxOutputTokens = int64(value)
			}
		}
		if value, okValue := entry["supports_image_in"].(bool); okValue && value {
			model.SupportsImages = true
		}
		if value, okValue := entry["supports_reasoning"].(bool); okValue && value {
			model.Reasoning = true
		}
		// qwen3.7-max 上游图片输入不可用（magpie 插件实测结论）。
		if id == "qwen3.7-max" {
			model.SupportsImages = false
		}
		models = append(models, model)
	}
	return models, nil
}
