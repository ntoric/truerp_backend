package controllers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/google/uuid"
)

func fakeFast2SMSWallet(t *testing.T, wantKey string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != wantKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"return":false,"status_code":412,"message":"Invalid Authentication, Check Authorization Key"}`))
			return
		}
		_, _ = w.Write([]byte(`{"return":true,"wallet":"95.5000","sms_count":19}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("FAST2SMS_WALLET_URL", srv.URL)
}

func saveGateway(t *testing.T, scope uuid.UUID, provider, key string) {
	t.Helper()
	enc := ""
	if key != "" {
		enc, _ = utils.Encrypt(key)
	}
	if err := utils.DB.Create(&models.WhatsAppInvoiceSettings{ID: uuid.New(), UserID: scope,
		Provider: provider, EncryptedAPIKey: enc, PhoneNumberID: "111"}).Error; err != nil {
		t.Fatal(err)
	}
}

func TestFast2SMSWalletBalance(t *testing.T) {
	setupIntegrationsTestDB(t)
	fakeFast2SMSWallet(t, "good-key")

	ok := uuid.New()
	saveGateway(t, ok, whatsAppProviderFast2SMS, "good-key")
	code, out := callIntegration(t, GetFast2SMSWalletBalance, http.MethodGet, ok, "super_admin", nil)
	if code != http.StatusOK || out["balance"] != 95.5 || out["sms_count"] != float64(19) {
		t.Fatalf("wallet = %d %v", code, out)
	}

	bad := uuid.New()
	saveGateway(t, bad, whatsAppProviderFast2SMS, "wrong-key")
	code, out = callIntegration(t, GetFast2SMSWalletBalance, http.MethodGet, bad, "super_admin", nil)
	if code != http.StatusBadGateway || out["error"] != "Fast2SMS: Invalid Authentication, Check Authorization Key" {
		t.Fatalf("bad key = %d %v", code, out)
	}

	meta := uuid.New()
	saveGateway(t, meta, whatsAppProviderCloud, "meta-token")
	if code, _ = callIntegration(t, GetFast2SMSWalletBalance, http.MethodGet, meta, "super_admin", nil); code != http.StatusBadRequest {
		t.Fatalf("non-Fast2SMS provider = %d, want 400", code)
	}

	noKey := uuid.New()
	saveGateway(t, noKey, whatsAppProviderFast2SMS, "")
	if code, _ = callIntegration(t, GetFast2SMSWalletBalance, http.MethodGet, noKey, "super_admin", nil); code != http.StatusBadRequest {
		t.Fatalf("missing key = %d, want 400", code)
	}
}
