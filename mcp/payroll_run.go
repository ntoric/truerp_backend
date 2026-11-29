package mcp

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// preview_payroll_run answers "what do I owe each staff member for this
// period?" in one call: calculate_payroll for every (active) staff member,
// plus the payrolls already recorded for days in the period so the model does
// not suggest paying twice. Read-only.

func init() {
	nativeTools["preview_payroll_run"] = previewPayrollRunTool
}

func calendarDay(v any) (time.Time, error) {
	s := strings.TrimSpace(str(v))
	for _, layout := range []string{"2006-01-02", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), nil
		}
	}
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a date (YYYY-MM-DD)", s)
}

type payrollRunRow struct {
	StaffID          string         `json:"staff_id"`
	Name             string         `json:"name"`
	SalaryType       string         `json:"salary_type,omitempty"`
	Preview          map[string]any `json:"preview,omitempty"`
	EstimatedNet     string         `json:"estimated_net,omitempty"`
	ExistingPayrolls []any          `json:"existing_payrolls,omitempty"`
	Warning          string         `json:"warning,omitempty"`
	Error            string         `json:"error,omitempty"`
}

func previewPayrollRunTool(ctx context.Context, s *Server, tc *toolContext, args map[string]any) *toolResult {
	start, err := calendarDay(args["start_date"])
	if err != nil {
		return errorResult(fmt.Errorf("start_date: %w", err))
	}
	end, err := calendarDay(args["end_date"])
	if err != nil {
		return errorResult(fmt.Errorf("end_date: %w", err))
	}
	if end.Before(start) {
		return errorResult(fmt.Errorf("end_date is before start_date"))
	}
	startS, endS := start.Format("2006-01-02"), end.Format("2006-01-02")

	wanted := map[string]bool{}
	if ids, ok := args["staff_ids"].([]any); ok {
		for _, id := range ids {
			wanted[str(id)] = true
		}
	}
	includeInactive, _ := args["include_inactive"].(bool)

	staffData, err := tc.api.get(ctx, "/api/v1/staff", nil)
	if err != nil {
		return errorResult(err)
	}
	var staff []map[string]any
	for _, st := range rowsOf(staffData, "staff") {
		id := str(st["id"])
		switch {
		case len(wanted) > 0 && !wanted[id]:
		case len(wanted) == 0 && !includeInactive && !truthyJS(st["is_active"]):
		default:
			staff = append(staff, st)
			delete(wanted, id)
		}
	}
	if len(wanted) > 0 {
		var missing []string
		for id := range wanted {
			missing = append(missing, id)
		}
		return errorResult(fmt.Errorf("staff not found: %s", strings.Join(missing, ", ")))
	}

	// Payrolls whose period overlaps the run, by staff member.
	payrollData, err := tc.api.get(ctx, "/api/v1/payroll", nil)
	if err != nil {
		return errorResult(err)
	}
	overlapping := map[string][]any{}
	for _, p := range rowsOf(payrollData, "payrolls") {
		if str(p["status"]) == "cancelled" {
			continue
		}
		ps, err1 := calendarDay(p["start_date"])
		pe, err2 := calendarDay(p["end_date"])
		if err1 != nil || err2 != nil || pe.Before(start) || ps.After(end) {
			continue
		}
		sid := str(p["staff_id"])
		overlapping[sid] = append(overlapping[sid], map[string]any{
			"id":             p["id"],
			"payment_number": p["payment_number"],
			"start_date":     day(p["start_date"]),
			"end_date":       day(p["end_date"]),
			"net_salary":     p["net_salary"],
			"paid_amount":    p["paid_amount"],
			"status":         p["status"],
		})
	}

	rows := make([]payrollRunRow, 0, len(staff))
	var total float64
	counted := 0
	for _, st := range staff {
		id := str(st["id"])
		row := payrollRunRow{StaffID: id, Name: str(st["name"]), SalaryType: str(st["salary_type"]), ExistingPayrolls: overlapping[id]}
		calc, err := tc.api.getObject(ctx, "/api/v1/payroll/calculate", map[string]any{"staff_id": id, "start_date": startS, "end_date": endS})
		if err != nil {
			row.Error = err.Error()
			rows = append(rows, row)
			continue
		}
		row.Preview = calc
		row.EstimatedNet = inr(calc["estimated_net"])
		if len(row.ExistingPayrolls) > 0 {
			row.Warning = "already has a payroll covering part of this period; check before creating another"
		} else {
			total += jsNumber(calc["estimated_net"])
			counted++
		}
		rows = append(rows, row)
	}

	return s.asResult(map[string]any{
		"period":    map[string]string{"start_date": startS, "end_date": endS},
		"staff":     len(rows),
		"to_pay":    counted,
		"total_due": inr(total),
		"note":      "Preview only; nothing was saved. total_due excludes staff who already have a payroll in this period. Create payrolls with create_payroll after the user confirms.",
		"breakdown": rows,
	})
}
