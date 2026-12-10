package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Fast2SMS wallet balance (https://docs.fast2sms.com → Wallet Balance).
// GET <base> with the API key in the "authorization" header returns
// {"return":true,"wallet":"95.5000","sms_count":19}; on failure
// {"return":false,"status_code":412,"message":"Invalid Authentication..."}.
// The key is the store's WhatsApp gateway key when its provider is Fast2SMS.

const defaultFast2SMSWalletURL = "https://www.fast2sms.com/dev/wallet"

var fast2SMSHTTPClient = &http.Client{Timeout: 20 * time.Second}

type fast2SMSWallet struct {
	Balance  float64 `json:"balance"`
	SMSCount *int64  `json:"sms_count,omitempty"`
}

func fast2SMSWalletURL() string {
	if u := strings.TrimSpace(os.Getenv("FAST2SMS_WALLET_URL")); u != "" {
		return u
	}
	return defaultFast2SMSWalletURL
}

// flexNumber parses a JSON number or numeric string ("95.5000").
func flexNumber(raw json.RawMessage) (float64, bool) {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" || s == "null" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

// fetchFast2SMSWallet calls the Fast2SMS wallet API. The key travels only in
// the Authorization header and is never included in errors.
func fetchFast2SMSWallet(ctx context.Context, apiKey string) (fast2SMSWallet, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fast2SMSWalletURL(), nil)
	if err != nil {
		return fast2SMSWallet{}, errors.New("invalid Fast2SMS wallet endpoint")
	}
	req.Header.Set("Authorization", apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := fast2SMSHTTPClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fast2SMSWallet{}, fmt.Errorf("Fast2SMS request failed: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))

	var parsed struct {
		Return   *bool           `json:"return"`
		Wallet   json.RawMessage `json:"wallet"`
		SMSCount json.RawMessage `json:"sms_count"`
		Message  json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), &parsed); err != nil {
		return fast2SMSWallet{}, fmt.Errorf("Fast2SMS returned an unexpected response (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode >= 300 || (parsed.Return != nil && !*parsed.Return) {
		msg := fast2SMSMessageText(parsed.Message)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return fast2SMSWallet{}, fmt.Errorf("Fast2SMS: %s", msg)
	}
	balance, ok := flexNumber(parsed.Wallet)
	if !ok {
		return fast2SMSWallet{}, errors.New("Fast2SMS response has no wallet balance")
	}
	out := fast2SMSWallet{Balance: balance}
	if n, ok := flexNumber(parsed.SMSCount); ok {
		count := int64(n)
		out.SMSCount = &count
	}
	return out, nil
}

// GetFast2SMSWalletBalance returns the Fast2SMS wallet balance for the active
// store's WhatsApp gateway key.
func GetFast2SMSWalletBalance(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	s, _ := loadWhatsAppInvoiceSettings(userID)
	if normalizeWhatsAppProvider(s.Provider) != whatsAppProviderFast2SMS {
		c.JSON(http.StatusBadRequest, gin.H{"error": "This store's WhatsApp provider is not Fast2SMS"})
		return
	}
	if s.EncryptedAPIKey == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Save a Fast2SMS API key first"})
		return
	}
	key, err := utils.Decrypt(s.EncryptedAPIKey)
	if err != nil || strings.TrimSpace(key) == "" {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read the saved Fast2SMS API key"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	wallet, err := fetchFast2SMSWallet(ctx, strings.TrimSpace(key))
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"provider":   whatsAppProviderFast2SMS,
		"balance":    wallet.Balance,
		"currency":   "INR",
		"sms_count":  wallet.SMSCount,
		"fetched_at": time.Now().UTC(),
	})
}
