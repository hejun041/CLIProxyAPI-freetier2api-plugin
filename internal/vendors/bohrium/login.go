package bohrium

// 本文件实现邮箱/手机验证码登录与门户 JWT 续期。
//
// 发码必须在官网过图形验证码，插件不发码：控制台验证码表单只登记会话，
// 用户去官网获取验证码后回控制台填写（不要在官网完成登录）。

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"freetier2api-plugin/internal/core"
)

var deviceProfile = base64.StdEncoding.EncodeToString([]byte(
	`{"userAgent":"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36","screenInfo":{"with":1920,"height":1080},"memory":8}`))

// LoginWithVerification 用邮箱/手机验证码登录，返回门户 JWT。
// kind: "email" | "phone"。验证码须先在官网过图形验证码获取（插件不发码）。
func LoginWithVerification(ctx context.Context, kind, account, code string) (string, error) {
	account = strings.TrimSpace(account)
	code = strings.TrimSpace(code)
	if account == "" {
		if kind == "email" {
			return "", &core.Failure{Msg: "请填写邮箱", Kind: core.FailureKindBadParams}
		}
		return "", &core.Failure{Msg: "请填写手机号", Kind: core.FailureKindBadParams}
	}
	if len(code) < 4 || len(code) > 8 {
		return "", &core.Failure{Msg: "请填写收到的数字验证码", Kind: core.FailureKindBadParams}
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return "", &core.Failure{Msg: "请填写收到的数字验证码", Kind: core.FailureKindBadParams}
		}
	}
	path := "/api/account/v2/login/email_code"
	channel := "pc"
	body := map[string]any{
		"businessLine": "bohrium",
		"refer":        map[string]any{},
		"device":       deviceProfile,
		"sceneType":    2,
		"autoRegist":   true,
		"isOversea":    false,
	}
	if kind == "phone" {
		path = "/api/account/v2/login/phone_code"
		channel = "scix-desktop"
		body["phone"] = account
		body["phoneCode"] = code
	} else {
		body["email"] = account
		body["code"] = code
	}
	body["channel"] = channel
	status, doc, header, errDo := doJSON(ctx, http.MethodPost, "https://platform.bohrium.com"+path, map[string]string{
		"X-Bohrium-Platform": "web",
		"Origin":             "https://platform.bohrium.com",
		"Referer":            "https://platform.bohrium.com/login?business=Bohrium",
	}, body)
	if errDo != nil {
		return "", errDo
	}
	if codeNum := envelopeCode(doc); codeNum != 0 {
		message := envelopeMessage(doc)
		if message == "" {
			message = fmt.Sprintf("验证码登录失败（code %d）", codeNum)
		}
		return "", &core.Failure{Status: status, Msg: message, Kind: core.FailureKindCredential}
	}
	token := ""
	if data, okData := doc["data"].(map[string]any); okData {
		token = core.GetString(data, "token", "brmToken", "accessToken")
	}
	if token == "" {
		token = core.GetString(doc, "token")
	}
	if token == "" && header != nil {
		for _, cookie := range header.Values("Set-Cookie") {
			if match := cookiePattern.FindStringSubmatch(cookie); len(match) == 2 {
				if decoded, errDecode := url.QueryUnescape(match[1]); errDecode == nil {
					token = decoded
				} else {
					token = match[1]
				}
				break
			}
		}
	}
	token = ExtractPortalToken(token)
	if token == "" {
		return "", &core.Failure{Status: status, Msg: "验证码登录未返回可用 JWT", Kind: core.FailureKindCredential}
	}
	return token, nil
}

// RenewPortalToken 用 refresh_token 接口续期门户 JWT（旧 token 不吊销）。
// 返回空串表示本次未续期（非致命）；ErrTokenExpired 表示已失效。
func (e Endpoints) RenewPortalToken(ctx context.Context, token string) (string, error) {
	status, doc, _, errDo := doJSON(ctx, http.MethodPost,
		e.Web+"/platform-gateway/v1/account/refresh_token", webHeaders(token),
		map[string]any{"businessLine": "bohrium", "token": token})
	if errDo != nil {
		return "", nil
	}
	if status >= 400 && status < 500 {
		return "", ErrTokenExpired
	}
	if status < 200 || status >= 300 || envelopeCode(doc) != 0 {
		return "", nil
	}
	if data, okData := doc["data"].(map[string]any); okData {
		return ExtractPortalToken(core.GetString(data, "token")), nil
	}
	return "", nil
}
