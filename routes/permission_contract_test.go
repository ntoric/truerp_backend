package routes

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// permissionContract names, for every permission, a route it decides. With
// every other permission but not this one the route must be refused; with only
// the listed ones it must be reached. Permissions marked "body" depend on the
// request content and are covered by TestBodyPermissions.
var permissionContract = map[string]string{
	"dashboard.read": "GET /dashboard/stats", "dashboard.financials": "body",
	"invoices.read": "GET /invoices/stats", "invoices.create": "body", "invoices.update": "PUT /invoices/:id",
	"invoices.delete": "DELETE /invoices/:id", "invoices.cancel": "body", "invoices.print": "POST /invoices/download-pdf",
	"invoices.change_price": "body", "invoices.discount": "body", "invoices.backdate": "body",
	"estimates.read": "body", "estimates.create": "POST /quotations", "estimates.update": "PUT /quotations/:id",
	"estimates.delete": "DELETE /quotations/:id", "estimates.convert": "POST /quotations/:id/convert",
	"delivery_challans.read": "body", "delivery_challans.create": "POST /delivery-challans", "delivery_challans.update": "body",
	"delivery_challans.delete": "DELETE /delivery-challans/:id", "delivery_challans.convert": "body",
	"sales_returns.read": "body", "sales_returns.create": "POST /sales-returns", "sales_returns.update": "PUT /sales-returns/:id",
	"sales_returns.delete": "DELETE /sales-returns/:id", "sales_returns.cancel": "POST /sales-returns/:id/cancel",
	"credit_notes.read": "body", "credit_notes.create": "POST /credit-notes", "credit_notes.update": "PUT /credit-notes/:id",
	"credit_notes.delete": "DELETE /credit-notes/:id",
	"payments.read":       "GET /payments", "payments.create": "POST /payments", "payments.update": "body", "payments.delete": "DELETE /payments/:id",
	"discounts.read": "body", "discounts.manage": "PUT /sale-discount-settings",
	"purchases.read": "GET /purchase/bills/stats", "purchases.create": "POST /purchase/bills",
	"purchases.update": "PUT /purchase/bills/:id", "purchases.delete": "DELETE /purchase/bills/:id",
	"purchases.cancel":      "POST /purchase/bills/:id/cancel",
	"purchase_returns.read": "body", "purchase_returns.create": "POST /purchase-returns", "purchase_returns.update": "PUT /purchase-returns/:id",
	"purchase_returns.delete": "DELETE /purchase-returns/:id", "purchase_returns.cancel": "POST /purchase-returns/:id/cancel",
	"debit_notes.read": "body", "debit_notes.create": "POST /debit-notes", "debit_notes.update": "PUT /debit-notes/:id",
	"debit_notes.delete": "DELETE /debit-notes/:id",
	"payment_outs.read":  "GET /payment-outs", "payment_outs.create": "POST /payment-outs", "payment_outs.update": "body",
	"payment_outs.delete": "DELETE /payment-outs/:id",
	"expenses.read":       "body", "expenses.create": "POST /expenses", "expenses.update": "PUT /expenses/:id",
	"expenses.delete": "DELETE /expenses/:id", "expense_categories.manage": "POST /expense-categories",
	"parties.read": "GET /parties/stats", "parties.create": "POST /parties", "parties.update": "PUT /parties/:id",
	"parties.delete": "DELETE /parties/:id", "parties.balances": "GET /parties/:id/ledger", "parties.import": "POST /parties/import/csv",
	"products.read": "POST /products/print-labels", "products.create": "POST /products", "products.update": "PUT /products/:id",
	"products.delete": "DELETE /products/:id", "products.cost_price": "body", "products.import": "POST /products/import/csv",
	"categories.manage": "POST /categories",
	"inventory.read":    "body", "inventory.adjust": "POST /inventory/stocks/adjust", "inventory.transfer": "POST /inventory/transfers",
	"warehouses.manage": "POST /warehouses",
	"cash_bank.read":    "body", "cash_bank.manage": "POST /cash-bank/transactions/add",
	"cash_bank.delete": "DELETE /cash-bank/transactions/:id",
	"accounting.read":  "body", "accounting.manage": "POST /accounting/journal",
	"profit_distribution.read": "body", "profit_distribution.manage": "POST /partners",
	"reports.read": "GET /reports/sales", "reports.profit": "GET /dashboard/profit-loss-report", "reports.export": "body",
	"gst.read": "body", "gst.file": "body", "einvoice.manage": "POST /gst/einvoice/generate",
	"staff.read": "body", "staff.create": "POST /staff", "staff.update": "PUT /staff/:id", "staff.delete": "DELETE /staff/:id",
	"staff.salary":    "body",
	"attendance.read": "body", "attendance.mark": "POST /attendance", "attendance.reminders": "PUT /settings/attendance-reminder",
	"payroll.read": "body", "payroll.run": "POST /payroll", "payroll.advances": "POST /staff/advances",
	"my_work.attendance": "GET /my-work/attendance", "my_work.mark": "POST /my-work/attendance", "my_work.salary": "GET /my-work/salary",
	"my_work.payroll": "GET /my-work/payroll", "my_work.advances": "GET /my-work/advances",
	"my_work.request": "POST /my-work/advance-requests",
	"pos.use":         "POST /pos/sessions", "pos.sessions": "GET /pos/sessions", "pos.close_any": "body", "pos.cost_price": "body",
	"marketing.read": "body", "marketing.send": "POST /marketing/campaigns", "marketing.channels": "body",
	"loyalty.read": "body", "loyalty.redeem": "body", "loyalty.manage": "PUT /loyalty/settings",
	"b2b_shop.manage": "PUT /b2b-shop/settings", "b2b_orders.read": "body", "b2b_orders.manage": "PUT /b2b-shop/orders/:id",
	"customer_portal.manage": "GET /customer-portal/settings",
	"notifications.read":     "PUT /notifications/read-all", "notifications.reminders": "POST /notifications/templates",
	"users.read": "body", "users.create": "POST /settings/users", "users.update": "PUT /settings/users/:id",
	"users.delete": "DELETE /settings/users/:id", "audit.read": "GET /audit/logs",
	"settings.read": "body", "settings.update": "PUT /business", "settings.print": "PUT /settings/print",
	"settings.ca_share": "GET /settings/ca-sharing", "data.import": "POST /payments/import/csv", "data.export": "POST /compliance/backups",
	"plan.manage": "GET /my-plan",
}

// readContract lists reads that stronger permissions of the same area also
// open (someone who edits staff can open staff), so they are checked by
// granting nothing from the area instead of everything else.
var readContract = map[string][2]string{
	"estimates.read": {"GET /quotations", "estimates."}, "delivery_challans.read": {"GET /delivery-challans", "delivery_challans."},
	"sales_returns.read": {"GET /sales-returns", "sales_returns. payment_outs."}, "credit_notes.read": {"GET /credit-notes", "credit_notes. payment_outs."},
	"payments.update": {"POST /payments/:id/cancel", "payments."}, "payment_outs.update": {"POST /payment-outs/:id/cancel", "payment_outs."},
	"discounts.read": {"GET /discounts/transactions", "discounts."}, "purchase_returns.read": {"GET /purchase-returns", "purchase_returns."},
	"debit_notes.read": {"GET /debit-notes", "debit_notes."}, "expenses.read": {"GET /expenses", "expenses."},
	"delivery_challans.update":  {"PUT /delivery-challans/:id", "delivery_challans."},
	"delivery_challans.convert": {"PUT /delivery-challans/:id", "delivery_challans."},
	"inventory.read":            {"GET /inventory/movements", "inventory."}, "cash_bank.read": {"GET /cash-bank/summary", "cash_bank."},
	"accounting.read": {"GET /accounting/stats", "accounting."}, "profit_distribution.read": {"GET /partners", "profit_distribution."},
	"gst.read": {"GET /gst/gstr1", "gst."},
	// Filing has no route of its own since the legacy filing register was
	// replaced by the tax module: it opens the tax returns.
	"gst.file": {"GET /tax/vat-return", "gst."}, "staff.read": {"GET /staff", "staff. attendance. payroll."},
	"attendance.read": {"GET /attendance", "attendance."}, "payroll.read": {"GET /payroll/stats", "payroll."},
	"marketing.read": {"GET /sms-marketing", "marketing."}, "marketing.channels": {"GET /marketing/channels", "marketing."},
	"loyalty.read": {"GET /loyalty/customers", "loyalty."}, "loyalty.redeem": {"POST /loyalty/calculate-redemption", "loyalty."},
	"b2b_orders.read": {"GET /b2b-shop/orders", "b2b_orders."}, "users.read": {"GET /settings/users", "users."},
	"settings.read": {"GET /settings/telegram/logs", "settings. invoices.print"},
}

type permFixture struct {
	t     *testing.T
	db    *gorm.DB
	r     *gin.Engine
	store models.Store
	user  models.User
	role  models.Role
	perms map[string]models.Permission
	token string
}

func newPermFixture(t *testing.T) *permFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := utils.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	prev := utils.DB
	utils.DB = db
	t.Cleanup(func() { utils.DB = prev })
	f := &permFixture{t: t, db: db, perms: map[string]models.Permission{}}
	owner := models.User{ID: uuid.New(), Name: "O", Email: "o@x.test", Password: "x", Role: "owner", IsStoreOwner: true, IsActive: true}
	db.Create(&owner)
	f.store = models.Store{ID: uuid.New(), Name: "M", Code: "M", OwnerUserID: owner.ID, IsActive: true}
	db.Create(&f.store)
	f.user = models.User{ID: uuid.New(), Name: "U", Email: "u@x.test", Password: "x", Role: "staff", StoreID: &f.store.ID, IsActive: true}
	db.Create(&f.user)
	utils.EnsureDefaultRoles(db, owner.ID)
	db.First(&f.role, "user_id = ? AND system_key = 'staff'", owner.ID)
	var all []models.Permission
	db.Find(&all)
	for _, p := range all {
		f.perms[p.Name] = p
	}
	f.r = gin.New()
	f.r.Use(gin.Recovery())
	SetupRoutes(f.r)
	f.token, _ = utils.GenerateToken(f.user.ID, f.user.Name, f.user.Email, f.user.Role, f.user.StoreID)
	return f
}

func (f *permFixture) grant(keys ...string) {
	list := []models.Permission{}
	for _, k := range keys {
		list = append(list, f.perms[k])
	}
	if err := f.db.Model(&f.role).Association("Permissions").Replace(&list); err != nil {
		f.t.Fatal(err)
	}
}

// grantExcept grants everything but the key and keys starting with a prefix.
func (f *permFixture) grantExcept(key string, prefixes ...string) {
	keys := []string{}
next:
	for k := range f.perms {
		if k == key {
			continue
		}
		for _, p := range prefixes {
			if strings.HasPrefix(k, p) {
				continue next
			}
		}
		keys = append(keys, k)
	}
	f.grant(keys...)
}

func (f *permFixture) call(route string, body interface{}) *httptest.ResponseRecorder {
	method, path, _ := strings.Cut(route, " ")
	if strings.Contains(path, "/:") {
		path = strings.Replace(path, ":id", uuid.NewString(), 1)
	}
	raw := []byte("{bad")
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.token)
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)
	return w
}

func TestPermissionContract(t *testing.T) {
	f := newPermFixture(t)
	for key := range f.perms {
		route, listed := permissionContract[key]
		if utils.IsReservedPermission(key) {
			continue
		}
		if !listed {
			t.Errorf("%s has no contract: add one", key)
			continue
		}
		except := []string{}
		if route == "body" {
			rc, ok := readContract[key]
			if !ok {
				continue // TestBodyPermissions
			}
			route, except = rc[0], strings.Fields(rc[1])
		}
		f.grantExcept(key, except...)
		if w := f.call(route, nil); w.Code != 403 {
			t.Errorf("without %s: %s = %d, want 403", key, route, w.Code)
		}
		f.grant(key)
		if w := f.call(route, nil); w.Code == 403 || w.Code == 401 {
			t.Errorf("with only %s: %s = %d %s", key, route, w.Code, w.Body.String())
		}
	}
}

func TestBodyPermissions(t *testing.T) {
	f := newPermFixture(t)
	uid := f.store.OwnerUserID
	product := models.Product{ID: uuid.New(), UserID: uid, Name: "Soap", ItemCode: "S1", PurchasePrice: 60, SalePrice: 100, IsActive: true}
	party := models.Party{ID: uuid.New(), UserID: uid, Name: "Asha", PartyType: "customer", Balance: 500, OpeningBalance: 500}
	staff := models.Staff{ID: uuid.New(), UserID: uid, Name: "Ravi", Salary: 9000, SalaryType: "monthly", IsActive: true}
	for _, m := range []interface{}{&product, &party, &staff} {
		if err := f.db.Create(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	// refused checks that removing one permission refuses the request with the
	// message for that permission, and that having it gets past the check.
	refused := func(key, route string, body interface{}) {
		t.Helper()
		f.grantExcept(key)
		if w := f.call(route, body); w.Code != 403 {
			t.Errorf("without %s: %s = %d %s", key, route, w.Code, w.Body.String())
		}
		f.grantExcept("none")
		if w := f.call(route, body); w.Code == 403 {
			t.Errorf("with %s: %s refused: %s", key, route, w.Body.String())
		}
	}
	invoice := func(date time.Time, price, discount float64, extra gin.H) gin.H {
		b := gin.H{"date": date.Format(time.RFC3339), "party_id": party.ID, "invoice_discount": discount,
			"items": []gin.H{{"product_id": product.ID, "quantity": 1, "unit_price": price}}}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}
	now := time.Now()
	refused("invoices.create", "POST /invoices", invoice(now, 100, 0, nil))
	refused("invoices.change_price", "POST /invoices", invoice(now, 90, 0, nil))
	refused("invoices.discount", "POST /invoices", invoice(now, 100, 5, nil))
	refused("invoices.backdate", "POST /invoices", invoice(now.AddDate(0, 0, -3), 100, 0, nil))
	refused("loyalty.redeem", "POST /invoices", invoice(now, 100, 0, gin.H{"loyalty_points_redeemed": 5}))
	f.grant("invoices.create")
	if w := f.call("POST /invoices", invoice(now, 100, 0, nil)); w.Code == 403 {
		t.Errorf("plain invoice refused: %s", w.Body.String())
	}

	mk := func() models.Invoice {
		inv := models.Invoice{ID: uuid.New(), UserID: uid, PartyID: party.ID, InvoiceNumber: uuid.NewString(), Date: now, Status: "sent"}
		f.db.Create(&inv)
		return inv
	}
	inv := mk()
	refused("invoices.cancel", "PATCH /invoices/"+inv.ID.String()+"/status", gin.H{"status": "cancelled", "note": "x"})

	// Reads that hide values, and writes that must not change hidden values.
	num := func(route, field string) float64 {
		t.Helper()
		w := f.call(route, nil)
		var v interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 {
			t.Fatalf("%s = %d %s", route, w.Code, w.Body.String())
		}
		m, _ := v.(map[string]interface{})
		n, _ := m[field].(float64)
		return n
	}
	hides := func(key, route, field string, want float64) {
		t.Helper()
		f.grantExcept(key)
		if got := num(route, field); got != 0 {
			t.Errorf("without %s: %s %s = %v, want hidden", key, route, field, got)
		}
		f.grantExcept("none")
		if got := num(route, field); got != want {
			t.Errorf("with %s: %s %s = %v, want %v", key, route, field, got, want)
		}
	}
	// The invoices above moved the balance.
	f.db.Model(&party).Update("balance", 500)
	pPath, partyPath, sPath := "/products/"+product.ID.String(), "/parties/"+party.ID.String(), "/staff/"+staff.ID.String()
	hides("products.cost_price", "GET "+pPath, "purchase_price", 60)
	hides("parties.balances", "GET "+partyPath, "balance", 500)
	hides("staff.salary", "GET "+sPath, "salary", 9000)

	f.grantExcept("products.cost_price", "parties.balances", "staff.salary")
	f.call("PUT "+pPath, gin.H{"name": "Soap", "item_code": "S1", "purchase_price": 1, "sale_price": 100})
	f.call("PUT "+partyPath, gin.H{"name": "Asha", "party_type": "customer", "opening_balance": 0})
	f.call("PUT "+sPath, gin.H{"name": "Ravi", "salary": 0, "salary_type": "monthly", "is_active": true})
	f.db.First(&product, "id = ?", product.ID)
	f.db.First(&party, "id = ?", party.ID)
	f.db.First(&staff, "id = ?", staff.ID)
	if product.PurchasePrice != 60 || party.Balance != 500 || staff.Salary != 9000 {
		t.Errorf("hidden values were overwritten: cost=%v balance=%v salary=%v", product.PurchasePrice, party.Balance, staff.Salary)
	}

	// Totals and filters reveal balances too. A refused filter must not turn
	// a bulk action into one on every party.
	hides("parties.balances", "GET /parties/stats", "to_collect", 500)
	refused("parties.balances", "GET /parties?balance=to_collect", nil)
	f.grantExcept("parties.balances")
	if w := f.call("POST /parties/bulk/delete", gin.H{"all_matching": true, "filters": gin.H{"balance": "to_pay"}}); w.Code != 403 {
		t.Errorf("bulk delete by balance = %d, want 403", w.Code)
	}
	if err := f.db.First(&models.Party{}, "id = ?", party.ID).Error; err != nil {
		t.Errorf("party was deleted: %v", err)
	}

	// Stock values and sorting reveal cost too.
	f.db.Create(&models.InventoryStock{ID: uuid.New(), UserID: uid, ProductID: product.ID, Quantity: 10, AvailableQty: 10, AverageCost: 60})
	hides("products.cost_price", "GET /inventory/stats", "total_value", 600)
	for i, p := range []struct {
		name string
		cost float64
	}{{"Cheap", 5}, {"Dear", 900}} {
		f.db.Create(&models.Product{ID: uuid.New(), UserID: uid, Name: p.name, ItemCode: p.name, PurchasePrice: p.cost, SalePrice: 10,
			IsActive: true, CreatedAt: now.Add(time.Duration(i) * time.Hour)})
	}
	f.grantExcept("products.cost_price")
	asc := f.call("GET /products?sort=purchase_price&order=asc", nil).Body.String()
	desc := f.call("GET /products?sort=purchase_price&order=desc", nil).Body.String()
	if strings.Index(asc, "Cheap") < strings.Index(asc, "Dear") != (strings.Index(desc, "Cheap") < strings.Index(desc, "Dear")) {
		t.Error("sorting by cost reveals the order of costs")
	}

	// Dashboard totals.
	f.db.Create(&models.Invoice{ID: uuid.New(), UserID: uid, PartyID: party.ID, InvoiceNumber: "T1", Date: now, Status: "paid", TotalAmount: 700, AmountPaid: 700})
	hides("dashboard.financials", "GET /dashboard/stats", "total_sales", func() float64 {
		f.grantExcept("none")
		return num("GET /dashboard/stats", "total_sales")
	}())

	refused("reports.export", "GET /dashboard/stock-report/excel", nil)

	// Register opened by someone else.
	session := models.POSSession{ID: uuid.New(), UserID: uid, CashierID: uuid.New(), Status: "open", OpenedAt: now}
	f.db.Create(&session)
	refused("pos.close_any", "POST /pos/sessions/"+session.ID.String()+"/close", gin.H{"closing_cash": 1})
}

// User management must never be a way to gain access.
func TestUserManagementCannotEscalate(t *testing.T) {
	f := newPermFixture(t)
	admin := models.User{ID: uuid.New(), Name: "A", Email: "a@x.test", Password: "x", Role: "admin", StoreID: &f.store.ID, IsActive: true}
	f.db.Create(&admin)
	f.grant("users.read", "users.create", "users.update", "users.delete")
	for _, c := range []struct {
		route string
		body  gin.H
	}{
		{"PUT /settings/users/" + f.user.ID.String(), gin.H{"roles": []string{"admin"}}},
		{"PUT /settings/users/" + f.user.ID.String(), gin.H{"role": "admin"}},
		{"PUT /settings/users/" + admin.ID.String(), gin.H{"password": "Hijack123!"}},
		{"DELETE /settings/users/" + admin.ID.String(), nil},
		{"POST /settings/users", gin.H{"name": "New Admin", "email": "n@x.test", "password": "Secret123!", "phone": "9876543210", "role": "admin"}},
	} {
		if w := f.call(c.route, c.body); w.Code != 403 {
			t.Errorf("%s %v = %d, want 403: %s", c.route, c.body, w.Code, w.Body.String())
		}
	}
	if w := f.call("POST /settings/users", gin.H{"name": "New Staff", "email": "s@x.test", "password": "Secret123!", "phone": "9876543211", "role": "staff"}); w.Code != 201 {
		t.Errorf("creating an equal user = %d: %s", w.Code, w.Body.String())
	}
	// Even if granted in the database, these stay with super admins.
	f.grant("roles.manage", "stores.manage", "settings.developer")
	for _, route := range []string{"PUT /compliance/permissions/super-admin-only", "GET /stores", "GET /developer-settings", "DELETE /audit/logs", "POST /compliance/backups/:id/restore"} {
		if w := f.call(route, nil); w.Code != 403 {
			t.Errorf("%s = %d, want 403", route, w.Code)
		}
	}
}

func TestCashTransactionDeletePermission(t *testing.T) {
	f := newPermFixture(t)
	owner := f.store.OwnerUserID

	// Only super admins have it until someone grants it.
	var roles []models.Role
	f.db.Preload("Permissions").Find(&roles, "user_id = ?", owner)
	for _, role := range roles {
		for _, p := range role.Permissions {
			if p.Name == "cash_bank.delete" && role.SystemKey != utils.RoleKeySuperAdmin {
				t.Errorf("%s gets cash_bank.delete by default", role.Name)
			}
		}
	}

	account := models.BankAccount{ID: uuid.New(), UserID: owner, AccountName: "Main", Balance: 500, IsActive: true}
	txn := models.CashTransaction{ID: uuid.New(), UserID: owner, AccountID: &account.ID, TransactionType: "add", Amount: 200, Date: time.Now()}
	for _, m := range []interface{}{&account, &txn} {
		if err := f.db.Create(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	route := "DELETE /cash-bank/transactions/" + txn.ID.String()
	f.grant("cash_bank.read", "cash_bank.manage")
	if w := f.call(route, nil); w.Code != 403 {
		t.Fatalf("without cash_bank.delete = %d, want 403", w.Code)
	}
	f.grant("cash_bank.read", "cash_bank.delete")
	if w := f.call(route, nil); w.Code != 200 {
		t.Fatalf("with cash_bank.delete = %d %s", w.Code, w.Body.String())
	}
	f.db.First(&account, "id = ?", account.ID)
	if account.Balance != 300 {
		t.Errorf("balance = %v, want 300", account.Balance)
	}
	if w := f.call("DELETE /cash-bank/accounts/"+account.ID.String(), nil); w.Code != 403 {
		t.Errorf("cash_bank.delete also deletes accounts: %d", w.Code)
	}
}

func TestPOSCostPermission(t *testing.T) {
	f := newPermFixture(t)
	owner := f.store.OwnerUserID
	product := models.Product{ID: uuid.New(), UserID: owner, Name: "Soap", ItemCode: "S1", PurchasePrice: 61.5, SalePrice: 100, IsActive: true}
	draft := models.POSDraft{ID: uuid.New(), UserID: owner, Title: "Hold", IsActive: true,
		CartData: `{"items":[{"quantity":2,"product":{"name":"Soap","purchase_price":61.5,"sale_price":100}}]}`}
	for _, m := range []interface{}{&product, &draft} {
		if err := f.db.Create(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	const pos, list, drafts = "GET /products?for=pos", "GET /products", "GET /pos/drafts"
	check := func(route string, want bool) {
		t.Helper()
		w := f.call(route, nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "Soap") {
			t.Fatalf("%s = %d %s", route, w.Code, w.Body.String())
		}
		if got := strings.Contains(w.Body.String(), "61.5"); got != want {
			t.Errorf("%s shows cost = %v, want %v: %s", route, got, want, w.Body.String())
		}
	}
	f.grant("pos.use")
	check(pos, false)
	check(drafts, false)
	f.grant("pos.use", "pos.cost_price")
	check(pos, true)
	check(drafts, true)
	check(list, false)
	f.grant("pos.use", "products.cost_price")
	check(pos, false)
	check(drafts, false)
	check(list, true)
	f.grant("products.read", "pos.cost_price") // can't open the POS
	check(pos, false)
}
