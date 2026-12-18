package utils

import (
	"log"
	"strings"
	"truerp/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// System role keys. They match the role strings stored on models.User.Role so
// a seeded role describes exactly what that kind of user should be able to do.
const (
	RoleKeySuperAdmin = "super_admin"
	RoleKeyAdmin      = "admin"
	RoleKeyManager    = "manager"
	RoleKeyAccountant = "accountant"
	RoleKeyStaff      = "staff"
)

// permDef is one entry in the permission catalog. Key is the stable
// identifier ("resource.action") stored in permissions.name; never rename a
// key, since role assignments reference it. Label and Description are what
// people see and may be reworded freely. Roles lists the system roles that get
// the permission by default (Super Admin always gets everything).
type permDef struct {
	Key         string
	Module      string
	Label       string
	Description string
	Roles       []string
}

// Shorthands for the catalog below.
const (
	permA = RoleKeyAdmin
	permM = RoleKeyManager
	permC = RoleKeyAccountant
	permS = RoleKeyStaff
)

func grantTo(keys ...string) []string { return keys }

// permissionCatalog is the full list of permissions, in display order.
var permissionCatalog = []permDef{
	// Dashboard
	{"dashboard.read", "Dashboard", "View dashboard", "Open the home dashboard with today's activity and alerts.", grantTo(permA, permM, permC, permS)},
	{"dashboard.financials", "Dashboard", "See business totals on dashboard", "Show sales, profit, receivables and cash balance figures on the dashboard.", grantTo(permA, permM, permC)},

	// Sales invoices
	{"invoices.read", "Sales invoices", "View sales invoices", "See the list of sales invoices and open any invoice.", grantTo(permA, permM, permC, permS)},
	{"invoices.create", "Sales invoices", "Create sales invoices", "Bill customers by creating new sales invoices.", grantTo(permA, permM, permS)},
	{"invoices.update", "Sales invoices", "Edit sales invoices", "Change items, amounts or details on an existing invoice.", grantTo(permA, permM)},
	{"invoices.delete", "Sales invoices", "Delete sales invoices", "Permanently remove a sales invoice.", grantTo(permA)},
	{"invoices.cancel", "Sales invoices", "Cancel sales invoices", "Mark an invoice as cancelled while keeping it on record.", grantTo(permA, permM)},
	{"invoices.print", "Sales invoices", "Print & share invoices", "Print, download as PDF, or send invoices by WhatsApp or email.", grantTo(permA, permM, permC, permS)},
	{"invoices.change_price", "Sales invoices", "Change item price while billing", "Override an item's saved selling price on an invoice.", grantTo(permA, permM)},
	{"invoices.discount", "Sales invoices", "Give discounts while billing", "Apply item-level or bill-level discounts on invoices.", grantTo(permA, permM, permS)},
	{"invoices.backdate", "Sales invoices", "Bill on a past date", "Set an invoice date earlier than today.", grantTo(permA, permM)},

	// Estimates / quotations
	{"estimates.read", "Estimates & quotations", "View estimates", "See the list of estimates and quotations.", grantTo(permA, permM, permC, permS)},
	{"estimates.create", "Estimates & quotations", "Create estimates", "Prepare new estimates or quotations for customers.", grantTo(permA, permM, permS)},
	{"estimates.update", "Estimates & quotations", "Edit estimates", "Change an existing estimate or quotation.", grantTo(permA, permM, permS)},
	{"estimates.delete", "Estimates & quotations", "Delete estimates", "Permanently remove an estimate or quotation.", grantTo(permA, permM)},
	{"estimates.convert", "Estimates & quotations", "Convert estimates to invoices", "Turn an accepted estimate into a sales invoice.", grantTo(permA, permM, permS)},

	// Delivery challans
	{"delivery_challans.read", "Delivery challans", "View delivery challans", "See the list of delivery challans.", grantTo(permA, permM, permC, permS)},
	{"delivery_challans.create", "Delivery challans", "Create delivery challans", "Record goods sent to customers with a delivery challan.", grantTo(permA, permM, permS)},
	{"delivery_challans.update", "Delivery challans", "Edit delivery challans", "Change an existing delivery challan.", grantTo(permA, permM)},
	{"delivery_challans.delete", "Delivery challans", "Delete delivery challans", "Permanently remove a delivery challan.", grantTo(permA, permM)},
	{"delivery_challans.convert", "Delivery challans", "Convert challans to invoices", "Turn a delivery challan into a sales invoice.", grantTo(permA, permM, permS)},

	// Sales returns & credit notes
	{"sales_returns.read", "Sales returns & credit notes", "View sales returns", "See goods returned by customers.", grantTo(permA, permM, permC, permS)},
	{"sales_returns.create", "Sales returns & credit notes", "Record sales returns", "Accept goods back from a customer against an invoice.", grantTo(permA, permM)},
	{"sales_returns.update", "Sales returns & credit notes", "Edit sales returns", "Change an existing sales return.", grantTo(permA, permM)},
	{"sales_returns.delete", "Sales returns & credit notes", "Delete sales returns", "Permanently remove a sales return.", grantTo(permA)},
	{"sales_returns.cancel", "Sales returns & credit notes", "Cancel sales returns", "Mark a sales return as cancelled while keeping it on record. Restocked goods, refunds and customer credit are reversed.", grantTo(permA, permM)},
	{"credit_notes.read", "Sales returns & credit notes", "View credit notes", "See credit notes issued to customers.", grantTo(permA, permM, permC)},
	{"credit_notes.create", "Sales returns & credit notes", "Issue credit notes", "Reduce what a customer owes by issuing a credit note.", grantTo(permA, permM, permC)},
	{"credit_notes.update", "Sales returns & credit notes", "Edit credit notes", "Change an existing credit note.", grantTo(permA, permC)},
	{"credit_notes.delete", "Sales returns & credit notes", "Delete credit notes", "Permanently remove a credit note.", grantTo(permA)},

	// Payments received
	{"payments.read", "Payments received", "View payments received", "See money received from customers.", grantTo(permA, permM, permC, permS)},
	{"payments.create", "Payments received", "Record payments received", "Enter a payment received from a customer.", grantTo(permA, permM, permC, permS)},
	{"payments.update", "Payments received", "Edit payments received", "Change the amount, mode or details of a received payment.", grantTo(permA, permC)},
	{"payments.delete", "Payments received", "Delete payments received", "Permanently remove a received payment entry.", grantTo(permA)},

	// Discount schemes
	{"discounts.read", "Discount schemes", "View discount schemes", "See the discount schemes and offers that are set up.", grantTo(permA, permM, permS)},
	{"discounts.manage", "Discount schemes", "Manage discount schemes", "Create, change or switch off discount schemes and offers.", grantTo(permA, permM)},

	// Purchases
	{"purchases.read", "Purchases", "View purchase invoices", "See bills received from vendors.", grantTo(permA, permM, permC)},
	{"purchases.create", "Purchases", "Create purchase invoices", "Record a new bill received from a vendor.", grantTo(permA, permM, permC)},
	{"purchases.update", "Purchases", "Edit purchase invoices", "Change an existing purchase invoice.", grantTo(permA, permM, permC)},
	{"purchases.delete", "Purchases", "Delete purchase invoices", "Permanently remove a purchase invoice.", grantTo(permA)},
	{"purchases.cancel", "Purchases", "Cancel purchase invoices", "Mark a purchase invoice as cancelled while keeping it on record.", grantTo(permA, permM)},

	// Purchase returns & debit notes
	{"purchase_returns.read", "Purchase returns & debit notes", "View purchase returns", "See goods returned to vendors.", grantTo(permA, permM, permC)},
	{"purchase_returns.create", "Purchase returns & debit notes", "Record purchase returns", "Send goods back to a vendor against a purchase invoice.", grantTo(permA, permM, permC)},
	{"purchase_returns.update", "Purchase returns & debit notes", "Edit purchase returns", "Change an existing purchase return.", grantTo(permA, permM, permC)},
	{"purchase_returns.delete", "Purchase returns & debit notes", "Delete purchase returns", "Permanently remove a purchase return.", grantTo(permA)},
	{"purchase_returns.cancel", "Purchase returns & debit notes", "Cancel purchase returns", "Mark a purchase return as cancelled while keeping it on record. Stock, refunds and vendor credit are reversed.", grantTo(permA, permM)},
	{"debit_notes.read", "Purchase returns & debit notes", "View debit notes", "See debit notes raised on vendors.", grantTo(permA, permM, permC)},
	{"debit_notes.create", "Purchase returns & debit notes", "Issue debit notes", "Reduce what you owe a vendor by raising a debit note.", grantTo(permA, permC)},
	{"debit_notes.update", "Purchase returns & debit notes", "Edit debit notes", "Change an existing debit note.", grantTo(permA, permC)},
	{"debit_notes.delete", "Purchase returns & debit notes", "Delete debit notes", "Permanently remove a debit note.", grantTo(permA)},

	// Payments made
	{"payment_outs.read", "Payments made", "View payments made", "See money paid to vendors.", grantTo(permA, permM, permC)},
	{"payment_outs.create", "Payments made", "Record payments made", "Enter a payment made to a vendor.", grantTo(permA, permC)},
	{"payment_outs.update", "Payments made", "Edit payments made", "Change the amount, mode or details of a vendor payment.", grantTo(permA, permC)},
	{"payment_outs.delete", "Payments made", "Delete payments made", "Permanently remove a vendor payment entry.", grantTo(permA)},

	// Expenses
	{"expenses.read", "Expenses", "View expenses", "See business expenses such as rent, salaries and bills.", grantTo(permA, permM, permC)},
	{"expenses.create", "Expenses", "Record expenses", "Enter a new business expense.", grantTo(permA, permM, permC, permS)},
	{"expenses.update", "Expenses", "Edit expenses", "Change an existing expense entry.", grantTo(permA, permC)},
	{"expenses.delete", "Expenses", "Delete expenses", "Permanently remove an expense entry.", grantTo(permA)},
	{"expense_categories.manage", "Expenses", "Manage expense categories", "Add, rename or remove expense categories.", grantTo(permA, permC)},

	// Parties
	{"parties.read", "Customers & vendors", "View customers & vendors", "See the list of customers and vendors and their contact details.", grantTo(permA, permM, permC, permS)},
	{"parties.create", "Customers & vendors", "Add customers & vendors", "Create new customer or vendor records.", grantTo(permA, permM, permC, permS)},
	{"parties.update", "Customers & vendors", "Edit customers & vendors", "Change contact details, GSTIN, credit limit and other party details.", grantTo(permA, permM, permC)},
	{"parties.delete", "Customers & vendors", "Delete customers & vendors", "Permanently remove a customer or vendor.", grantTo(permA)},
	{"parties.balances", "Customers & vendors", "See balances & statements", "View how much each party owes or is owed, and their account statement.", grantTo(permA, permM, permC)},
	{"parties.import", "Customers & vendors", "Import customers & vendors", "Bulk-add parties from an Excel or CSV file.", grantTo(permA, permM)},

	// Products
	{"products.read", "Products", "View products", "See the product list with selling prices.", grantTo(permA, permM, permC, permS)},
	{"products.create", "Products", "Add products", "Create new products or services.", grantTo(permA, permM)},
	{"products.update", "Products", "Edit products", "Change product names, prices, tax rates and other details.", grantTo(permA, permM)},
	{"products.delete", "Products", "Delete products", "Permanently remove a product.", grantTo(permA)},
	{"products.cost_price", "Products", "See purchase (cost) price", "Show what you paid for items. Without this, cost and margin are hidden. The POS screen has its own permission.", grantTo(permA, permM, permC)},
	{"products.import", "Products", "Import products", "Bulk-add products from an Excel or CSV file.", grantTo(permA, permM)},
	{"categories.manage", "Products", "Manage product categories", "Add, rename or remove product categories.", grantTo(permA, permM)},

	// Stock
	{"inventory.read", "Stock & warehouses", "View stock levels", "See how much of each item is in stock and its movement history.", grantTo(permA, permM, permC, permS)},
	{"inventory.adjust", "Stock & warehouses", "Adjust stock", "Correct stock quantities for damage, loss or counting differences.", grantTo(permA, permM)},
	{"inventory.transfer", "Stock & warehouses", "Transfer stock between warehouses", "Move stock from one warehouse or godown to another.", grantTo(permA, permM)},
	{"warehouses.manage", "Stock & warehouses", "Manage warehouses", "Add, edit or remove warehouses and godowns.", grantTo(permA)},

	// Cash & bank
	{"cash_bank.read", "Cash & bank", "View cash & bank balances", "See cash in hand, bank account balances and transactions.", grantTo(permA, permM, permC)},
	{"cash_bank.manage", "Cash & bank", "Manage cash & bank accounts", "Add bank accounts, record deposits, withdrawals and transfers.", grantTo(permA, permC)},
	{"cash_bank.delete", "Cash & bank", "Delete cash & bank transactions", "Permanently remove a cash or bank transaction and reverse its effect on the balance.", nil},

	// Accounting
	{"accounting.read", "Accounting", "View accounts & ledgers", "See the chart of accounts, ledgers, trial balance and balance sheet.", grantTo(permA, permC)},
	{"accounting.manage", "Accounting", "Post journal entries", "Create or edit journal entries and ledger accounts.", grantTo(permA, permC)},
	{"profit_distribution.read", "Accounting", "View profit distribution", "See how profits are shared between partners.", grantTo(permA, permC)},
	{"profit_distribution.manage", "Accounting", "Manage profit distribution", "Set up partner shares and record profit payouts.", grantTo(permA)},

	// Reports
	{"reports.read", "Reports", "View reports", "Open sales, purchase, stock and party reports.", grantTo(permA, permM, permC)},
	{"reports.profit", "Reports", "View profit reports", "Open profit & loss, daily profit and bill-wise profit reports.", grantTo(permA, permC)},
	{"reports.export", "Reports", "Export reports", "Download reports as Excel or PDF files.", grantTo(permA, permM, permC)},

	// GST & compliance
	{"gst.read", "GST & e-invoicing", "View GST reports", "See GSTR-1, GSTR-3B and other GST summaries.", grantTo(permA, permC)},
	{"gst.file", "GST & e-invoicing", "Prepare & file GST returns", "Generate GST return files and mark returns as filed.", grantTo(permA, permC)},
	{"einvoice.manage", "GST & e-invoicing", "Generate e-invoices & e-way bills", "Create, cancel and download e-invoices (IRN) and e-way bills.", grantTo(permA, permC)},

	// Staff & HR
	{"staff.read", "Staff & payroll", "View staff", "See the staff list and their profiles.", grantTo(permA, permM)},
	{"staff.create", "Staff & payroll", "Add staff", "Create new staff records.", grantTo(permA, permM)},
	{"staff.update", "Staff & payroll", "Edit staff", "Change staff details, designation and documents.", grantTo(permA, permM)},
	{"staff.delete", "Staff & payroll", "Remove staff", "Permanently remove a staff record.", grantTo(permA)},
	{"staff.salary", "Staff & payroll", "See staff salaries", "Show salary amounts, bank details and pay history of staff.", grantTo(permA, permC)},
	{"attendance.read", "Staff & payroll", "View attendance", "See attendance records of all staff.", grantTo(permA, permM)},
	{"attendance.mark", "Staff & payroll", "Mark attendance", "Mark staff present, absent, on leave or half-day.", grantTo(permA, permM)},
	{"attendance.reminders", "Staff & payroll", "Manage attendance reminders", "Set up automatic attendance reminder messages.", grantTo(permA, permM)},
	{"payroll.read", "Staff & payroll", "View payroll", "See payroll runs and salary slips.", grantTo(permA, permC)},
	{"payroll.run", "Staff & payroll", "Run payroll & pay salaries", "Calculate salaries for a month and record salary payments.", grantTo(permA, permC)},
	{"payroll.advances", "Staff & payroll", "Manage advances & deductions", "Give salary advances, approve or reject advance requests, and add bonuses, fines or other deductions.", grantTo(permA, permC)},

	// My Work: people's own records, through the staff record linked to their login
	{"my_work.attendance", "My Work (own records)", "View own attendance", "See their own attendance and history.", grantTo(permA, permM, permC, permS)},
	{"my_work.mark", "My Work (own records)", "Mark own attendance", "Check in and out for today, or mark themselves half-day or absent.", grantTo(permA, permM, permC, permS)},
	{"my_work.salary", "My Work (own records)", "View own salary", "See their own salary, bank details on file and balance due.", grantTo(permA, permM, permC, permS)},
	{"my_work.payroll", "My Work (own records)", "View own payrolls & payments", "See their own payrolls and the payments received.", grantTo(permA, permM, permC, permS)},
	{"my_work.advances", "My Work (own records)", "View own advances", "See their own salary advances, deductions and extra amounts.", grantTo(permA, permM, permC, permS)},
	{"my_work.request", "My Work (own records)", "Request salary advance", "Ask for a salary advance, and withdraw a request before it is decided.", grantTo(permA, permM, permC, permS)},

	// POS
	{"pos.use", "Point of sale (POS)", "Use POS terminal", "Bill walk-in customers from the POS screen.", grantTo(permA, permM, permS)},
	{"pos.sessions", "Point of sale (POS)", "View POS session history", "See past register sessions, opening and closing cash.", grantTo(permA, permM, permC)},
	{"pos.close_any", "Point of sale (POS)", "Close any user's register", "Close a POS session opened by another user.", grantTo(permA, permM)},
	{"pos.cost_price", "Point of sale (POS)", "See purchase price in POS", "Show purchase price, cost and margin of items on the POS screen.", grantTo(permA, permM, permC)},

	// Marketing & loyalty
	{"marketing.read", "Marketing & loyalty", "View campaigns", "See SMS, WhatsApp and email campaigns and their results.", grantTo(permA, permM)},
	{"marketing.send", "Marketing & loyalty", "Send campaigns", "Create and send SMS, WhatsApp or email campaigns to customers.", grantTo(permA, permM)},
	{"marketing.channels", "Marketing & loyalty", "Connect marketing channels", "Set up WhatsApp, SMS and email sender accounts and templates.", grantTo(permA)},
	{"loyalty.read", "Marketing & loyalty", "View loyalty points", "See customer loyalty points and tiers.", grantTo(permA, permM, permS)},
	{"loyalty.redeem", "Marketing & loyalty", "Redeem loyalty points", "Let customers use their loyalty points while billing.", grantTo(permA, permM, permS)},
	{"loyalty.manage", "Marketing & loyalty", "Manage loyalty program", "Change point rules, tiers and loyalty categories.", grantTo(permA)},

	// Online shop
	{"b2b_shop.manage", "Online shop", "Manage online shop", "Choose which products appear in your online shop and set it up.", grantTo(permA, permM)},
	{"b2b_orders.read", "Online shop", "View online orders", "See orders placed through your online shop.", grantTo(permA, permM, permS)},
	{"b2b_orders.manage", "Online shop", "Process online orders", "Accept, reject, dispatch and bill online orders.", grantTo(permA, permM)},
	{"customer_portal.manage", "Online shop", "Manage customer portal", "Control what customers can see and do on the customer portal.", grantTo(permA)},

	// Notifications
	{"notifications.read", "Notifications", "View notifications", "See alerts such as low stock, due payments and reminders.", grantTo(permA, permM, permC, permS)},
	{"notifications.reminders", "Notifications", "Manage payment reminders", "Set up automatic payment reminder messages to customers.", grantTo(permA, permC)},

	// Users & access
	{"users.read", "Users & access", "View users", "See who has an account in the business.", grantTo(permA)},
	{"users.create", "Users & access", "Add users", "Invite or create new user accounts.", grantTo(permA)},
	{"users.update", "Users & access", "Edit users", "Change a user's role, store or enable/disable their account.", grantTo(permA)},
	{"users.delete", "Users & access", "Delete users", "Permanently remove a user account.", nil},
	{"roles.manage", "Users & access", "Manage roles & permissions", "Create roles and choose what each role is allowed to do.", nil},
	{"stores.manage", "Users & access", "Manage stores", "Add, edit or close stores and branches.", nil},
	{"audit.read", "Users & access", "View audit trail", "See a log of who changed what and when.", nil},

	// Settings
	{"settings.read", "Settings", "View settings", "See business profile, tax and invoice settings.", grantTo(permA, permM)},
	{"settings.update", "Settings", "Change business settings", "Update business profile, tax, numbering and other settings.", grantTo(permA)},
	{"settings.print", "Settings", "Change print templates", "Edit invoice designs, thermal print layout and printer setup.", grantTo(permA)},
	{"settings.ca_share", "Settings", "Share books with accountant (CA)", "Give an outside accountant access to your books.", grantTo(permA)},
	{"settings.developer", "Settings", "Manage developer & API settings", "Create API keys, OAuth apps and integrations.", nil},
	{"data.import", "Settings", "Import data from other software", "Move your data in from another billing or accounting app.", grantTo(permA)},
	{"data.export", "Settings", "Export & back up data", "Download a full backup or export of your business data.", grantTo(permA)},
	{"plan.manage", "Settings", "Manage subscription plan", "View, upgrade or renew your TruERP plan.", nil},
}

type roleTemplate struct {
	Key         string
	Name        string
	Description string
}

// defaultRoleTemplates are created for every business owner.
var defaultRoleTemplates = []roleTemplate{
	{RoleKeySuperAdmin, "Super Admin", "Owner access: everything, including users, roles, stores, plan and developer settings."},
	{RoleKeyAdmin, "Admin", "Runs the business day to day: all modules and store users, but not roles, stores, plan or developer settings."},
	{RoleKeyManager, "Manager", "Sales, purchases, stock, staff and attendance. No deleting records, accounting or salaries."},
	{RoleKeyAccountant, "Accountant", "Books and money: payments, expenses, accounting, GST, payroll and reports. No stock or product changes."},
	{RoleKeyStaff, "Staff", "Counter billing: create invoices and estimates, take payments, use POS, add customers."},
}

// ReservedRoleNames lists built-in role names in lower case. Custom roles can't
// use them: EnsureDefaultRoles would adopt such a role as the built-in one.
func ReservedRoleNames() []string {
	names := make([]string, 0, len(defaultRoleTemplates)+1)
	for _, t := range defaultRoleTemplates {
		names = append(names, strings.ToLower(t.Name))
	}
	return append(names, "owner")
}

func templateHas(def permDef, roleKey string) bool {
	if roleKey == RoleKeySuperAdmin {
		return true
	}
	for _, k := range def.Roles {
		if k == roleKey {
			return true
		}
	}
	return false
}

var catalogByKey = func() map[string]permDef {
	out := make(map[string]permDef, len(permissionCatalog))
	for _, d := range permissionCatalog {
		out[d.Key] = d
	}
	return out
}()

// superAdminOnlyByDefault: until a super admin decides otherwise, permissions
// no built-in role gets by default can only be given out by super admins.
func superAdminOnlyByDefault(key string) bool {
	d, ok := catalogByKey[key]
	return reservedPermissions[key] || (ok && len(d.Roles) == 0)
}

// legacyPermissionKeys is the catalog seeded before permissions were
// expanded. It's used to tell an untouched legacy role (safe to upgrade to
// the new template) from one the owner customised.
var legacyPermissionKeys = []string{
	"invoices.read", "invoices.create", "invoices.update", "invoices.delete",
	"payments.read", "payments.create",
	"parties.read", "parties.create", "parties.update",
	"products.read", "products.create", "products.update",
	"reports.read", "reports.export",
	"settings.read", "settings.update",
	"users.read", "users.create", "users.update", "users.delete",
	"audit.read",
}

func legacyRoleKeys(roleKey string) map[string]bool {
	out := map[string]bool{}
	for _, k := range legacyPermissionKeys {
		resource, action := splitPermKey(k)
		switch roleKey {
		case RoleKeySuperAdmin:
			out[k] = true
		case RoleKeyAdmin:
			if resource != "users" && resource != "settings" && resource != "audit" {
				out[k] = true
			}
		case RoleKeyStaff:
			if action == "read" {
				out[k] = true
			}
		}
	}
	return out
}

func splitPermKey(key string) (resource, action string) {
	if i := strings.Index(key, "."); i > 0 {
		return key[:i], key[i+1:]
	}
	return key, ""
}

// splitFrom maps a permission to the older one it was split from. On upgrade it
// goes to every role holding the older one, built-in or custom, rather than by
// template, so nobody gains or loses access.
var splitFrom = map[string]string{
	"pos.cost_price":  "products.cost_price",
	"my_work.request": "my_work.advances",
}

// SeedPermissions brings the permissions table in line with the catalog:
// missing permissions are created and labels/descriptions are refreshed.
// Permissions created here are granted to every existing system role whose
// template includes them, so installs pick up new permissions on upgrade
// without overriding anything an owner removed on purpose.
func SeedPermissions(db *gorm.DB) {
	var existing []models.Permission
	if err := db.Find(&existing).Error; err != nil {
		log.Printf("Warning: failed to load permissions: %v", err)
		return
	}
	byName := make(map[string]models.Permission, len(existing))
	for _, p := range existing {
		byName[p.Name] = p
	}

	var created []models.Permission
	for i, d := range permissionCatalog {
		resource, action := splitPermKey(d.Key)
		if p, ok := byName[d.Key]; ok {
			if p.Label != d.Label || p.Module != d.Module || p.Description != d.Description || p.SortOrder != i {
				db.Model(&models.Permission{}).Where("id = ?", p.ID).Updates(map[string]interface{}{
					"label":       d.Label,
					"module":      d.Module,
					"description": d.Description,
					"sort_order":  i,
				})
			}
			continue
		}
		saOnly := superAdminOnlyByDefault(d.Key)
		p := models.Permission{
			ID:             uuid.New(),
			Name:           d.Key,
			Resource:       resource,
			Action:         action,
			Module:         d.Module,
			Label:          d.Label,
			Description:    d.Description,
			SortOrder:      i,
			SuperAdminOnly: &saOnly,
		}
		if err := db.Create(&p).Error; err != nil {
			log.Printf("Warning: failed to seed permission %s: %v", d.Key, err)
			continue
		}
		created = append(created, p)
	}

	seedSuperAdminOnly(db, existing)

	if len(created) == 0 || len(existing) == 0 {
		// Fresh install: roles don't exist yet and get full templates later.
		return
	}

	var byTemplate []models.Permission
	for _, p := range created {
		source, ok := byName[splitFrom[p.Name]]
		if !ok {
			byTemplate = append(byTemplate, p)
			continue
		}
		err := db.Exec("INSERT INTO role_permissions (role_id, permission_id) SELECT role_id, ? FROM role_permissions WHERE permission_id = ?",
			p.ID, source.ID).Error
		if err != nil {
			log.Printf("Warning: failed to grant %s: %v", p.Name, err)
		}
	}

	// Nobody may edit users holding access they lack themselves (Access.Covers).
	// The built-in roles just gained My Work, so roles that manage users need it
	// too or they could no longer edit those users.
	for _, p := range byTemplate {
		if p.Resource != "my_work" {
			continue
		}
		err := db.Exec(`INSERT INTO role_permissions (role_id, permission_id)
			SELECT roles.id, ? FROM roles WHERE COALESCE(roles.system_key, '') = '' AND roles.id IN (
				SELECT rp.role_id FROM role_permissions rp JOIN permissions ON permissions.id = rp.permission_id
				WHERE permissions.name IN ('users.create', 'users.update', 'users.delete'))`, p.ID).Error
		if err != nil {
			log.Printf("Warning: failed to grant %s: %v", p.Name, err)
		}
	}

	var systemRoles []models.Role
	db.Where("system_key <> ''").Find(&systemRoles)
	for i := range systemRoles {
		role := &systemRoles[i]
		grant := filterPermissions(byTemplate, func(p models.Permission) bool {
			return templateHas(catalogByKey[p.Name], role.SystemKey)
		})
		if len(grant) > 0 {
			db.Model(role).Association("Permissions").Append(&grant)
		}
	}
}

// seedSuperAdminOnly gives permissions that predate the super-admin-only
// setting their default, and keeps reserved permissions locked.
func seedSuperAdminOnly(db *gorm.DB, existing []models.Permission) {
	var on, off []string
	for _, p := range existing {
		if p.SuperAdminOnly == nil || (reservedPermissions[p.Name] && !*p.SuperAdminOnly) {
			if superAdminOnlyByDefault(p.Name) {
				on = append(on, p.Name)
			} else {
				off = append(off, p.Name)
			}
		}
	}
	for value, names := range map[bool][]string{true: on, false: off} {
		if len(names) == 0 {
			continue
		}
		if err := db.Model(&models.Permission{}).Where("name IN ?", names).
			Update("super_admin_only", value).Error; err != nil {
			log.Printf("Warning: failed to seed super-admin-only permissions: %v", err)
		}
	}
}

func permissionsForRole(all []models.Permission, roleKey string) []models.Permission {
	return filterPermissions(all, func(p models.Permission) bool {
		d, ok := catalogByKey[p.Name]
		return ok && templateHas(d, roleKey)
	})
}

// EnsureDefaultRoles makes sure an owner has every system role. Missing roles
// are created with their default permissions. Roles seeded before system keys
// existed are adopted by name: an untouched one is upgraded to the new
// template, a customised one keeps its permissions and only gains the ones
// that didn't exist back then.
func EnsureDefaultRoles(db *gorm.DB, ownerUserID uuid.UUID) {
	SeedPermissions(db)

	var allPerms []models.Permission
	db.Find(&allPerms)

	var roles []models.Role
	db.Where("user_id = ?", ownerUserID).Preload("Permissions").Find(&roles)

	haveKey := map[string]bool{}
	for _, role := range roles {
		if role.SystemKey != "" {
			haveKey[role.SystemKey] = true
		}
	}

	for _, t := range defaultRoleTemplates {
		if haveKey[t.Key] {
			continue
		}
		template := permissionsForRole(allPerms, t.Key)

		// Adopt a legacy role with the same name, if there is one.
		var legacy *models.Role
		for i := range roles {
			if roles[i].SystemKey == "" && strings.EqualFold(strings.TrimSpace(roles[i].Name), t.Name) {
				legacy = &roles[i]
				break
			}
		}
		if legacy != nil {
			db.Model(&models.Role{}).Where("id = ?", legacy.ID).Update("system_key", t.Key)
			haveKey[t.Key] = true
			if sameKeys(legacy.Permissions, legacyRoleKeys(t.Key)) {
				db.Model(&models.Role{}).Where("id = ?", legacy.ID).Update("description", t.Description)
				db.Model(legacy).Association("Permissions").Replace(&template)
			} else {
				legacySet := map[string]bool{}
				for _, k := range legacyPermissionKeys {
					legacySet[k] = true
				}
				added := filterPermissions(template, func(p models.Permission) bool { return !legacySet[p.Name] })
				if len(added) > 0 {
					db.Model(legacy).Association("Permissions").Append(&added)
				}
			}
			continue
		}

		role := models.Role{
			ID:          uuid.New(),
			UserID:      ownerUserID,
			Name:        t.Name,
			Description: t.Description,
			SystemKey:   t.Key,
			IsDefault:   t.Key == RoleKeySuperAdmin,
			IsActive:    true,
		}
		if err := db.Create(&role).Error; err != nil {
			log.Printf("Warning: failed to create default role %s: %v", t.Name, err)
			continue
		}
		if len(template) > 0 {
			db.Model(&role).Association("Permissions").Append(&template)
		}
	}
}

func sameKeys(perms []models.Permission, want map[string]bool) bool {
	if len(perms) != len(want) {
		return false
	}
	for _, p := range perms {
		if !want[p.Name] {
			return false
		}
	}
	return true
}

func filterPermissions(all []models.Permission, keep func(models.Permission) bool) []models.Permission {
	out := make([]models.Permission, 0, len(all))
	for _, p := range all {
		if keep(p) {
			out = append(out, p)
		}
	}
	return out
}
