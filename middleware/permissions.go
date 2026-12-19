package middleware

import (
	"log"
	"net/http"
	"strings"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// permissionRules maps every authenticated API route to the permissions that
// allow it. Each line is "METHODS PATH: permissions": any one listed permission
// is enough, the first matching line wins, and a trailing /* matches the path
// itself and everything below it. METHODS is *, or a comma-separated list.
//
// "open" needs no permission: the data is needed by every page, belongs to the
// caller, or the route has its own SuperAdminRequired check.
//
// Reads of shared lists (products, parties, ...) also accept the permissions of
// the forms that look things up in them; hiding the list page itself is up to
// the client. Routes without a line are refused (see routes/permissions_test.go).
const permissionRules = `
* /auth/*: open
* /oauth/*: open
* /page-features/*: open
* /announcements/*: open
* /support-requests/*: open
* /support-settings/*: open
* /chat-access/*: open
* /stores/*: open
* /admin/*: open
* /developer-settings/*: open
GET /audit/retention: open
GET /audit/*: audit.read
* /audit/*: open
* /customer-portal/*: customer_portal.manage
* /shop-app/*: open
* /downloads: open
GET /app-update: open
* /migration/*: open
* /my-plan/*: plan.manage

GET /business: open
* /business/*: settings.update

POST /invoices: invoices.create pos.use
POST /invoices/check-stock: $sell
POST /invoices/download-pdf: invoices.print
POST /invoices/import/csv: data.import
POST /invoices/:id/whatsapp: invoices.print pos.use
POST /invoices/:id/telegram: invoices.print pos.use
GET /invoices/next-number: $sell
GET /invoices/:id/pdf: invoices.print pos.use
PATCH /invoices/:id/status: invoices.update invoices.cancel
POST /invoices/:id/attachments: invoices.create invoices.update
DELETE /invoices/:id/attachments/:attachmentId: invoices.update
GET /invoices: invoices.read payments.create payment_outs.create sales_returns.create sales_returns.update credit_notes.create credit_notes.update delivery_challans.convert einvoice.manage
GET /invoices/stats: invoices.read
GET /invoices/*: invoices.read invoices.update invoices.print payments.create sales_returns.create sales_returns.update credit_notes.create credit_notes.update einvoice.manage pos.use
PUT /invoices/:id: invoices.update
DELETE /invoices/:id: invoices.delete

GET /invoice-templates/*: open
* /invoice-templates/*: settings.print

POST /quotations: estimates.create
POST /quotations/:id/convert: estimates.convert
GET /quotations/next-number: estimates.read estimates.create estimates.update
GET /quotations/*: estimates.read estimates.update estimates.convert
PUT /quotations/:id: estimates.update
DELETE /quotations/:id: estimates.delete
POST /quotations/*: estimates.update

* /customer-statements/*: parties.balances

GET /payments/next-number: payments.read payments.create
GET /payments/*: payments.read
POST /payments: payments.create
POST /payments/import/csv: data.import
POST /payments/:id/cancel: payments.update payments.delete
DELETE /payments/:id: payments.delete

POST /documents/bulk-export: invoices.print reports.export
* /documents/*: open

GET /payment-outs: payment_outs.read
POST /payment-outs: payment_outs.create
POST /payment-outs/:id/cancel: payment_outs.update payment_outs.delete
DELETE /payment-outs/:id: payment_outs.delete

GET /expenses/next-number: expenses.read expenses.create
GET /expenses/*: expenses.read expenses.update
POST /expenses: expenses.create
PUT /expenses/:id: expenses.update
POST /expenses/:id/cancel: expenses.update expenses.delete
DELETE /expenses/:id: expenses.delete
POST /expenses/import/csv: data.import

GET /expense-categories/*: expenses.read expenses.create expenses.update expense_categories.manage reports.read
* /expense-categories/*: expense_categories.manage

GET /dashboard/stats: dashboard.read
GET /dashboard/recent-invoices: dashboard.read
GET /dashboard/recent-payments: dashboard.read
GET /dashboard/top-parties: dashboard.financials reports.read
GET /dashboard/sales-report: reports.read
GET /dashboard/gst-report: gst.read
GET /dashboard/daily-report: reports.read
GET /dashboard/periodic-report: reports.read
GET /dashboard/stock-report: reports.read
GET /dashboard/top-selling-items: reports.read
GET /dashboard/party-balance-report: reports.read+parties.balances
GET /dashboard/profit-loss-report: reports.profit
GET /dashboard/billwise-profit-report: reports.profit
GET /dashboard/invoice-profit/:id: reports.profit
GET /dashboard/product-profit-report: reports.profit
GET /dashboard/daily-profit-report: reports.profit
POST /dashboard/daily-profit-report/refresh: reports.profit
GET /dashboard/daily-report/*: reports.read+reports.export
GET /dashboard/periodic-report/*: reports.read+reports.export
GET /dashboard/stock-report/*: reports.read+reports.export+products.cost_price
GET /dashboard/top-selling-items/*: reports.read+reports.export
GET /dashboard/profit-loss-report/*: reports.profit+reports.export
GET /dashboard/billwise-profit-report/*: reports.profit+reports.export
GET /dashboard/daily-profit-report/*: reports.profit+reports.export
GET /dashboard/party-balance-report/email-settings: reports.read settings.read
GET /dashboard/party-balance-report/*: reports.read+reports.export+parties.balances
GET /dashboard/report-email-settings/*: reports.read settings.read
PUT,POST /dashboard/*: settings.update

GET /reports/tax: reports.read gst.read
GET /reports/*: reports.read

GET /categories/*: products.read products.create products.update categories.manage inventory.read inventory.adjust reports.read discounts.read b2b_shop.manage $sell $buy
* /categories/*: categories.manage

GET /pos/sessions: pos.sessions
GET /pos/sessions/*: pos.use pos.sessions
* /pos/sessions/*: pos.use
* /pos/drafts/*: pos.use

GET /inventory/stocks/search: products.read inventory.read inventory.adjust inventory.transfer $sell $buy
GET /inventory/stocks/products/:id: products.read products.update inventory.read inventory.adjust inventory.transfer $sell $buy
GET /inventory/items: products.read inventory.read inventory.adjust inventory.transfer $sell $buy
POST /inventory/stocks/reserve: inventory.adjust
POST /inventory/transfers/*: inventory.transfer
GET /inventory/transfers/*: inventory.read inventory.transfer
GET /inventory/valuation: inventory.read+products.cost_price
GET /inventory/*: inventory.read inventory.adjust
* /inventory/*: inventory.adjust

GET /serial-numbers/*: inventory.read inventory.adjust products.read $sell $buy
* /serial-numbers/*: inventory.adjust products.update

GET /warehouses/:id/stock: inventory.read warehouses.manage
GET /warehouses/*: inventory.read inventory.adjust inventory.transfer warehouses.manage products.read products.create products.update reports.read $sell $buy
* /warehouses/*: warehouses.manage

GET /purchase/bills/vendor/:vendorId/recent-products: $buy
GET /purchase/bills: purchases.read payment_outs.create purchase_returns.create purchase_returns.update debit_notes.create debit_notes.update
GET /purchase/bills/stats: purchases.read
GET /purchase/*: purchases.read purchases.update payment_outs.create purchase_returns.create purchase_returns.update debit_notes.create debit_notes.update
POST /purchase/bills/labels: purchases.read products.read
POST /purchase/bills/download-pdf: purchases.read
POST /purchase/bills/download-source: purchases.read
POST /purchase/bills/:id/cancel: purchases.cancel
POST /purchase/bills/import/csv: data.import
POST /purchase/orders/:id/submit: purchases.create purchases.update
POST /purchase/receipts/:id/submit: purchases.create purchases.update
POST /purchase/parse-bill-ai: purchases.create purchase_returns.create
POST /purchase/*: purchases.create
PUT /purchase/*: purchases.update
DELETE /purchase/*: purchases.delete

GET /gst/hsn-rates: open
GET /gst/hsn-search: open
GET /gst/state-codes: open
POST /gst/validate-gstin: open
POST /gst/calculate: open
POST /gst/convert-price: open
GET /gst/einvoice/*: einvoice.manage gst.read
GET /gst/ewaybill/*: einvoice.manage gst.read
* /gst/einvoice/*: einvoice.manage
* /gst/ewaybill/*: einvoice.manage
GET /gst/export/*: gst.file
GET /gst/*: gst.read gst.file
* /gst/*: gst.file

GET /zatca/settings: settings.read settings.update einvoice.manage
PUT /zatca/settings: settings.update einvoice.manage
POST /zatca/onboard: settings.update einvoice.manage
POST /zatca/reset: settings.update einvoice.manage
GET /zatca/documents: einvoice.manage gst.read
GET /zatca/documents/:id/xml: einvoice.manage gst.read invoices.read
POST /zatca/documents/:id/retry: einvoice.manage
GET /zatca/invoices/:id: invoices.read invoices.print pos.use
GET /tax/settings: open
GET /tax/profiles: open
POST /tax/calculate: open
GET /tax/summary: gst.read gst.file reports.read
GET /tax/vat-return: gst.read gst.file
PUT /tax/settings: settings.update
GET /tax-exemptions/*: open
GET /tax-rules/*: open
GET /tax-rates/*: open
* /tax-exemptions/*: settings.update
* /tax-rules/*: settings.update
* /tax-rates/*: settings.update

GET /accounting/profit-loss: accounting.read reports.profit
GET /accounting/*: accounting.read accounting.manage
* /accounting/*: accounting.manage

GET /notifications/preferences: open
PUT /notifications/preferences/:type: open
GET /notifications/*: notifications.read notifications.reminders
PUT /notifications/read-all: notifications.read
PUT /notifications/:id/read: notifications.read
DELETE /notifications/:id: notifications.read
* /notifications/*: notifications.reminders

GET /compliance/audit-logs/*: audit.read
* /compliance/roles/*: roles.manage
GET /compliance/permissions: roles.manage
PUT /compliance/permissions/super-admin-only: open
GET /compliance/backups: data.export
POST /compliance/backups: data.export
* /compliance/*: settings.developer

GET /loyalty/settings: open
GET /loyalty/card-design: loyalty.read loyalty.redeem loyalty.manage pos.use
PUT /loyalty/*: loyalty.manage
GET /loyalty/cards/*: loyalty.read loyalty.redeem loyalty.manage pos.use parties.create parties.update
POST /loyalty/cards/generate: loyalty.manage
POST /loyalty/cards/*: loyalty.manage loyalty.redeem pos.use parties.create parties.update
DELETE /loyalty/cards/:id: loyalty.manage
POST /loyalty/calculate-redemption: loyalty.redeem loyalty.manage
GET /loyalty/parties/:party_id: loyalty.read loyalty.redeem loyalty.manage pos.use
POST /loyalty/parties/:party_id/adjust: loyalty.manage
GET /loyalty/*: loyalty.read loyalty.manage

GET /parties: $party
GET /parties/stats: parties.read
GET /parties/pdf: parties.read+reports.export+parties.balances
POST /parties: parties.create
POST /parties/import/csv: parties.import
POST /parties/bulk/delete: parties.delete
POST /parties/bulk/update-category: parties.update
GET /parties/:id: $party
PUT /parties/:id: parties.update
DELETE /parties/:id: parties.delete
GET /parties/:id/telegram: parties.read parties.update invoices.print
DELETE /parties/:id/telegram: parties.update
* /parties/*: parties.balances

GET /sales-returns/*: sales_returns.read sales_returns.update payment_outs.create
POST /sales-returns: sales_returns.create
POST /sales-returns/:id/process: sales_returns.create sales_returns.update
POST /sales-returns/:id/cancel: sales_returns.cancel
PUT /sales-returns/:id: sales_returns.update
DELETE /sales-returns/:id: sales_returns.delete

GET /delivery-challans/next-number: delivery_challans.read delivery_challans.create
GET /delivery-challans/*: delivery_challans.read delivery_challans.update delivery_challans.convert
POST /delivery-challans: delivery_challans.create
PUT /delivery-challans/:id: delivery_challans.update delivery_challans.convert
DELETE /delivery-challans/:id: delivery_challans.delete

GET /credit-notes/next-number: credit_notes.read credit_notes.create
GET /credit-notes/*: credit_notes.read credit_notes.update payment_outs.create
POST /credit-notes: credit_notes.create
POST /credit-notes/:id/issue: credit_notes.create credit_notes.update
POST /credit-notes/:id/cancel: credit_notes.update credit_notes.delete
PUT /credit-notes/:id: credit_notes.update
DELETE /credit-notes/:id: credit_notes.delete

GET /purchase-returns/*: purchase_returns.read purchase_returns.update
POST /purchase-returns: purchase_returns.create
POST /purchase-returns/:id/process: purchase_returns.create purchase_returns.update
POST /purchase-returns/:id/cancel: purchase_returns.cancel
PUT /purchase-returns/:id: purchase_returns.update
DELETE /purchase-returns/:id: purchase_returns.delete

GET /debit-notes/next-number: debit_notes.read debit_notes.create
GET /debit-notes/*: debit_notes.read debit_notes.update
POST /debit-notes: debit_notes.create
POST /debit-notes/:id/issue: debit_notes.create debit_notes.update
POST /debit-notes/:id/cancel: debit_notes.update debit_notes.delete
PUT /debit-notes/:id: debit_notes.update
DELETE /debit-notes/:id: debit_notes.delete

GET /cash-bank/accounts: cash_bank.read cash_bank.manage payments.create payment_outs.create expenses.create expenses.update payroll.run payroll.advances $sell $buy
GET /cash-bank/payment-method-mappings: cash_bank.read cash_bank.manage payments.create payment_outs.create expenses.create expenses.update payroll.run payroll.advances $sell $buy
GET /cash-bank/*: cash_bank.read cash_bank.manage
DELETE /cash-bank/transactions/:id: cash_bank.delete
* /cash-bank/*: cash_bank.manage

GET /partners/*: profit_distribution.read profit_distribution.manage
* /partners/*: profit_distribution.manage
GET /profit-distributions/*: profit_distribution.read profit_distribution.manage
* /profit-distributions/*: profit_distribution.manage

GET /my-work: my_work.attendance my_work.mark my_work.salary my_work.payroll my_work.advances my_work.request
GET /my-work/attendance: my_work.attendance
POST /my-work/attendance: my_work.mark
POST /my-work/attendance/check-out: my_work.mark
GET /my-work/salary: my_work.salary
GET /my-work/payroll: my_work.payroll
GET /my-work/advances: my_work.advances
GET /my-work/advance-requests: my_work.request my_work.advances
POST /my-work/advance-requests: my_work.request
POST /my-work/advance-requests/:id/withdraw: my_work.request

GET /staff/login-accounts: staff.update+staff.salary
PUT /staff/:id/login: staff.update+staff.salary
* /staff/advance-requests/*: payroll.advances
GET /staff/balances: payroll.read payroll.run payroll.advances staff.salary
GET /staff/:id/balance: payroll.read payroll.run payroll.advances staff.salary
GET /staff/deductions/*: payroll.read payroll.run payroll.advances staff.salary
GET /staff/advances/*: payroll.read payroll.run payroll.advances staff.salary
GET /staff/extras/*: payroll.read payroll.run payroll.advances staff.salary
* /staff/deductions/*: payroll.advances
* /staff/advances/*: payroll.advances
* /staff/extras/*: payroll.advances
GET /staff/*: staff.read staff.update attendance.read attendance.mark payroll.read payroll.run payroll.advances
POST /staff: staff.create
POST /staff/bulk/delete: staff.delete
POST /staff/bulk/update-status: staff.update
PUT /staff/:id: staff.update
DELETE /staff/:id: staff.delete

GET /attendance/*: attendance.read attendance.mark
* /attendance/*: attendance.mark

GET /payroll/*: payroll.read payroll.run
* /payroll/*: payroll.run

GET /settings/reminders: notifications.read notifications.reminders settings.read
* /settings/reminders/*: notifications.reminders settings.update
* /settings/ca-sharing/*: settings.ca_share
GET /settings/whatsapp-invoice/logs: invoices.print settings.read settings.update
GET /settings/telegram/logs: invoices.print settings.read settings.update
GET /settings/party-statement: parties.balances settings.read settings.update
GET /settings/scheduled-messages/*: settings.read settings.update
GET /settings/users: users.read users.create users.update users.delete
POST /settings/users/:id/reset-password: users.update
POST /settings/users: users.create
PUT /settings/users/:id: users.update
DELETE /settings/users/:id: users.delete
POST /settings/change-password: open
PUT /settings/attendance-reminder: attendance.reminders
PUT /settings/print: settings.print
PUT /settings/invoice: settings.print settings.update
GET /settings/*: open
* /settings/*: settings.update

GET /user-management/overview: users.read users.create users.update users.delete
GET /user-management/activity-logs: audit.read
* /user-management/2fa/*: open

GET /products/export/*: products.read+reports.export+products.cost_price
POST /products/import/*: products.import
GET /products/generate-item-code: products.create products.update $buy
GET /products/next-plu: products.create products.update $buy
GET /products/check-item-code: products.create products.update $buy
GET /products/check-plu: products.create products.update $buy
GET /products/units: open
GET /products/:id/print-label: products.read
POST /products/:id/print-label: products.read
POST /products/print-labels: products.read
POST /products: products.create
GET /products/*: products.read products.create products.update inventory.read inventory.adjust inventory.transfer b2b_shop.manage b2b_orders.manage discounts.read reports.read $sell $buy
PUT /products/:id: products.update
DELETE /products/:id: products.delete
POST /products/*: products.create products.update
* /product-images/*: products.create products.update
GET /product-variants/:id: products.read products.update $sell $buy
* /product-variants/*: products.update

* /drafts/*: products.create products.update $sell $buy
POST /sync/sync: invoices.create invoices.update payments.create inventory.adjust pos.use
* /sync/*: invoices.create invoices.update payments.create inventory.adjust pos.use

GET /sms-marketing/*: marketing.read marketing.send
* /sms-marketing/*: marketing.send
GET /email-marketing/*: marketing.read marketing.send
* /email-marketing/*: marketing.send
GET /whatsapp-marketing/*: marketing.read marketing.send
* /whatsapp-marketing/*: marketing.send
GET /marketing/channels: marketing.read marketing.send marketing.channels
GET /marketing/*: marketing.read marketing.send
* /marketing/*: marketing.send

GET /sale-discount-settings: open
PUT /sale-discount-settings: discounts.manage
GET /discounts/*: discounts.read discounts.manage
GET /promotions: discounts.read discounts.manage $sell
* /promotions/*: discounts.manage

* /printer/*: invoices.print pos.use estimates.read payments.read purchases.read products.read reports.read settings.print

GET /b2b-shop/orders/export: b2b_orders.read b2b_orders.manage
GET /b2b-shop/orders/*: b2b_orders.read b2b_orders.manage
* /b2b-shop/orders/*: b2b_orders.manage
* /b2b-shop/*: b2b_shop.manage
`

// ruleGroups are the $names usable in permissionRules.
var ruleGroups = map[string]string{
	"$sell": "invoices.create invoices.update estimates.create estimates.update estimates.convert " +
		"delivery_challans.create delivery_challans.update delivery_challans.convert sales_returns.create sales_returns.update " +
		"credit_notes.create credit_notes.update pos.use b2b_orders.manage",
	"$buy": "purchases.create purchases.update purchase_returns.create purchase_returns.update debit_notes.create debit_notes.update",
	"$party": "parties.read parties.create parties.update parties.balances payments.create payment_outs.create marketing.read " +
		"marketing.send loyalty.read loyalty.manage reports.read einvoice.manage $sell $buy",
}

type permissionRule struct {
	methods string
	path    string
	prefix  bool
	open    bool
	anyOf   [][]string // each inner list must be held completely
}

var parsedPermissionRules = parsePermissionRules()

func parsePermissionRules() []permissionRule {
	var rules []permissionRule
	for _, line := range strings.Split(permissionRules, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		head, perms, _ := strings.Cut(line, ": ")
		methods, path, ok := strings.Cut(head, " ")
		if !ok || perms == "" {
			panic("bad permission rule: " + line)
		}
		r := permissionRule{methods: methods, path: "/api/v1" + path}
		if strings.HasSuffix(r.path, "/*") {
			r.prefix, r.path = true, strings.TrimSuffix(r.path, "/*")
		}
		if perms == "open" {
			r.open = true
		} else {
			for strings.Contains(perms, "$") {
				for name, list := range ruleGroups {
					perms = strings.ReplaceAll(perms, name, list)
				}
			}
			for _, alt := range strings.Fields(perms) {
				r.anyOf = append(r.anyOf, strings.Split(alt, "+"))
			}
		}
		rules = append(rules, r)
	}
	return rules
}

func findPermissionRule(method, fullPath string) *permissionRule {
	if method == http.MethodHead {
		method = http.MethodGet
	}
	for i := range parsedPermissionRules {
		r := &parsedPermissionRules[i]
		if r.methods != "*" && !strings.Contains(","+r.methods+",", ","+method+",") {
			continue
		}
		if fullPath == r.path || (r.prefix && strings.HasPrefix(fullPath, r.path+"/")) {
			return r
		}
	}
	return nil
}

// RoutePermissions returns the permission sets that allow a route; any one set
// is enough. ok is false when no rule covers the route.
func RoutePermissions(method, fullPath string) (anyOf [][]string, open, ok bool) {
	r := findPermissionRule(method, fullPath)
	if r == nil {
		return nil, false, false
	}
	return r.anyOf, r.open, true
}

// permissionDenied writes the standard refusal.
func permissionDenied(c *gin.Context) {
	c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
		"error": "You don't have permission to do this. Ask your administrator for access.",
		"code":  "permission_denied",
	})
}

// enforcePermissions loads the caller's access and checks the route against
// permissionRules. It returns false after refusing the request.
func enforcePermissions(c *gin.Context, actorID, scopeUserID uuid.UUID, tokenRole string) bool {
	fullPath := c.FullPath()
	if !strings.HasPrefix(fullPath, "/api/v1/") {
		return true
	}
	var access utils.Access
	if tokenRole == "portal" {
		access = utils.NewAccess() // customers are never staff
	} else {
		var err error
		if access, err = utils.LoadAccess(utils.DB, actorID, scopeUserID); err != nil {
			log.Printf("permissions: load access for %s: %v", actorID, err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "Failed to check permissions"})
			return false
		}
		// Demoted since login: the old token must not keep super admin reach.
		if utils.IsSuperAdminRole(tokenRole) != access.All {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Your role has changed. Please sign in again."})
			return false
		}
	}
	utils.SetAccess(c, access)

	rule := findPermissionRule(c.Request.Method, fullPath)
	if access.All || (rule != nil && rule.open) {
		return true
	}
	if rule != nil {
		for _, set := range rule.anyOf {
			held := true
			for _, key := range set {
				held = held && access.CanAny(key)
			}
			if held {
				return true
			}
		}
	}
	permissionDenied(c)
	return false
}
