package bohrium

// 本文件实现 chat-completions 转发到玻尔模型网关。
//
// 上游就是 OpenAI 兼容形状：请求体原样透传（不注入提示词、不改写
// system/tools/采样参数），返回 OpenAI JSON / SSE 原样透传。
// 计费方式由 Key 创建时决定（仅光子）；请求体 payment_method 可覆盖，
// 插件不主动改写。

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

// ChatRequest 是一次对话转发的输入。
type ChatRequest struct {
	APIKey string
	Body   []byte
}

func (e Endpoints) newChatRequest(ctx context.Context, req ChatRequest) (*http.Request, error) {
	httpReq, errReq := http.NewRequestWithContext(ctx, http.MethodPost,
		e.Gateway+"/chat/completions", bytes.NewReader(req.Body))
	if errReq != nil {
		return nil, fmt.Errorf("build chat request: %w", errReq)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "*/*")
	httpReq.Header.Set("Accept-Encoding", "identity")
	httpReq.Header.Set("User-Agent", "bohrium-cpa-plugin/1.0")
	if key := strings.TrimSpace(req.APIKey); key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}
	return httpReq, nil
}

// Chat 执行一次非流式对话，返回上游完整响应体。
func (e Endpoints) Chat(ctx context.Context, req ChatRequest) ([]byte, error) {
	httpReq, errReq := e.newChatRequest(ctx, req)
	if errReq != nil {
		return nil, errReq
	}
	resp, errDo := hostbridge.Client(ctx, chatTimeout).Do(httpReq)
	if errDo != nil {
		return nil, &core.Failure{Msg: "chat: " + errDo.Error(), Kind: core.FailureKindTransient}
	}
	defer func() { _ = resp.Body.Close() }()
	body, errRead := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if errRead != nil {
		return nil, &core.Failure{Status: resp.StatusCode, Msg: "read chat response: " + errRead.Error(), Kind: core.FailureKindTransient}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, Classify(resp.StatusCode, string(body))
	}
	return body, nil
}

// ChatStream 执行一次流式对话，返回上游响应体（调用方负责关闭）。
func (e Endpoints) ChatStream(ctx context.Context, req ChatRequest) (*http.Response, error) {
	httpReq, errReq := e.newChatRequest(ctx, req)
	if errReq != nil {
		return nil, errReq
	}
	resp, errDo := hostbridge.StreamClient(ctx, 0).Do(httpReq)
	if errDo != nil {
		return nil, &core.Failure{Msg: "chat stream: " + errDo.Error(), Kind: core.FailureKindTransient}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, Classify(resp.StatusCode, string(payload))
	}
	return resp, nil
}
