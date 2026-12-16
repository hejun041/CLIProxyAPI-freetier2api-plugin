package bohrium

// 本文件实现玻尔 Bohrium 上游客户端（端点、门户、额度、社区任务、奖励）（逻辑移植自 magpie 玻尔插件 v0.7.3）。
//
// 上游面：
//   - 模型网关 https://open.bohrium.com/openapi/model-gateway/v1（Bearer cpa_ Key）
//   - 门户 https://coding-plan.dp.tech/portal-api（X-Bohrium-Token = brmToken）
//   - 主站 https://www.bohrium.com/platform-gateway/v1（Cookie brmToken）
//   - 社区 https://club.bohrium.com/api/plaza（Cookie brmToken）
//   - 任务上报 https://sb-cloud.dp.tech/api/v1/query-events（Bearer brmToken）
//
// 出站一律经 hostbridge（宿主代理/日志链路），不直连。

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

const (
	// DefaultGatewayBase 是模型网关基址（OpenAI 兼容）。
	DefaultGatewayBase = "https://open.bohrium.com/openapi/model-gateway/v1"
	// DefaultPortalBase 是门户 API 基址。
	DefaultPortalBase = "https://coding-plan.dp.tech"
	// DefaultWebBase 是主站基址。
	DefaultWebBase = "https://www.bohrium.com"
	// DefaultClubBase 是社区基址。
	DefaultClubBase = "https://club.bohrium.com"
	// DefaultSBCloudBase 是任务上报基址。
	DefaultSBCloudBase = "https://sb-cloud.dp.tech"

	// AutoKeyName 是自动查/建的仅光子 Key 名称（与 magpie 插件共用同一把）。
	AutoKeyName = "magpie key"
	// LoginHelpURL 是官网登录页（手机验证码需在此过图形验证码获取）。
	LoginHelpURL = "https://platform.bohrium.com/login?business=Bohrium&lang=zh-CN&redirect=https%3A%2F%2Fwww.bohrium.com%2F"
)

const (
	shortTimeout = 20 * time.Second
	chatTimeout  = 10 * time.Minute
)

// Endpoints 是各域基址（Configure 可覆盖，便于自建代理/测试）。
type Endpoints struct {
	Gateway string
	Portal  string
	Web     string
	Club    string
	SBCloud string
}

func defaultEndpoints() Endpoints {
	return Endpoints{
		Gateway: DefaultGatewayBase,
		Portal:  DefaultPortalBase,
		Web:     DefaultWebBase,
		Club:    DefaultClubBase,
		SBCloud: DefaultSBCloudBase,
	}
}

func baseURL(override, fallback string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(override), "/")
	if trimmed != "" {
		return trimmed
	}
	return fallback
}

// doJSON 发起一次 JSON 请求并解析响应。status 与解析结果一并返回，
// 业务层自己判定 code 字段（各域信封形状不一）。
func doJSON(ctx context.Context, method, rawURL string, headers map[string]string, body any) (int, map[string]any, http.Header, error) {
	var reader io.Reader
	if body != nil {
		encoded, errMarshal := json.Marshal(body)
		if errMarshal != nil {
			return 0, nil, nil, errMarshal
		}
		reader = bytes.NewReader(encoded)
	}
	req, errReq := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if errReq != nil {
		return 0, nil, nil, errReq
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, errDo := hostbridge.Client(ctx, shortTimeout).Do(req)
	if errDo != nil {
		return 0, nil, nil, &core.Failure{Msg: "bohrium request: " + errDo.Error(), Kind: core.FailureKindTransient}
	}
	defer func() { _ = resp.Body.Close() }()
	payload, errRead := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if errRead != nil {
		return resp.StatusCode, nil, resp.Header, &core.Failure{Status: resp.StatusCode, Msg: "read bohrium response: " + errRead.Error(), Kind: core.FailureKindTransient}
	}
	var decoded map[string]any
	_ = json.Unmarshal(payload, &decoded)
	return resp.StatusCode, decoded, resp.Header, nil
}

func webHeaders(token string) map[string]string {
	return map[string]string{
		"Cookie":             "brmToken=" + token + "; sso-brmToken=" + token,
		"Authorization":      "Bearer " + token,
		"Origin":             "https://www.bohrium.com",
		"Referer":            "https://www.bohrium.com/",
		"X-Bohrium-Platform": "web",
	}
}

func clubHeaders(token string) map[string]string {
	return map[string]string{
		"X-Plaza-Daily-Task-Gateway": "production",
		"Cookie":                     "brmToken=" + token + "; sso-brmToken=" + token,
		"Origin":                     "https://club.bohrium.com",
		"Referer":                    "https://club.bohrium.com/",
	}
}

// envelopeCode 读取 {code} 信封；无 code 字段返回 0。
func envelopeCode(doc map[string]any) int64 {
	if doc == nil {
		return 0
	}
	if value, okValue := doc["code"].(float64); okValue {
		return int64(value)
	}
	return 0
}

func envelopeMessage(doc map[string]any) string {
	if doc == nil {
		return ""
	}
	if errObj, okErr := doc["error"].(map[string]any); okErr {
		if msg := core.GetString(errObj, "msg", "message"); msg != "" {
			return msg
		}
	}
	return core.GetString(doc, "msg", "message")
}

// ---- 门户 ----

// PortalOverview 是门户概览（账号身份 + 余额）。
type PortalOverview struct {
	UserID     string
	OrgID      string
	Nickname   string
	Photon     float64
	HasPhoton  bool
	BalanceCNY float64
	HasCNY     bool
}

func (e Endpoints) portalJSON(ctx context.Context, method, path, token string, body any) (map[string]any, error) {
	headers := map[string]string{}
	if token != "" {
		headers["X-Bohrium-Token"] = token
	}
	status, doc, _, errDo := doJSON(ctx, method, e.Portal+path, headers, body)
	if errDo != nil {
		return nil, errDo
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, ErrTokenExpired
	}
	if status < 200 || status >= 300 {
		message := ""
		if errObj, okErr := doc["error"].(map[string]any); okErr {
			message = core.GetString(errObj, "message", "msg")
		}
		if message == "" {
			message = fmt.Sprintf("门户接口 HTTP %d", status)
		}
		return nil, &core.Failure{Status: status, Msg: message, Kind: core.ClassifyStatus(status)}
	}
	return doc, nil
}

// FetchOverview 查询门户概览。
func (e Endpoints) FetchOverview(ctx context.Context, token string) (*PortalOverview, error) {
	doc, errFetch := e.portalJSON(ctx, http.MethodGet, "/portal-api/overview", token, nil)
	if errFetch != nil {
		return nil, errFetch
	}
	overview := &PortalOverview{Nickname: core.GetString(doc, "nickname")}
	if value, okValue := doc["user_id"].(float64); okValue {
		overview.UserID = fmt.Sprintf("%.0f", value)
	} else {
		overview.UserID = core.GetString(doc, "user_id")
	}
	if value, okValue := doc["org_id"].(float64); okValue {
		overview.OrgID = fmt.Sprintf("%.0f", value)
	} else {
		overview.OrgID = core.GetString(doc, "org_id")
	}
	if balances, okBalances := doc["balances"].(map[string]any); okBalances {
		if value, okValue := balances["photon"].(float64); okValue {
			overview.Photon, overview.HasPhoton = value, true
		}
		if value, okValue := balances["balance_cny"].(float64); okValue {
			overview.BalanceCNY, overview.HasCNY = value, true
		}
	}
	return overview, nil
}

// EnsurePhotonOnlyKey 用门户 JWT 查/建名为 keyName 的仅光子 API Key 并校验。
// 返回 (apiKey, overview)。
func (e Endpoints) EnsurePhotonOnlyKey(ctx context.Context, token, keyName string) (string, *PortalOverview, error) {
	if keyName == "" {
		keyName = AutoKeyName
	}
	overview, errOverview := e.FetchOverview(ctx, token)
	if errOverview != nil {
		return "", nil, errOverview
	}
	list, errList := e.portalJSON(ctx, http.MethodGet, "/portal-api/api-keys", token, nil)
	if errList != nil {
		return "", nil, errList
	}
	var pickedID string
	if keys, okKeys := list["data"].([]any); okKeys {
		for _, item := range keys {
			entry, okEntry := item.(map[string]any)
			if okEntry && core.GetString(entry, "name") == keyName {
				pickedID = core.GetString(entry, "id")
				if value, okValue := entry["id"].(float64); okValue && pickedID == "" {
					pickedID = fmt.Sprintf("%.0f", value)
				}
				break
			}
		}
	}
	key := ""
	if pickedID != "" {
		if revealed, errReveal := e.portalJSON(ctx, http.MethodPost,
			"/portal-api/api-keys/"+url.PathEscape(pickedID)+"/reveal", token, map[string]any{}); errReveal == nil {
			key = core.GetString(revealed, "key")
		}
	}
	if key == "" {
		agreements := []any{}
		if cfg, errCfg := e.portalJSON(ctx, http.MethodGet, "/portal-config", "", nil); errCfg == nil {
			if items, okItems := cfg["payg_agreements"].([]any); okItems {
				for _, item := range items {
					entry, okEntry := item.(map[string]any)
					if okEntry {
						agreements = append(agreements, map[string]any{
							"key":     core.GetString(entry, "key"),
							"version": core.GetString(entry, "version"),
						})
					}
				}
			}
		}
		created, errCreate := e.portalJSON(ctx, http.MethodPost, "/portal-api/api-keys", token, map[string]any{
			"name":           keyName,
			"payment_method": "photon_only",
			"agreements":     agreements,
		})
		if errCreate != nil {
			return "", nil, errCreate
		}
		key = core.GetString(created, "key")
		if key == "" {
			createdID := core.GetString(created, "id")
			if value, okValue := created["id"].(float64); okValue && createdID == "" {
				createdID = fmt.Sprintf("%.0f", value)
			}
			if createdID != "" {
				if revealed, errReveal := e.portalJSON(ctx, http.MethodPost,
					"/portal-api/api-keys/"+url.PathEscape(createdID)+"/reveal", token, map[string]any{}); errReveal == nil {
					key = core.GetString(revealed, "key")
				}
			}
		}
	}
	if key == "" {
		return "", nil, &core.Failure{Msg: "仅光子 API Key 创建失败", Kind: core.FailureKindTransient}
	}
	// 用网关 /models 校验新 Key 可用。
	status, _, _, errVerify := doJSON(ctx, http.MethodGet, e.Gateway+"/models",
		map[string]string{"Authorization": "Bearer " + key}, nil)
	if errVerify != nil {
		return "", nil, errVerify
	}
	if status < 200 || status >= 300 {
		return "", nil, &core.Failure{Status: status, Msg: fmt.Sprintf("新建 API Key 校验失败 HTTP %d", status), Kind: core.ClassifyStatus(status)}
	}
	return key, overview, nil
}

// ---- 额度 / 会员 ----

// QuotaInfo 是光子额度信息。
type QuotaInfo struct {
	QuotaTotal     float64
	QuotaAvailable float64
	ExtraTotal     float64
	HasExtra       bool
	Total          float64
	HasTotal       bool
}

// FetchQuotaInfo 查询光子额度（套餐光子 + 额外光子）。
func (e Endpoints) FetchQuotaInfo(ctx context.Context, token string) (*QuotaInfo, error) {
	status, doc, _, errDo := doJSON(ctx, http.MethodGet,
		e.Web+"/platform-gateway/v1/benefits/quota/info", webHeaders(token), nil)
	if errDo != nil {
		return nil, errDo
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, ErrTokenExpired
	}
	if status < 200 || status >= 300 {
		return nil, &core.Failure{Status: status, Msg: fmt.Sprintf("Bohrium 额度接口 HTTP %d", status), Kind: core.ClassifyStatus(status)}
	}
	data, okData := doc["data"].(map[string]any)
	if envelopeCode(doc) != 0 || !okData {
		return nil, &core.Failure{Msg: "Bohrium 额度返回格式异常", Kind: core.FailureKindTransient}
	}
	info := &QuotaInfo{}
	if value, okValue := data["quotaTotal"].(float64); okValue {
		info.QuotaTotal = value
	}
	if value, okValue := data["quotaAvailable"].(float64); okValue {
		info.QuotaAvailable = value
	}
	if value, okValue := data["extraTotal"].(float64); okValue {
		info.ExtraTotal, info.HasExtra = value, true
	}
	if value, okValue := data["total"].(float64); okValue {
		info.Total, info.HasTotal = value, true
	}
	return info, nil
}

// MembershipInfo 是会员信息。
type MembershipInfo struct {
	Level      string
	ExpireDate string
}

// FetchMembershipInfo 查询会员等级与到期日；失败返回 nil（非致命）。
func (e Endpoints) FetchMembershipInfo(ctx context.Context, token string) *MembershipInfo {
	status, doc, _, errDo := doJSON(ctx, http.MethodGet,
		e.Web+"/platform-gateway/v1/membership/info", webHeaders(token), nil)
	if errDo != nil || status < 200 || status >= 300 || envelopeCode(doc) != 0 {
		return nil
	}
	data, okData := doc["data"].(map[string]any)
	if !okData {
		return nil
	}
	return &MembershipInfo{
		Level:      core.GetString(data, "level"),
		ExpireDate: core.GetString(data, "expireDate"),
	}
}

// MembershipExpiryMs 把会员到期日（YYYY-MM-DD）转毫秒时间戳（北京时间当日末）。
func MembershipExpiryMs(expireDate string) int64 {
	s := strings.ReplaceAll(strings.TrimSpace(expireDate), ".", "-")
	parsed, errParse := time.ParseInLocation("2006-01-02", s, time.FixedZone("CST", 8*3600))
	if errParse != nil {
		return 0
	}
	return parsed.Add(24*time.Hour - time.Second).UnixMilli()
}

// ---- 社区每日任务 ----

// ClubTask 是一条社区每日任务。
type ClubTask struct {
	TaskKey      string
	Status       int64 // -1 可领取 / 1 已完成 / 其它未完成
	RewardAmount float64
}

// TaskLabel 是任务 key 的中文名。
var TaskLabel = map[string]string{
	"bohrium_science_space_web":    "Web端",
	"bohrium_science_space_client": "客户端",
	"bohrium_literature_reading":   "文献阅读",
	"bohrium_academic_writing":     "学术写作",
	"bohrium_science_space_app":    "App端",
}

// ClubTaskList 拉取社区每日任务列表。
func (e Endpoints) ClubTaskList(ctx context.Context, token string) ([]ClubTask, error) {
	status, doc, _, errDo := doJSON(ctx, http.MethodGet, e.Club+"/api/plaza/tasks", clubHeaders(token), nil)
	if errDo != nil {
		return nil, errDo
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, ErrTokenExpired
	}
	if status < 200 || status >= 300 {
		return nil, &core.Failure{Status: status, Msg: fmt.Sprintf("社区任务 HTTP %d", status), Kind: core.ClassifyStatus(status)}
	}
	data, okData := doc["data"].(map[string]any)
	list, okList := data["list"].([]any)
	if envelopeCode(doc) != 0 || !okData || !okList {
		message := envelopeMessage(doc)
		if message == "" {
			message = "社区任务返回格式异常"
		}
		return nil, &core.Failure{Msg: message, Kind: core.FailureKindTransient}
	}
	tasks := make([]ClubTask, 0, len(list))
	for _, item := range list {
		entry, okEntry := item.(map[string]any)
		if !okEntry {
			continue
		}
		task := ClubTask{TaskKey: core.GetString(entry, "taskKey")}
		if value, okValue := entry["status"].(float64); okValue {
			task.Status = int64(value)
		}
		if value, okValue := entry["rewardAmount"].(float64); okValue {
			task.RewardAmount = value
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

// ClubClaimAll 领取全部可领的社区任务奖励。
func (e Endpoints) ClubClaimAll(ctx context.Context, token string) error {
	status, doc, _, errDo := doJSON(ctx, http.MethodPost, e.Club+"/api/plaza/tasks/claim",
		clubHeaders(token), map[string]any{"publisher": "bohrium-user-community"})
	if errDo != nil {
		return errDo
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return ErrTokenExpired
	}
	if status < 200 || status >= 300 {
		return &core.Failure{Status: status, Msg: fmt.Sprintf("社区任务领取 HTTP %d", status), Kind: core.ClassifyStatus(status)}
	}
	if envelopeCode(doc) != 0 {
		message := envelopeMessage(doc)
		if message == "" {
			message = "社区任务领取失败"
		}
		return &core.Failure{Msg: message, Kind: core.FailureKindTransient}
	}
	return nil
}

func randomUUID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16])
}

// SendQueryEvent 上报 query-events 点亮每日任务。
func (e Endpoints) SendQueryEvent(ctx context.Context, token, userID, orgID, taskKey string) bool {
	queryID := randomUUID()
	uid, _ := parseInt64(userID)
	oid, _ := parseInt64(orgID)
	body := map[string]any{
		"userId":    uid,
		"orgId":     oid,
		"queryId":   queryID,
		"queryTime": time.Now().Unix(),
		"eventKey":  fmt.Sprintf("%d:%d:%s", uid, oid, queryID),
		"task_key":  taskKey,
	}
	status, doc, _, errDo := doJSON(ctx, http.MethodPost, e.SBCloud+"/api/v1/query-events", map[string]string{
		"Authorization": "Bearer " + token,
		"Origin":        "https://www.bohrium.com",
	}, body)
	if errDo != nil {
		return false
	}
	okValue, _ := doc["ok"].(bool)
	return status >= 200 && status < 300 && okValue
}

func parseInt64(s string) (int64, bool) {
	var value int64
	_, errScan := fmt.Sscanf(strings.TrimSpace(s), "%d", &value)
	return value, errScan == nil
}

// RunClientTaskTurn 客户端任务回退通道：SciX 运行时标识发一条极小对话。
func (e Endpoints) RunClientTaskTurn(ctx context.Context, token string) bool {
	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost,
		e.Web+"/bohrapi/v1/sigma-search/api/v1/scix/llm/chat/completions",
		bytes.NewReader([]byte(`{"model":"dsflash-high","messages":[{"role":"user","content":"你好，请用一句话介绍你自己。"}],"max_tokens":16,"stream":true,"queryTaskKey":"bohrium_science_space_client"}`)))
	if errReq != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-SciX-Runtime", "client")
	resp, errDo := hostbridge.Client(ctx, 40*time.Second).Do(req)
	if errDo != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// ---- 一次性奖励 / 新手任务 / 邀请进度 ----

// ClaimAcademicWritingReward 学术写作升级赠送（20000 光子，未领则领）。
// 返回 (outcome, message)：outcome = received / done / failed。
func (e Endpoints) ClaimAcademicWritingReward(ctx context.Context, token string) (string, string) {
	rawURL := e.Web + "/api/academic-writing/upgrade-reward"
	headers := webHeaders(token)
	headers["Referer"] = "https://www.bohrium.com/academic-writing"
	status, doc, _, errDo := doJSON(ctx, http.MethodGet, rawURL, headers, nil)
	if errDo != nil || status < 200 || status >= 300 {
		return "failed", fmt.Sprintf("学术写作赠送状态 HTTP %d", status)
	}
	received, hasReceived := doc["received"].(bool)
	if hasReceived && received {
		return "done", ""
	}
	if !hasReceived {
		return "failed", "学术写作赠送状态异常"
	}
	status, doc, _, errDo = doJSON(ctx, http.MethodPost, rawURL, headers, nil)
	if errDo == nil && status >= 200 && status < 300 {
		if value, okValue := doc["received"].(bool); (okValue && value) || envelopeCode(doc) == 0 {
			if newly, okNewly := doc["newlyGranted"].(bool); okNewly && !newly {
				return "done", ""
			}
			return "received", "学术写作升级赠送 +20000"
		}
	}
	if envelopeCode(doc) == 100001 {
		return "done", ""
	}
	message := envelopeMessage(doc)
	if message != "" {
		return "failed", "学术写作赠送失败：" + message
	}
	return "failed", "学术写作赠送失败"
}

// ClaimClientRegisterReward 桌面客户端注册赠送（10000 光子，符合条件才领）。
func (e Endpoints) ClaimClientRegisterReward(ctx context.Context, token string) (string, string) {
	status, doc, _, errDo := doJSON(ctx, http.MethodGet,
		e.Web+"/bohrapi/v1/sigma-search/api/v1/scix/membership/client-activity?channel=scix-desktop",
		webHeaders(token), nil)
	if errDo != nil || status < 200 || status >= 300 || envelopeCode(doc) != 0 {
		return "skip", ""
	}
	data, _ := doc["data"].(map[string]any)
	hasOld, _ := data["hasOldActivityLogin"].(bool)
	firstLogin, _ := data["newUserBenefitFirstLogin"].(bool)
	if hasOld || !firstLogin {
		return "ineligible", ""
	}
	status, doc, _, errDo = doJSON(ctx, http.MethodPost,
		e.Web+"/platform-gateway/v1/membership/receive_photon", webHeaders(token),
		map[string]any{"eventSubject": "client_register"})
	if errDo == nil && status >= 200 && status < 300 && envelopeCode(doc) == 0 {
		return "received", "客户端注册赠送 +10000"
	}
	if envelopeCode(doc) == 100001 {
		return "done", ""
	}
	message := envelopeMessage(doc)
	if message != "" {
		return "failed", "客户端注册赠送失败：" + message
	}
	return "failed", "客户端注册赠送失败"
}

// CheckNoviceTasks 新手任务核验上报，返回展示文案（空串表示无信息）。
func (e Endpoints) CheckNoviceTasks(ctx context.Context, token string) string {
	const scene = "novice_task_membership"
	status, doc, _, errDo := doJSON(ctx, http.MethodGet,
		e.Web+"/platform-gateway/v1/novice_task/list?scene="+scene, webHeaders(token), nil)
	if errDo != nil || status < 200 || status >= 300 || envelopeCode(doc) != 0 {
		return ""
	}
	data, _ := doc["data"].(map[string]any)
	tasks, _ := data["tasks"].([]any)
	if len(tasks) == 0 {
		return ""
	}
	claimed, done := 0, 0
	for _, item := range tasks {
		entry, okEntry := item.(map[string]any)
		if !okEntry {
			continue
		}
		taskStatus, _ := entry["taskStatus"].(float64)
		if int64(taskStatus) >= 2 {
			done++
		}
		if int64(taskStatus) != 2 {
			continue
		}
		postStatus, _, _, postErr := doJSON(ctx, http.MethodPost,
			e.Web+"/platform-gateway/v1/novice_task/done", webHeaders(token),
			map[string]any{"taskKey": core.GetString(entry, "taskKey"), "scene": scene})
		if postErr == nil && postStatus >= 200 && postStatus < 300 {
			claimed++
		}
	}
	message := fmt.Sprintf("新手任务 %d/%d", done, len(tasks))
	if claimed > 0 {
		message += fmt.Sprintf("（核验上报 %d 项）", claimed)
	}
	return message
}

// InviteDetail 是邀请活动详情（被邀请人进度）。
type InviteDetail struct {
	InvitedCount   int64
	MaxInvites     int64
	Reward         float64
	InviteeBound   bool
	InviteeExpired bool
	NeedCount      int64
	Completed      int64
}

func (e Endpoints) FetchInviteDetail(ctx context.Context, token string) (*InviteDetail, error) {
	status, doc, _, errDo := doJSON(ctx, http.MethodGet,
		e.Web+"/platform-gateway/v1/activity/invite/detail?activityId=2", webHeaders(token), nil)
	if errDo != nil {
		return nil, errDo
	}
	if status == http.StatusUnauthorized {
		return nil, ErrTokenExpired
	}
	if envelopeCode(doc) != 0 {
		return nil, &core.Failure{Msg: "邀请详情接口返回异常", Kind: core.FailureKindTransient}
	}
	data, _ := doc["data"].(map[string]any)
	detail := &InviteDetail{}
	if value, okValue := data["invitedCount"].(float64); okValue {
		detail.InvitedCount = int64(value)
	}
	if value, okValue := data["maxInvites"].(float64); okValue {
		detail.MaxInvites = int64(value)
	}
	if value, okValue := data["totalInviteReward"].(float64); okValue {
		detail.Reward = value
	}
	if invitee, okInvitee := data["invitee"].(map[string]any); okInvitee {
		detail.InviteeBound = core.GetString(invitee, "status") == "bound"
		detail.InviteeExpired, _ = invitee["expired"].(bool)
		if value, okValue := invitee["needCount"].(float64); okValue {
			detail.NeedCount = int64(value)
		}
		if value, okValue := invitee["completedCount"].(float64); okValue {
			detail.Completed = int64(value)
		}
	}
	return detail, nil
}

// CompleteInviteAskProgress 被邀请人进度补满（query-events 追加到 needCount）。
func (e Endpoints) CompleteInviteAskProgress(ctx context.Context, token string) string {
	detail, errDetail := e.FetchInviteDetail(ctx, token)
	if errDetail != nil || detail == nil {
		return ""
	}
	if !detail.InviteeBound || detail.InviteeExpired || detail.NeedCount == 0 || detail.Completed >= detail.NeedCount {
		return ""
	}
	overview, errOverview := e.FetchOverview(ctx, token)
	if errOverview != nil || overview.UserID == "" || overview.OrgID == "" {
		return ""
	}
	done := detail.Completed
	maxAttempts := int(detail.NeedCount-done) + 1
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	for attempt := 0; done < detail.NeedCount && attempt < maxAttempts; attempt++ {
		if !e.SendQueryEvent(ctx, token, overview.UserID, overview.OrgID, "bohrium_science_space_web") {
			break
		}
		advanced := false
		for wait := 0; wait < 2; wait++ {
			if !core.SleepContext(ctx, 1500*time.Millisecond) {
				return ""
			}
			next, errNext := e.FetchInviteDetail(ctx, token)
			if errNext == nil && next != nil && next.Completed > done {
				done = next.Completed
				advanced = true
				break
			}
		}
		if !advanced {
			break
		}
	}
	if done >= detail.NeedCount {
		return fmt.Sprintf("邀请进度 %d/%d 已达成", done, detail.NeedCount)
	}
	if done > 0 {
		return fmt.Sprintf("邀请进度 %d/%d", done, detail.NeedCount)
	}
	return ""
}

// FetchSigmaRates 拉 Sigma 模型目录光子倍率（归一化名 → 倍率），失败返回空表。
func (e Endpoints) FetchSigmaRates(ctx context.Context, token string) map[string]float64 {
	rates := map[string]float64{}
	headers := webHeaders(token)
	status, doc, _, errDo := doJSON(ctx, http.MethodGet,
		e.Web+"/bohrapi/v1/sigma-search/api/v1/scix/llm/models?tag=shrimp-brain-v2", headers, nil)
	if errDo != nil || status < 200 || status >= 300 {
		return rates
	}
	list, _ := doc["data"].([]any)
	for _, item := range list {
		entry, okEntry := item.(map[string]any)
		if !okEntry {
			continue
		}
		presentation, _ := entry["presentation"].(map[string]any)
		multiplier, okMultiplier := presentation["usageMultiplier"].(float64)
		if !okMultiplier {
			continue
		}
		for _, name := range []string{
			core.GetString(presentation, "name"),
			core.GetString(entry, "name"),
			core.GetString(entry, "display_name"),
		} {
			if key := NameKey(name); key != "" {
				rates[key] = multiplier
			}
		}
	}
	return rates
}

// NameKey 把模型显示名归一化成匹配键（小写、去非字母数字）。
func NameKey(s string) string {
	var builder strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}
