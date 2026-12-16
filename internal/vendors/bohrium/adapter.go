package bohrium

// 本文件把玻尔 Bohrium 协议适配成 core.Vendor。
//
// 能力面（逻辑移植自 magpie 玻尔插件 v0.7.3）：
//   - 账号添加：API Key（控制台通用入口）/ brmToken 凭据 JSON 导入
//     （Refresh 自动查/建仅光子 Key）/ 手机或邮箱验证码登录
//     （验证码先在官网过图形验证码获取，插件不发码）；
//   - chat 走模型网关（OpenAI 形状，原样透传）；
//   - 模型目录静态表兜底 + 实时拉取，倍率取 Sigma 目录；
//   - 光子额度查询（套餐光子 + 额外光子 + 余额）；
//   - 每日任务（社区任务 + 一次性赠送 + 新手任务 + 邀请进度）；
//   - brmToken 自动续期。
//
// 纯 API Key 账号只能调模型：无余额/签到/每日任务（入口按账号关掉）。

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

type adapter struct {
	*core.NativeAdapter[*Credential]
	endpoints Endpoints
	credits   core.CreditTable
}

// Instances 构造玻尔实例（只有一个，无区域之分）。
func Instances(env core.Env) []core.Vendor {
	inst := &adapter{endpoints: defaultEndpoints()}
	inst.NativeAdapter = core.NewNativeAdapter(core.NativeSpec[*Credential]{
		Meta: core.Meta{VendorID: VendorID, VendorName: VendorName, VendorRegion: "cn"},
		Env:  env,
		Extract: func(c *core.Credential) (*Credential, bool) {
			native, ok := c.Native.(*Credential)
			return native, ok
		},
		ParseSeed: func(raw []byte, fileName string) (core.CredentialSeed, *Credential, error) {
			native, errParse := ParseCredential(raw)
			if errParse != nil {
				return core.CredentialSeed{}, nil, errParse
			}
			label := core.FirstNonEmpty(native.LabelValue(), native.UIDValue(),
				core.MaskToken(core.FirstNonEmpty(native.APIKeyValue(), native.BrmTokenValue())))
			authMode := "apikey"
			if native.BrmTokenValue() != "" {
				authMode = "oauth"
			}
			return core.CredentialSeed{
				VendorID:  VendorID,
				Label:     label,
				FileID:    core.FileIDFromFileName(fileName),
				UID:       native.UIDValue(),
				Token:     native.APIKeyValue(),
				ExpiresAt: native.ExpiresAtValue(),
				AuthMode:  authMode,
			}, native, nil
		},
		RefreshNative: func(ctx context.Context, native *Credential) (core.NativeRefresh[*Credential], error) {
			changed, errRefresh := inst.refreshCredential(ctx, native)
			if errRefresh != nil {
				return core.NativeRefresh[*Credential]{}, errRefresh
			}
			return core.NativeRefresh[*Credential]{
				Native:    native,
				Token:     native.APIKeyValue(),
				ExpiresAt: native.ExpiresAtValue(),
				Changed:   changed,
			}, nil
		},
		MergeNative: func(original []byte, native *Credential) ([]byte, error) {
			return MergeCredentialJSON(original, native)
		},
	})
	return []core.Vendor{inst}
}

// Configure 解析玻尔专属配置（各域基址覆盖）。
func (v *adapter) Configure(_ core.Settings, raw map[string]string) {
	v.endpoints.Gateway = baseURL(raw["bohrium_gateway_base_url"], DefaultGatewayBase)
	v.endpoints.Portal = baseURL(raw["bohrium_portal_base_url"], DefaultPortalBase)
	v.endpoints.Web = baseURL(raw["bohrium_web_base_url"], DefaultWebBase)
	v.endpoints.Club = baseURL(raw["bohrium_club_base_url"], DefaultClubBase)
	v.endpoints.SBCloud = baseURL(raw["bohrium_sbcloud_base_url"], DefaultSBCloudBase)
}

// Match 判断一份凭证是否属于本供应商。
func (v *adapter) Match(fileName, provider string, raw map[string]any) bool {
	return LooksLikeCredential(raw, fileName, provider)
}

// AuthMode 实现 core.AuthModeReporter：凭证本身是敏感材料，页面脱敏展示。
func (v *adapter) AuthMode() string { return "apikey" }

// refreshCredential 续期/补齐凭证：
//   - 只有 brmToken 没有 api_key：自动查/建仅光子 Key；
//   - brmToken 临近过期（7 天内）：refresh_token 续期。
func (v *adapter) refreshCredential(ctx context.Context, native *Credential) (bool, error) {
	token := native.BrmTokenValue()
	if token == "" {
		return false, nil
	}
	changed := false
	if native.APIKeyValue() == "" {
		key, overview, errEnsure := v.endpoints.EnsurePhotonOnlyKey(ctx, token, native.KeyNameValue())
		if errEnsure != nil {
			return false, errEnsure
		}
		uid, label := "", ""
		if overview != nil {
			uid, label = overview.UserID, overview.Nickname
		}
		changed = native.ApplyUpdate(key, "", core.JWTExpiry(token), uid, label) || changed
	}
	expiresAt := native.ExpiresAtValue()
	if expiresAt == 0 {
		expiresAt = core.JWTExpiry(token)
	}
	if expiresAt > 0 && expiresAt-time.Now().Unix() < 7*24*3600 {
		next, errRenew := v.endpoints.RenewPortalToken(ctx, token)
		if errRenew != nil {
			return changed, errRenew
		}
		if next != "" && next != token {
			changed = native.ApplyUpdate("", next, core.JWTExpiry(next), "", "") || changed
		}
	}
	return changed, nil
}

// ---- 模型 ----

// StaticModels 返回模型目录：有可用 Key 时实时拉取，失败退回静态表。
func (v *adapter) StaticModels(ctx context.Context) ([]pluginapi.ModelInfo, error) {
	if native := v.probeCredential(); native != nil {
		if models, errModels := v.modelsForNative(ctx, native); errModels == nil && len(models) > 0 {
			return models, nil
		}
	}
	return v.modelsToPluginAPI(StaticModelList()), nil
}

// RefreshModels 实现 core.ModelRefresher：绕过缓存打一次上游。
func (v *adapter) RefreshModels(ctx context.Context) ([]pluginapi.ModelInfo, error) {
	return v.StaticModels(ctx)
}

// ModelsForAuth 返回该凭证可用的模型。
func (v *adapter) ModelsForAuth(ctx context.Context, cred *core.Credential) ([]pluginapi.ModelInfo, error) {
	native, errNative := v.Native(cred)
	if errNative != nil {
		return nil, errNative
	}
	models, errModels := v.modelsForNative(ctx, native)
	if errModels != nil {
		// Key 失效如实上报；其它失败退回静态表保持可用。
		if failure, okFailure := errModels.(*core.Failure); okFailure && failure.Kind == core.FailureKindCredential {
			return nil, core.ToPluginError(errModels)
		}
		return v.modelsToPluginAPI(StaticModelList()), nil
	}
	if len(models) == 0 {
		return v.modelsToPluginAPI(StaticModelList()), nil
	}
	return models, nil
}

func (v *adapter) modelsForNative(ctx context.Context, native *Credential) ([]pluginapi.ModelInfo, error) {
	apiKey := native.APIKeyValue()
	if apiKey == "" {
		return v.modelsToPluginAPI(StaticModelList()), nil
	}
	models, errModels := v.endpoints.FetchLiveModels(ctx, apiKey)
	if errModels != nil {
		return nil, errModels
	}
	// 倍率：有 brmToken 时取 Sigma 目录，按归一化名映射。
	if token := native.BrmTokenValue(); token != "" && len(models) > 0 {
		rates := v.endpoints.FetchSigmaRates(ctx, token)
		if len(rates) > 0 {
			credits := map[string]string{}
			for _, model := range models {
				rate, okRate := rates[NameKey(model.Name)]
				if !okRate {
					rate, okRate = rates[NameKey(model.ID)]
				}
				if okRate {
					credits[model.ID] = fmt.Sprintf("%.2fX", rate)
				}
			}
			v.credits.Replace(credits)
		}
	}
	return v.modelsToPluginAPI(models), nil
}

func (v *adapter) modelsToPluginAPI(models []Model) []pluginapi.ModelInfo {
	return core.ConvertModels(models, func(model Model) (core.ModelDescriptor, bool) {
		id := strings.TrimSpace(model.ID)
		if id == "" {
			return core.ModelDescriptor{}, false
		}
		return core.ModelDescriptor{
			ID:                 id,
			Name:               core.FirstNonEmpty(model.Name, id),
			Description:        "玻尔 Bohrium 上游模型",
			ContextLength:      model.ContextLength,
			MaxOutputTokens:    model.MaxOutputTokens,
			Efforts:            model.Efforts,
			SupportsTools:      model.SupportsTools,
			SupportsImages:     model.SupportsImages,
			CanDisableThinking: !model.Reasoning,
		}, true
	})
}

// ModelCredits 实现 core.CreditsProvider。
func (v *adapter) ModelCredits() map[string]string {
	return v.credits.Snapshot()
}

func (v *adapter) probeCredential() *Credential {
	native, okNative := core.ProbeNativeCredential(v.Env, VendorID, func(cred *core.Credential) (*Credential, bool) {
		value, okValue := cred.Native.(*Credential)
		return value, okValue
	})
	if !okNative {
		return nil
	}
	return native
}

// ---- 执行 ----

func (v *adapter) apiKeyFor(ctx context.Context, native *Credential) (string, error) {
	if key := native.APIKeyValue(); key != "" {
		return key, nil
	}
	// 只有 brmToken 的账号：首次调用时自动查/建 Key。
	if _, errRefresh := v.refreshCredential(ctx, native); errRefresh != nil {
		return "", errRefresh
	}
	key := native.APIKeyValue()
	if key == "" {
		return "", &core.Failure{Msg: "账号没有可用的 API Key（纯 brmToken 导入后自动建 Key 失败）", Kind: core.FailureKindCredential}
	}
	return key, nil
}

// Execute 执行一次非流式对话。
func (v *adapter) Execute(ctx context.Context, cred *core.Credential, req *core.ExecuteRequest) (*pluginapi.ExecutorResponse, error) {
	native, errNative := v.Native(cred)
	if errNative != nil {
		return nil, errNative
	}
	apiKey, errKey := v.apiKeyFor(ctx, native)
	if errKey != nil {
		return nil, core.ToPluginError(errKey)
	}
	payload, errChat := v.endpoints.Chat(ctx, ChatRequest{APIKey: apiKey, Body: req.Payload})
	if errChat != nil {
		return nil, core.ToPluginError(errChat)
	}
	return &pluginapi.ExecutorResponse{
		Payload: payload,
		Headers: map[string][]string{"Content-Type": {core.ContentTypeJSON}},
	}, nil
}

// ExecuteStream 执行一次流式对话。
func (v *adapter) ExecuteStream(ctx context.Context, cred *core.Credential, req *core.ExecuteRequest, sink core.StreamSink) error {
	native, errNative := v.Native(cred)
	if errNative != nil {
		return errNative
	}
	apiKey, errKey := v.apiKeyFor(ctx, native)
	if errKey != nil {
		return core.ToPluginError(errKey)
	}
	resp, errStream := v.endpoints.ChatStream(ctx, ChatRequest{APIKey: apiKey, Body: req.Payload})
	if errStream != nil {
		return core.ToPluginError(errStream)
	}
	defer func() { _ = resp.Body.Close() }()
	return hostbridge.ForwardRawSSE(resp.Body, sink.Emit)
}

// ---- 额度 ----

// Quota 查询光子额度（需要 brmToken）。
func (v *adapter) Quota(ctx context.Context, cred *core.Credential) (*pluginapi.QuotaFetchResponse, error) {
	native, errNative := v.Native(cred)
	if errNative != nil {
		return nil, errNative
	}
	token := native.BrmTokenValue()
	if token == "" {
		return nil, core.NewPluginError("quota_unsupported",
			"纯 API Key 账号无额度接口：导入 brmToken 后可查光子余额", http.StatusNotImplemented)
	}
	info, errInfo := v.endpoints.FetchQuotaInfo(ctx, token)
	if errInfo != nil {
		// 额度接口失败时退回门户概览的余额。
		overview, errOverview := v.endpoints.FetchOverview(ctx, token)
		if errOverview != nil {
			return nil, core.ToPluginError(errInfo)
		}
		summary := []pluginapi.QuotaMetric{}
		if overview.HasPhoton {
			summary = append(summary, pluginapi.QuotaMetric{
				Key: "photon", Label: "光子", Value: overview.Photon, Format: "number",
			})
		}
		return &pluginapi.QuotaFetchResponse{
			Subscription: &pluginapi.QuotaSubscription{Plan: "photon_only", TierName: "按量计费 · 仅光子"},
			Summary:      summary,
		}, nil
	}
	membership := v.endpoints.FetchMembershipInfo(ctx, token)
	tierName := "按量计费 · 仅光子"
	if membership != nil && membership.Level != "" {
		tierName = membership.Level + " · 仅光子"
		if membership.ExpireDate != "" {
			tierName += "（有效期至 " + membership.ExpireDate + "）"
		}
	}
	summary := []pluginapi.QuotaMetric{}
	if info.QuotaTotal > 0 {
		summary = append(summary, pluginapi.QuotaMetric{
			Key: "photon_plan_remain", Label: "会员光子可用", Value: info.QuotaAvailable, Format: "number",
		}, pluginapi.QuotaMetric{
			Key: "photon_plan_total", Label: "会员光子总额", Value: info.QuotaTotal, Format: "number",
		})
	}
	if info.HasExtra {
		summary = append(summary, pluginapi.QuotaMetric{
			Key: "photon_extra", Label: "额外光子", Value: info.ExtraTotal, Format: "number",
		})
	}
	if info.HasTotal {
		summary = append(summary, pluginapi.QuotaMetric{
			Key: "photon_total", Label: "光子合计", Value: info.Total, Format: "number",
		})
	}
	if overview, errOverview := v.endpoints.FetchOverview(ctx, token); errOverview == nil && overview.HasCNY && overview.BalanceCNY > 0 {
		summary = append(summary, pluginapi.QuotaMetric{
			Key: "balance_cny", Label: "账户余额", Value: overview.BalanceCNY, Format: "currency", Currency: "CNY",
		})
	}
	return &pluginapi.QuotaFetchResponse{
		Subscription: &pluginapi.QuotaSubscription{Plan: "photon_only", TierName: tierName},
		Summary:      summary,
	}, nil
}

// ---- 签到 / 每日任务 ----

func (v *adapter) SupportsCheckin() bool { return true }

// SupportsCheckinFor 纯 API Key 账号没有每日任务入口。
func (v *adapter) SupportsCheckinFor(cred *core.Credential) bool {
	native, errNative := v.Native(cred)
	return errNative == nil && native.BrmTokenValue() != ""
}

// CheckinUnsupportedReason 返回不可签到的可读原因。
func (v *adapter) CheckinUnsupportedReason(cred *core.Credential) string {
	if v.SupportsCheckinFor(cred) {
		return ""
	}
	return "纯 API Key 账号无法做每日任务；导入 brmToken 后可用"
}

// Checkin 执行一遍每日任务。
func (v *adapter) Checkin(ctx context.Context, cred *core.Credential) (*core.CheckinResult, error) {
	native, errNative := v.Native(cred)
	if errNative != nil {
		return nil, errNative
	}
	token := native.BrmTokenValue()
	if token == "" {
		return &core.CheckinResult{
			Already:     true,
			NotRecorded: true,
			Message:     "未填门户 Token，无法调用社区任务",
		}, nil
	}
	result, errRun := v.endpoints.RunDaily(ctx, token)
	if errRun != nil {
		return nil, core.ToPluginError(errRun)
	}
	return result, nil
}

// TaskSpecs 实现 core.TaskCatalogProvider：注册「玻尔每日任务」任务族。
func (v *adapter) TaskSpecs() []core.TaskSpec {
	return []core.TaskSpec{
		{
			Kind:         TaskKindDaily,
			Label:        "玻尔每日任务",
			Description:  "社区每日任务领取与点亮、一次性赠送、新手任务、邀请进度补满",
			DefaultHours: []int{8},
		},
	}
}

// RunScheduled 实现 core.ScheduledRunner。
func (v *adapter) RunScheduled(ctx context.Context, cred *core.Credential, kind string) (string, error) {
	if kind != TaskKindDaily {
		return "", nil
	}
	result, errCheckin := v.Checkin(ctx, cred)
	if errCheckin != nil {
		return "", errCheckin
	}
	if result == nil {
		return "", nil
	}
	return result.Message, nil
}

// RunAllTasks 执行一键任务（每日任务一条）。
func (v *adapter) RunAllTasks(ctx context.Context, cred *core.Credential) []core.AutoTaskResult {
	if !v.SupportsCheckinFor(cred) {
		return []core.AutoTaskResult{{
			Code:    AutoTaskCodeDaily,
			Status:  "skipped",
			Message: v.CheckinUnsupportedReason(cred),
		}}
	}
	result, errCheckin := v.Checkin(ctx, cred)
	if errCheckin != nil {
		return []core.AutoTaskResult{{Code: AutoTaskCodeDaily, Status: "error", Message: core.ToPluginError(errCheckin).Error()}}
	}
	if result == nil {
		return nil
	}
	status := "done"
	if result.Already {
		status = "skipped"
	}
	return []core.AutoTaskResult{{Code: AutoTaskCodeDaily, Status: status, Message: result.Message, Credit: result.Credit}}
}

// RunTask 执行单条任务。
func (v *adapter) RunTask(ctx context.Context, cred *core.Credential, code string) (core.TaskRunResult, error) {
	if strings.TrimSpace(code) != AutoTaskCodeDaily {
		return core.TaskRunResult{Status: "skipped", Message: "该供应商没有这条任务"}, nil
	}
	rows := v.RunAllTasks(ctx, cred)
	if len(rows) == 0 {
		return core.TaskRunResult{Status: "skipped", Message: "没有可执行的动作"}, nil
	}
	return core.TaskRunResult{Status: rows[0].Status, Message: rows[0].Message, Credit: rows[0].Credit}, nil
}

// ---- 验证码登录（core.SMSLoginProvider）----
//
// 玻尔发码必须在官网过图形验证码，插件不发码：SendLoginCode 只登记会话，
// 用户去官网获取短信/邮箱验证码后回控制台填写（不要在官网完成登录）。
// 手机号字段也接受邮箱（自动切邮箱验证码登录）。

// SendLoginCode 登记验证码登录会话（不实际发码，见上方说明）。
func (v *adapter) SendLoginCode(_ context.Context, phone string) (string, error) {
	account := strings.TrimSpace(phone)
	if account == "" {
		return "", core.NewPluginError("login_bad_params", "请填写手机号或邮箱", http.StatusBadRequest)
	}
	return "manual:" + account, nil
}

// VerifyLoginCode 用验证码完成登录：换门户 JWT → 查/建仅光子 Key → 落盘凭证。
func (v *adapter) VerifyLoginCode(ctx context.Context, _ string, phone, code string) ([]byte, string, error) {
	account := strings.TrimSpace(phone)
	kind := "phone"
	if strings.Contains(account, "@") {
		kind = "email"
	}
	token, errLogin := LoginWithVerification(ctx, kind, account, code)
	if errLogin != nil {
		return nil, "", core.ToPluginError(errLogin)
	}
	// 桌面端注册赠送（符合条件才领，失败不阻断登录）。
	_, _ = v.endpoints.ClaimClientRegisterReward(ctx, token)
	key, overview, errEnsure := v.endpoints.EnsurePhotonOnlyKey(ctx, token, AutoKeyName)
	if errEnsure != nil {
		return nil, "", core.ToPluginError(errEnsure)
	}
	credential := &Credential{
		APIKey:    key,
		BrmToken:  token,
		ExpiresAt: core.JWTExpiry(token),
		KeyName:   AutoKeyName,
	}
	if overview != nil {
		credential.UID = overview.UserID
		credential.Label = overview.Nickname
	}
	if credential.Label == "" && kind == "phone" {
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, account)
		if len(digits) >= 4 {
			credential.Label = "尾号" + digits[len(digits)-4:]
		}
	}
	storageJSON, errStorage := credential.StorageJSON()
	if errStorage != nil {
		return nil, "", core.NewPluginError("login_failed", "构建凭证失败："+errStorage.Error(), http.StatusInternalServerError)
	}
	label := core.FirstNonEmpty(credential.Label, credential.UID, account)
	return storageJSON, label, nil
}

// 编译期断言：适配器实际具备的供应商能力。
var (
	_ core.Vendor              = (*adapter)(nil)
	_ core.AuthModeReporter    = (*adapter)(nil)
	_ core.CheckinProvider     = (*adapter)(nil)
	_ core.CheckinCapability   = (*adapter)(nil)
	_ core.Configurable        = (*adapter)(nil)
	_ core.CreditsProvider     = (*adapter)(nil)
	_ core.ModelsProvider      = (*adapter)(nil)
	_ core.ModelRefresher      = (*adapter)(nil)
	_ core.QuotaProvider       = (*adapter)(nil)
	_ core.Refresher           = (*adapter)(nil)
	_ core.SMSLoginProvider    = (*adapter)(nil)
	_ core.StorageMerger       = (*adapter)(nil)
	_ core.TaskCatalogProvider = (*adapter)(nil)
	_ core.TaskRunner          = (*adapter)(nil)
)
