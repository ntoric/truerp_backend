package audit

import (
	"strings"
	"testing"
	"truerp/pii"
)

func TestEncryptedFieldsInAuditLogs(t *testing.T) {
	enc := func(s string) string { v, _ := pii.Encrypt(s); return v }
	row := func(pan, account string) map[string]interface{} {
		return map[string]interface{}{"name": "Shop", "pan": enc(pan), "account_number": enc(account), "upi_id": ""}
	}
	// Re-encrypting the same value isn't a change; a new value is, unshown.
	diff := diffRows(row("ABCDE1234F", "111"), row("ABCDE1234F", "222"))
	if len(diff) != 1 || diff["account_number"] == nil || strings.Contains(toJSON(diff), "enc:") || strings.Contains(toJSON(diff), "222") {
		t.Errorf("diff = %v", diff)
	}
	if d := diffRows(map[string]interface{}{"pan": ""}, map[string]interface{}{"pan": enc("X")}); d["pan"].(map[string]interface{})["old"] != "" {
		t.Errorf("filling a blank = %v", d)
	}
	// Plain values, from statements that couldn't be read back, at any depth.
	for entity, r := range map[string]map[string]interface{}{
		"store":   {"name": "Shop", "pan": "ABCDE1234F", "upi_id": "shop@upi"},
		"user":    {"name": "Shop", "business": map[string]interface{}{"account_number": "ABCDE1234F"}},
		"payroll": {"name": "Shop", "staff": map[string]interface{}{"aadhar_number": "ABCDE1234F", "x": enc("y")}},
	} {
		redactEncrypted(entity, r)
		if s := toJSON(r); strings.Contains(s, "ABCDE1234F") || strings.Contains(s, "shop@upi") || strings.Contains(s, "enc:") || !strings.Contains(s, "Shop") {
			t.Errorf("%s: %s", entity, s)
		}
	}
	// Other records keep theirs.
	r := map[string]interface{}{"account_number": "42"}
	if redactEncrypted("bank_account", r); r["account_number"] != "42" {
		t.Error("bank account was redacted")
	}
}
