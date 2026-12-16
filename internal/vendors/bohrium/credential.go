package bohrium

// 本文件实现玻尔 Bohrium 凭证的解析、归属判定与写回合并。
//
// 凭证形态（三种添加方式共用一份文件）：
//
//	{
//	  "type": "freetier",
//	  "vendor": "bohrium",
//	  "api_key": "cpa_…",          // 模型网关 Key（仅光子）；纯 Key 账号只有这一项
//	  "brm_token": "eyJ…",         // 门户 JWT（可选）：余额/签到/每日任务/自动建 Key
//	  "uid": "123456",
//	  "label": "bohr07a273",
//	  "expires_at": 1791529021000  // brm_token 过期时刻（毫秒，0 = 未知）
//	}
//
// 兼容 magpie 插件导出格式：key / brmToken / metadata.brmToken / accountId。
// api_key 与 brm_token 至少要有一个；只有 brm_token 时由 Refresh 自动查/建 Key。

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"freetier2api-plugin/internal/core"
)

// VendorID 是供应商实例标识。同时是凭证文件名前缀（bohrium-<id>.json）。
const VendorID = "bohrium"

// VendorName 是管理端展示名。
const VendorName = "玻尔 Bohrium"

// ErrMissingCredential 表示凭证里既没有 api_key 也没有 brm_token。
var ErrMissingCredential = errors.New("credential has neither api_key nor brm_token")

// Credential 是归一化后的玻尔凭证。并发约定与 core.Credential 一致。
type Credential struct {
	mu sync.Mutex

	// APIKey 是模型网关 Key（cpa_ 前缀，仅光子扣费）。
	APIKey string
	// BrmToken 是门户登录 JWT（约 90 天过期，可 refresh_token 续期）。
	BrmToken string
	// ExpiresAt 是 BrmToken 过期时刻（Unix 秒）；0 表示未知。
	ExpiresAt int64
	UID       string
	Label     string
	// KeyName 是自动查/建的 Key 名称（默认 magpie key，与 magpie 插件共用）。
	KeyName string
}

// ParseCredential 解析玻尔凭证 JSON。
func ParseCredential(raw []byte) (*Credential, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("credential is empty")
	}
	var payload map[string]any
	if errUnmarshal := json.Unmarshal(raw, &payload); errUnmarshal != nil {
		return nil, fmt.Errorf("credential is not valid JSON: %w", errUnmarshal)
	}
	cred := &Credential{}
	getStr := func(m map[string]any, keys ...string) string {
		for _, key := range keys {
			if value, okValue := m[key].(string); okValue && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
		return ""
	}
	cred.APIKey = getStr(payload, "api_key", "apiKey", "key")
	cred.BrmToken = ExtractPortalToken(getStr(payload, "brm_token", "brmToken", "token"))
	if cred.BrmToken == "" {
		if metadata, okMeta := payload["metadata"].(map[string]any); okMeta {
			cred.BrmToken = ExtractPortalToken(getStr(metadata, "brmToken", "brm_token"))
			cred.KeyName = getStr(metadata, "keyName", "key_name")
			cred.Label = getStr(metadata, "displayName")
		}
	}
	cred.UID = getStr(payload, "uid", "user_id", "userId")
	if value, okValue := payload["uid"].(float64); okValue && cred.UID == "" {
		cred.UID = fmt.Sprintf("%.0f", value)
	}
	cred.Label = core.FirstNonEmpty(cred.Label, getStr(payload, "label", "nickname", "name", "accountId", "account_id"))
	cred.KeyName = core.FirstNonEmpty(cred.KeyName, getStr(payload, "key_name", "keyName"))
	if cred.ExpiresAt = core.GetUnixSeconds(payload, "expires_at", "expiresAt", "expires"); cred.ExpiresAt == 0 {
		cred.ExpiresAt = core.JWTExpiry(cred.BrmToken)
	}
	if cred.APIKey == "" && cred.BrmToken == "" {
		return nil, ErrMissingCredential
	}
	return cred, nil
}

var (
	jwtPattern    = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	cookiePattern = regexp.MustCompile(`brmToken=([^;\s"']+)`)
)

// ExtractPortalToken 从粘贴文本（JWT / Cookie 串 / JSON）里提取 brmToken。
func ExtractPortalToken(raw string) string {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "Bearer "))
	if s == "" {
		return ""
	}
	if match := jwtPattern.FindString(s); match != "" {
		return match
	}
	if match := cookiePattern.FindStringSubmatch(s); len(match) == 2 {
		return strings.TrimSpace(match[1])
	}
	return ""
}

// LooksLikeCredential 判断一份 JSON 是否属于玻尔。归属判定必须偏严。
func LooksLikeCredential(raw map[string]any, fileName, provider string) bool {
	if core.FileNameMatchesConvention(fileName, VendorID) {
		return true
	}
	if raw == nil {
		return false
	}
	if decided, claimed := core.VendorFieldVerdict(raw, VendorID); decided {
		return claimed
	}
	// 特征组合：cpa_ 前缀网关 Key，或 brm_token/brmToken 字段。
	for _, key := range []string{"api_key", "apiKey", "key"} {
		if value, okValue := raw[key].(string); okValue && strings.HasPrefix(strings.TrimSpace(value), "cpa_") {
			return true
		}
	}
	for _, key := range []string{"brm_token", "brmToken"} {
		if value, okValue := raw[key].(string); okValue && ExtractPortalToken(value) != "" {
			return true
		}
	}
	_ = provider
	return false
}

// ---- 加锁取值 ----

func (c *Credential) APIKeyValue() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.APIKey
}

func (c *Credential) BrmTokenValue() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.BrmToken
}

func (c *Credential) ExpiresAtValue() int64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ExpiresAt
}

func (c *Credential) UIDValue() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.UID
}

func (c *Credential) LabelValue() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Label
}

func (c *Credential) KeyNameValue() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return core.FirstNonEmpty(c.KeyName, AutoKeyName)
}

// Snapshot 返回加锁快照（api_key, brm_token）。
func (c *Credential) Snapshot() (apiKey, brmToken string) {
	if c == nil {
		return "", ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.APIKey, c.BrmToken
}

// ApplyUpdate 写入刷新结果（空值不覆盖），返回是否有变化。
func (c *Credential) ApplyUpdate(apiKey, brmToken string, expiresAt int64, uid, label string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := false
	if value := strings.TrimSpace(apiKey); value != "" && value != c.APIKey {
		c.APIKey = value
		changed = true
	}
	if value := strings.TrimSpace(brmToken); value != "" && value != c.BrmToken {
		c.BrmToken = value
		changed = true
	}
	if expiresAt > 0 && expiresAt != c.ExpiresAt {
		c.ExpiresAt = expiresAt
		changed = true
	}
	if value := strings.TrimSpace(uid); value != "" && c.UID == "" {
		c.UID = value
		changed = true
	}
	if value := strings.TrimSpace(label); value != "" && c.Label == "" {
		c.Label = value
		changed = true
	}
	return changed
}

// StorageJSON 把凭证序列化成落盘 JSON。
func (c *Credential) StorageJSON() ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("credential is nil")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	payload := map[string]any{
		"type":         core.ProviderKey,
		core.VendorKey: VendorID,
	}
	if c.APIKey != "" {
		payload["api_key"] = c.APIKey
	}
	if c.BrmToken != "" {
		payload["brm_token"] = c.BrmToken
	}
	if c.ExpiresAt > 0 {
		payload["expires_at"] = c.ExpiresAt * 1000
	}
	if c.UID != "" {
		payload["uid"] = c.UID
	}
	if c.Label != "" {
		payload["label"] = c.Label
	}
	if c.KeyName != "" {
		payload["key_name"] = c.KeyName
	}
	return json.MarshalIndent(payload, "", "  ")
}

// MergeCredentialJSON 把刷新后的 api_key / brm_token 合并回原凭证 JSON，
// 用户手工维护的 note / disabled 等字段原样保留。
func MergeCredentialJSON(original []byte, cred *Credential) ([]byte, error) {
	return core.MergeCredentialJSON(original, cred.StorageJSON, func(target map[string]any) {
		target["type"] = core.ProviderKey
		target[core.VendorKey] = VendorID
		if value := cred.APIKeyValue(); value != "" {
			target["api_key"] = value
		}
		if value := cred.BrmTokenValue(); value != "" {
			target["brm_token"] = value
		}
		if value := cred.ExpiresAtValue(); value > 0 {
			target["expires_at"] = value * 1000
		}
		if value := cred.UIDValue(); value != "" {
			target["uid"] = value
		}
		if value := cred.LabelValue(); value != "" {
			if _, exists := target["label"]; !exists {
				target["label"] = value
			}
		}
	})
}
