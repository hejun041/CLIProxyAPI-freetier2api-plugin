package bohrium

import (
	"context"
	"strings"
	"testing"

	"freetier2api-plugin/internal/core"
)

const fakeJWT = "eyJhbGciOiJIUzI1NiJ9.eyJleHAiOjE5MDAwMDAwMDB9.signaturepart"

func TestParseAPIKeyOnly(t *testing.T) {
	cred, errParse := ParseCredential([]byte(`{"type":"freetier","vendor":"bohrium","api_key":"cpa_test123","label":"账号1"}`))
	if errParse != nil {
		t.Fatal(errParse)
	}
	if cred.APIKeyValue() != "cpa_test123" || cred.BrmTokenValue() != "" || cred.LabelValue() != "账号1" {
		t.Fatalf("unexpected credential: %+v", cred)
	}
}

func TestParseBrmTokenOnly(t *testing.T) {
	cred, errParse := ParseCredential([]byte(`{"vendor":"bohrium","brm_token":"` + fakeJWT + `"}`))
	if errParse != nil {
		t.Fatal(errParse)
	}
	if cred.BrmTokenValue() != fakeJWT || cred.APIKeyValue() != "" {
		t.Fatalf("unexpected credential: %+v", cred)
	}
	if cred.ExpiresAtValue() != 1900000000 {
		t.Fatalf("expires from JWT exp, got %d", cred.ExpiresAtValue())
	}
}

func TestParseMagpieExport(t *testing.T) {
	raw := `{"type":"api","key":"cpa_abc","accountId":"bohr07a273","uid":"4242","metadata":{"brmToken":"` + fakeJWT + `","keyName":"magpie key","displayName":"bohr07a273"}}`
	cred, errParse := ParseCredential([]byte(raw))
	if errParse != nil {
		t.Fatal(errParse)
	}
	if cred.APIKeyValue() != "cpa_abc" || cred.BrmTokenValue() != fakeJWT ||
		cred.UIDValue() != "4242" || cred.LabelValue() != "bohr07a273" {
		t.Fatalf("unexpected credential: %+v", cred)
	}
}

func TestParseMissing(t *testing.T) {
	if _, errParse := ParseCredential([]byte(`{"vendor":"bohrium"}`)); errParse == nil {
		t.Fatal("expected error for empty credential")
	}
}

func TestLooksLikeCredential(t *testing.T) {
	cases := []struct {
		name     string
		raw      map[string]any
		fileName string
		want     bool
	}{
		{"filename", nil, "bohrium-123.json", true},
		{"vendor field", map[string]any{"vendor": "bohrium", "api_key": "x"}, "a.json", true},
		{"other vendor", map[string]any{"vendor": "raccoon", "api_key": "cpa_x"}, "a.json", false},
		{"cpa key", map[string]any{"api_key": "cpa_xyz"}, "a.json", true},
		{"brm token", map[string]any{"brm_token": fakeJWT}, "a.json", true},
		{"unrelated", map[string]any{"api_key": "sk-123"}, "a.json", false},
		{"empty", nil, "a.json", false},
	}
	for _, tc := range cases {
		if got := LooksLikeCredential(tc.raw, tc.fileName, core.ProviderKey); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestExtractPortalToken(t *testing.T) {
	if got := ExtractPortalToken("Bearer " + fakeJWT); got != fakeJWT {
		t.Errorf("bearer: %q", got)
	}
	if got := ExtractPortalToken("brmToken=" + fakeJWT + "; sso-brmToken=x"); got != fakeJWT {
		t.Errorf("cookie: %q", got)
	}
	if got := ExtractPortalToken(`{"brmToken":"` + fakeJWT + `"}`); got != fakeJWT {
		t.Errorf("json: %q", got)
	}
	if got := ExtractPortalToken("not a token"); got != "" {
		t.Errorf("garbage: %q", got)
	}
}

func TestStaticModels(t *testing.T) {
	models := StaticModelList()
	if len(models) != 32 {
		t.Fatalf("expected 32 chat models, got %d", len(models))
	}
	seen := map[string]bool{}
	for _, model := range models {
		if model.ID == "" || seen[model.ID] {
			t.Fatalf("bad model id %q", model.ID)
		}
		seen[model.ID] = true
	}
	if !seen["deepseek-v4.1-flash-1214"] {
		t.Fatal("missing deepseek-v4.1-flash-1214")
	}
}

func TestAdapterStaticModelsNoCredential(t *testing.T) {
	vendors := Instances(core.Env{})
	if len(vendors) != 1 || vendors[0].ID() != VendorID {
		t.Fatalf("unexpected instances: %+v", vendors)
	}
	models, errModels := vendors[0].StaticModels(context.Background())
	if errModels != nil {
		t.Fatal(errModels)
	}
	if len(models) != 32 {
		t.Fatalf("expected 32 models without credential, got %d", len(models))
	}
}

func TestCheckinCapabilityByCredential(t *testing.T) {
	vendor := Instances(core.Env{})[0]
	apiOnly, errParse := vendor.Parse([]byte(`{"vendor":"bohrium","api_key":"cpa_x"}`), "bohrium-a.json")
	if errParse != nil {
		t.Fatal(errParse)
	}
	if core.SupportsCheckinFor(vendor, apiOnly) {
		t.Fatal("api-key-only account must not support checkin")
	}
	if core.CheckinUnsupportedReason(vendor, apiOnly) == "" {
		t.Fatal("expected unsupported reason")
	}
	full, errParse := vendor.Parse([]byte(`{"vendor":"bohrium","api_key":"cpa_x","brm_token":"`+fakeJWT+`"}`), "bohrium-b.json")
	if errParse != nil {
		t.Fatal(errParse)
	}
	if !core.SupportsCheckinFor(vendor, full) {
		t.Fatal("brmToken account must support checkin")
	}
}

func TestMergeCredentialJSONPreservesUserFields(t *testing.T) {
	cred := &Credential{APIKey: "cpa_new", BrmToken: fakeJWT, UID: "7", Label: "nick"}
	merged, errMerge := MergeCredentialJSON(
		[]byte(`{"vendor":"bohrium","brm_token":"old","note":"keep me","disabled":true}`), cred)
	if errMerge != nil {
		t.Fatal(errMerge)
	}
	text := string(merged)
	for _, want := range []string{`"api_key": "cpa_new"`, `"note": "keep me"`, `"disabled": true`, `"uid": "7"`} {
		if !strings.Contains(text, want) {
			t.Errorf("merged missing %s:\n%s", want, text)
		}
	}
}

func TestSendLoginCodeManual(t *testing.T) {
	vendor := Instances(core.Env{})[0]
	sms, okSMS := core.As[core.SMSLoginProvider](vendor)
	if !okSMS {
		t.Fatal("adapter must implement SMSLoginProvider")
	}
	sessionKey, errSend := sms.SendLoginCode(context.Background(), "13800000000")
	if errSend != nil {
		t.Fatal(errSend)
	}
	if sessionKey != "manual:13800000000" {
		t.Fatalf("unexpected session key %q", sessionKey)
	}
	if _, errSend := sms.SendLoginCode(context.Background(), "  "); errSend == nil {
		t.Fatal("expected error for empty account")
	}
}
