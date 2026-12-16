package bohrium

// 本文件实现玻尔上游错误分类。

import (
	"fmt"
	"net/http"
	"strings"

	"freetier2api-plugin/internal/core"
)

// ErrTokenExpired 表示门户 JWT 已失效（401/403）。
var ErrTokenExpired = &core.Failure{
	Status: http.StatusUnauthorized,
	Msg:    "门户 Token 已失效，请重新添加账号",
	Kind:   core.FailureKindCredential,
}

// Classify 把上游 HTTP 错误翻译成 core.Failure。
func Classify(status int, body string) error {
	lower := strings.ToLower(body)
	kind := core.ClassifyStatus(status)
	message := strings.TrimSpace(body)
	if len(message) > 300 {
		message = message[:300]
	}
	if message == "" {
		message = fmt.Sprintf("Bohrium 网关 HTTP %d", status)
	}
	// 光子/余额不足：硬额度错误，换号不罚号。
	if strings.Contains(lower, "insufficient") || strings.Contains(lower, "photon") && strings.Contains(lower, "not enough") ||
		strings.Contains(body, "光子不足") || strings.Contains(body, "余额不足") || strings.Contains(body, "额度不足") {
		kind = core.FailureKindHardCredit
	}
	return &core.Failure{Status: status, Msg: message, Kind: kind}
}
