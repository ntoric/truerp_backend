package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"
)

func callJSON(t *testing.T, f fixture, tok, sid, tool, args string) map[string]any {
	t.Helper()
	res := f.call(t, tok, sid, tool, args)
	if res.IsError {
		t.Fatalf("%s: %s", tool, text(res))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text(res)), &out); err != nil {
		t.Fatalf("%s: not an object: %s", tool, text(res))
	}
	return out
}

func TestHRPartialUpdates(t *testing.T) {
	f := setup(t)
	tok := f.token(t, f.owner, "read write")
	sid := f.open(t, "?toolsets=hr", tok)

	st := callJSON(t, f, tok, sid, "create_staff", `{"name":"Ravi","phone":"9876543210","pan_number":"ABCDE1234F","salary":15000,"salary_type":"monthly"}`)
	id := st["id"].(string)

	// Changing only the salary must not blank other fields or deactivate.
	callJSON(t, f, tok, sid, "update_staff", `{"id":"`+id+`","salary":20000}`)
	got := callJSON(t, f, tok, sid, "get_staff", `{"id":"`+id+`"}`)
	if got["salary"] != 20000.0 || got["phone"] != "9876543210" || got["pan_number"] != "ABCDE1234F" || got["is_active"] != true {
		t.Fatalf("update_staff clobbered fields: %v", got)
	}

	// Advance: a reason-only edit keeps amount, date and mode.
	adv := callJSON(t, f, tok, sid, "create_staff_advance", `{"staff_id":"`+id+`","amount":2000,"advance_date":"2026-11-05T00:00:00+05:30","payment_mode":"cash"}`)
	advID := adv["id"].(string)
	callJSON(t, f, tok, sid, "update_staff_advance", `{"id":"`+advID+`","reason":"Festival"}`)
	got = callJSON(t, f, tok, sid, "get_staff_advance", `{"id":"`+advID+`"}`)
	if got["reason"] != "Festival" || got["amount"] != 2000.0 || got["pending_amount"] != 2000.0 ||
		got["payment_mode"] != "cash" || !strings.HasPrefix(got["advance_date"].(string), "2026-11-0") {
		t.Fatalf("update_staff_advance clobbered fields: %v", got)
	}

	// Once recovery has started the advance is locked against edits.
	callJSON(t, f, tok, sid, "recover_staff_advance", `{"id":"`+advID+`","recovery_amount":500}`)
	if res := f.call(t, tok, sid, "update_staff_advance", `{"id":"`+advID+`","reason":"Changed"}`); !res.IsError || !strings.Contains(text(res), "recovered") {
		t.Fatalf("update_staff_advance on a recovered advance should fail: %s", text(res))
	}
	got = callJSON(t, f, tok, sid, "get_staff_advance", `{"id":"`+advID+`"}`)
	if got["reason"] != "Festival" || got["recovered_amount"] != 500.0 || got["pending_amount"] != 1500.0 {
		t.Fatalf("recovered advance changed: %v", got)
	}

	// Payroll: a notes-only edit keeps date, bonus and payments.
	pr := callJSON(t, f, tok, sid, "create_payroll", `{"staff_id":"`+id+`","payment_date":"2026-11-30T18:00:00+05:30",
		"start_date":"2026-11-01T00:00:00+05:30","end_date":"2026-11-30T00:00:00+05:30",
		"basic_salary":20000,"bonus":1000,"paid_amount":21000,"payment_mode":"cash"}`)
	prID := pr["id"].(string)
	callJSON(t, f, tok, sid, "update_payroll", `{"id":"`+prID+`","notes":"November"}`)
	got = callJSON(t, f, tok, sid, "get_payroll", `{"id":"`+prID+`"}`)
	if got["notes"] != "November" || got["bonus"] != 1000.0 || got["payment_mode"] != "cash" ||
		!strings.HasPrefix(got["payment_date"].(string), "2026-11-30") || got["paid_amount"] != pr["paid_amount"] {
		t.Fatalf("update_payroll clobbered fields: %v (created %v)", got, pr)
	}

	// The end date of a list filter is inclusive (payment at 18:00 on the 30th).
	res := f.call(t, tok, sid, "list_payrolls", `{"start_date":"2026-11-01","end_date":"2026-11-30"}`)
	if res.IsError || !strings.Contains(text(res), prID) {
		t.Fatalf("list_payrolls dropped the last day: %s", text(res))
	}

	// calculate_payroll accepts RFC 3339 as well as YYYY-MM-DD.
	if res := f.call(t, tok, sid, "calculate_payroll", `{"staff_id":"`+id+`","start_date":"2026-12-01T00:00:00+05:30","end_date":"2026-12-31"}`); res.IsError {
		t.Fatalf("calculate_payroll: %s", text(res))
	}
}

func TestPreviewPayrollRun(t *testing.T) {
	f := setup(t)
	tok := f.token(t, f.owner, "read write")
	sid := f.open(t, "?toolsets=hr", tok)

	a := callJSON(t, f, tok, sid, "create_staff", `{"name":"Asha","salary":30000,"salary_type":"monthly"}`)["id"].(string)
	b := callJSON(t, f, tok, sid, "create_staff", `{"name":"Bala","salary":30000,"salary_type":"monthly"}`)["id"].(string)
	gone := callJSON(t, f, tok, sid, "create_staff", `{"name":"Gone","salary":9000}`)["id"].(string)
	callJSON(t, f, tok, sid, "bulk_update_staff_status", `{"ids":["`+gone+`"],"is_active":false}`)
	if res := f.call(t, tok, sid, "bulk_mark_attendance", `{"date":"2026-11-03","attendance":[{"staff_id":"`+a+`","status":"present"},{"staff_id":"`+b+`","status":"present"}]}`); res.IsError {
		t.Fatalf("bulk_mark_attendance: %s", text(res))
	}
	// Bala is already paid for November.
	callJSON(t, f, tok, sid, "create_payroll", `{"staff_id":"`+b+`","payment_date":"2026-11-30T18:00:00+05:30",
		"start_date":"2026-11-01T00:00:00+05:30","end_date":"2026-11-30T00:00:00+05:30","basic_salary":30000,"paid_amount":30000,"payment_mode":"cash"}`)

	before := f.call(t, tok, sid, "list_payrolls", `{}`)
	out := callJSON(t, f, tok, sid, "preview_payroll_run", `{"start_date":"2026-11-01","end_date":"2026-11-30"}`)
	if out["staff"] != 2.0 || out["to_pay"] != 1.0 {
		t.Fatalf("want 2 active staff, 1 to pay: %v", out)
	}
	rows := out["breakdown"].([]any)
	for _, r := range rows {
		row := r.(map[string]any)
		if row["error"] != nil {
			t.Fatalf("row error: %v", row)
		}
		if (row["staff_id"] == b) != (row["warning"] != nil) {
			t.Errorf("already-paid warning wrong for %v", row)
		}
	}
	if after := f.call(t, tok, sid, "list_payrolls", `{}`); text(after) != text(before) {
		t.Error("preview_payroll_run changed payroll data")
	}

	// A read-only token can preview; unknown staff ids are reported.
	ro := f.token(t, f.owner, "read")
	roSid := f.open(t, "?toolsets=hr", ro)
	callJSON(t, f, ro, roSid, "preview_payroll_run", `{"start_date":"2026-11-01","end_date":"2026-11-30","staff_ids":["`+a+`"]}`)
	if res := f.call(t, ro, roSid, "preview_payroll_run", `{"start_date":"2026-11-01","end_date":"2026-11-30","staff_ids":["00000000-0000-0000-0000-000000000001"]}`); !res.IsError {
		t.Error("unknown staff id was not reported")
	}
}
