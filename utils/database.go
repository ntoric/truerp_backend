package utils

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"truerp/models"
	"truerp/telemetry"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// countSQLiteTableRows is used only for legacy SQLite path resolution.

var DB *gorm.DB

func countSQLiteTableRows(dbPath, table string) int {
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return 0
	}
	sqlDB, err := db.DB()
	if err != nil {
		return 0
	}
	defer sqlDB.Close()

	var count int64
	if err := db.Table(table).Count(&count).Error; err != nil {
		return 0
	}
	return int(count)
}

func resolveDatabasePath() string {
	if custom := strings.TrimSpace(os.Getenv("DATABASE_PATH")); custom != "" {
		return custom
	}

	dataDir := "data"
	truerpPath := filepath.Join(dataDir, "truerp.db")
	legacyPath := filepath.Join(dataDir, "billbook.db")

	_, legacyErr := os.Stat(legacyPath)
	_, truerpErr := os.Stat(truerpPath)

	if legacyErr == nil && truerpErr != nil {
		return legacyPath
	}

	if legacyErr == nil && truerpErr == nil {
		legacyUsers := countSQLiteTableRows(legacyPath, "users")
		truerpUsers := countSQLiteTableRows(truerpPath, "users")
		if legacyUsers > 0 && truerpUsers == 0 {
			log.Printf("Using legacy database %s (%d users); %s has no users yet", legacyPath, legacyUsers, truerpPath)
			return legacyPath
		}
	}

	return truerpPath
}

// MigrateSchema runs GORM AutoMigrate for all application models without seeding data.
// Used by the SQLite → PostgreSQL migration tool to prepare an empty Postgres database.
func MigrateSchema(db *gorm.DB) error {
	migrateLabelGapColumns(db)
	migrateOpeningOverrideShape(db)
	return db.AutoMigrate(allApplicationModels()...)
}

func allApplicationModels() []interface{} {
	return []interface{}{
		&models.User{},
		&models.Store{},
		&models.UserStore{},
		&models.Business{},
		&models.Invoice{},
		&models.InvoiceItem{},
		&models.Payment{},
		&models.PaymentOut{},
		&models.Expense{},
		&models.ExpenseItem{},
		&models.Category{},
		&models.ExpenseCategory{},
		&models.POSSession{},
		&models.CashMovement{},
		&models.StockEntry{},
		&models.StockTransfer{},
		&models.StockTransferItem{},
		&models.PurchaseOrder{},
		&models.PurchaseOrderItem{},
		&models.PurchaseReceipt{},
		&models.PurchaseReceiptItem{},
		&models.PurchaseBill{},
		&models.PurchaseBillItem{},
		&models.Account{},
		&models.JournalEntry{},
		&models.JournalEntryLine{},
		&models.Ledger{},
		&models.BankReconciliation{},
		&models.CreditNote{},
		&models.CreditNoteItem{},
		&models.DebitNote{},
		&models.DebitNoteItem{},
		&models.DeliveryChallan{},
		&models.DeliveryChallanItem{},
		&models.Party{},
		&models.LoyaltySettings{},
		&models.LoyaltyCategory{},
		&models.LoyaltyTransaction{},
		&models.LoyaltyCardDesign{},
		&models.LoyaltyCard{},
		&models.SalesReturn{},
		&models.SalesReturnItem{},
		&models.PurchaseReturn{},
		&models.PurchaseReturnItem{},
		&models.BankAccount{},
		&models.CashTransaction{},
		&models.PaymentMethodAccountMap{},
		&models.Staff{},
		&models.Attendance{},
		&models.Payroll{},
		&models.PayrollPayment{},
		&models.StaffDeduction{},
		&models.StaffAdvancePayment{},
		&models.StaffAdvanceRequest{},
		&models.StaffExtraAmount{},
		&models.Partner{},
		&models.ProfitDistribution{},
		&models.InvoiceSettings{},
		&models.AppearanceSettings{},
		&models.PrintSettings{},
		&models.WeighingScaleSettings{},
		&models.Reminder{},
		&models.AttendanceReminderSettings{},
		&models.Notification{},
		&models.NotificationTemplate{},
		&models.NotificationPreference{},
		&models.NotificationEvent{},
		&models.NotificationChannelConfig{},
		&models.NotificationDelivery{},
		&models.Announcement{},
		&models.CAReportSharing{},
		&models.Product{},
		&models.ProductImage{},
		&models.ProductVariant{},
		&models.SerialNumber{},
		&models.Draft{},
		&models.OfflineQueue{},
		&models.POSDraft{},
		&models.MediaFile{},
		&models.DeveloperSettings{},
		&models.AIProviderConfig{},
		&models.PageFeatureSettings{},
		&models.SaleDiscountSettings{},
		&models.Promotion{},
		&models.AuditLog{},
		&models.Role{},
		&models.Permission{},
		&models.UserRole{},
		&models.Warehouse{},
		&models.InventoryStock{},
		&models.StockDailySnapshot{},
		&models.StockSnapshotMeta{},
		&models.StockOpeningOverride{},
		&models.DailyStockSummaryLog{},
		&models.TaxPeriod{},
		&models.InputTaxCredit{},
		&models.GSTFilingStatus{},
		&models.GSTR1Data{},
		&models.GSTR3BData{},
		&models.TaxExemption{},
		&models.TaxRule{},
		&models.TaxRate{},
		&models.Quotation{},
		&models.QuotationItem{},
		&models.QuotationVersion{},
		&models.CustomerStatement{},
		&models.StatementTransaction{},
		&models.CustomerPortalSettings{},
		&models.CustomerPortalAccess{},
		&models.B2BShopSettings{},
		&models.ShopAppSettings{},
		&models.ShopAppStore{},
		&models.ShopAppVersion{},
		&models.AppDownloadSettings{},
		&models.AppRelease{},
		&models.B2BCatalogItem{},
		&models.B2BOrder{},
		&models.B2BOrderItem{},
		&models.SupportTicket{},
		&models.SupportRequest{},
		&models.SupportRequestReply{},
		&models.SupportContactSettings{},
		&models.SavedInvoiceTemplate{},
		&models.InvoiceCustomFieldDefinition{},
		&models.InvoiceStatusHistory{},
		&models.SMSMarketing{},
		&models.SMSRecipient{},
		&models.EmailMarketing{},
		&models.EmailRecipient{},
		&models.WhatsAppMarketing{},
		&models.WhatsAppRecipient{},
		&models.MarketingCampaign{},
		&models.MarketingCampaignDelivery{},
		&models.ScheduledMessage{},
		&models.ScheduledMessageDelivery{},
		&models.MarketingOptOut{},
		&models.MarketingAudienceGroup{},
		&models.MarketingAudienceMember{},
		&models.SubscriptionPlan{},
		&models.StoreSubscription{},
		&models.SubscriptionCycle{},
		&models.SubscriptionPayment{},
		&models.SubscriptionBillingSettings{},
		&models.SubscriptionDocCounter{},
		&models.WhatsAppInvoiceSettings{},
		&models.WhatsAppInvoiceLog{},
		&models.TelegramSettings{},
		&models.TelegramMessageLog{},
		&models.WebhookLog{},
		&models.PartyStatementSettings{},
		&models.PartyStatementLog{},
		&models.PartyStatementSchedule{},
		&models.PartyStatementExclusion{},
		&models.PartyStatementRunOverride{},
		&models.IPRestriction{},
		&models.DataBackup{},
		&models.GDPRRequest{},
		&models.DailyReportEmailSettings{},
		&models.PartyBalanceReportEmailSettings{},
		&models.DailyProfitEntry{},
		&models.DBMaintenanceSettings{},
		&models.ObservabilitySettings{},
		&models.DBBackupSettings{},
		&models.DBBackupRecord{},
		&models.MigrationJob{},
		&models.OAuthClient{},
		&models.OAuthCode{},
		&models.OAuthRefreshToken{},
		&models.StaffChatLink{},
		&models.StaffChatLinkCode{},
	}
}

func InitDatabase() *gorm.DB {
	db, dialect, err := openDatabase()
	if err != nil {
		log.Fatal("Failed to connect to database:", err)
	}
	SetDialect(dialect)

	err = MigrateSchema(db)
	if err != nil {
		log.Fatal("Failed to migrate database:", err)
	}

	// Fix legacy columns that may have NOT NULL constraints
	runRawMigrations(db)

	if err := EncryptStoredDetails(db); err != nil {
		log.Fatal("Failed to encrypt stored details: ", err)
	}

	// Attach after migrations so startup DDL is not traced.
	telemetry.InstrumentGorm(db)
	DB = db
	SeedPermissions(db)
	SeedDefaultNotificationEvents(db)
	return db
}

func runRawMigrations(db *gorm.DB) {
	db.Exec(`UPDATE purchase_bills SET vendor_id = party_id WHERE vendor_id IS NULL AND party_id IS NOT NULL`)

	if IsSQLite() {
		migrateInvoicesDropLegacyCustomerID(db)
	}
	migrateBarcodeColumnsToItemCode(db)
	migratePayrollLabels(db)
	backfillPayrollPayments(db)
	reclassifyExpenseCategoryGLAccounts(db)
	backfillExpenseCategories(db)
	SeedDefaultCategoriesForAllUsers(db)
	SeedDefaultVendorsForAllUsers(db)
	migrateWarehouseCodeUnique(db)
	migrateProductSKUUniqueLive(db)
	migrateBankAccountSinglePrimary(db)
	backfillProductGstEnabled(db)
	BackfillProductPLUs(db)
	backfillInvoiceSourceLinks(db)
	backfillPartyOpeningBalances(db)
	resetInvoicePartyBalanceToggle(db)
	backfillWhatsAppGatewayFromDeveloperSettings(db)
	reactivateEditedParties(db)
	roundStockQtyResidue(db)
}

// roundStockQtyResidue strips floating-point residue (e.g. -1.78e-15 shown as
// stock) that stock writes left in inventory_stocks and stock_daily_snapshots
// before their BeforeSave hooks rounded quantities. Runs once, tracked in
// data_repairs.
func roundStockQtyResidue(db *gorm.DB) {
	if !db.Migrator().HasTable(&models.InventoryStock{}) {
		return
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS data_repairs (
		name VARCHAR(200) PRIMARY KEY,
		applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP)`).Error; err != nil {
		log.Printf("roundStockQtyResidue: create marker table failed: %v", err)
		return
	}
	const marker = "stock_qty_float_residue_v1"
	var applied int64
	if err := db.Raw(`SELECT COUNT(*) FROM data_repairs WHERE name = ?`, marker).Scan(&applied).Error; err != nil {
		log.Printf("roundStockQtyResidue: marker check failed: %v", err)
		return
	}
	if applied > 0 {
		return
	}
	res := db.Exec(`UPDATE inventory_stocks SET
		quantity = ROUND(quantity, 6),
		available_qty = ROUND(available_qty, 6),
		reserved_qty = ROUND(reserved_qty, 6),
		initial_quantity = ROUND(initial_quantity, 6)
		WHERE quantity <> ROUND(quantity, 6) OR available_qty <> ROUND(available_qty, 6)
		   OR reserved_qty <> ROUND(reserved_qty, 6) OR initial_quantity <> ROUND(initial_quantity, 6)`)
	if res.Error != nil {
		log.Printf("roundStockQtyResidue: inventory_stocks failed: %v", res.Error)
		return
	}
	log.Printf("roundStockQtyResidue: rounded %d inventory_stocks rows", res.RowsAffected)
	if db.Migrator().HasTable(&models.StockDailySnapshot{}) {
		res = db.Exec(`UPDATE stock_daily_snapshots SET
			opening_qty = ROUND(opening_qty, 6),
			in_qty = ROUND(in_qty, 6),
			out_qty = ROUND(out_qty, 6),
			closing_qty = ROUND(closing_qty, 6)
			WHERE opening_qty <> ROUND(opening_qty, 6) OR in_qty <> ROUND(in_qty, 6)
			   OR out_qty <> ROUND(out_qty, 6) OR closing_qty <> ROUND(closing_qty, 6)`)
		if res.Error != nil {
			log.Printf("roundStockQtyResidue: stock_daily_snapshots failed: %v", res.Error)
			return
		}
		log.Printf("roundStockQtyResidue: rounded %d stock_daily_snapshots rows", res.RowsAffected)
	}
	db.Exec(`INSERT INTO data_repairs (name) VALUES (?)`, marker)
}

// reactivateEditedParties undoes a bug where editing a party on the web
// cleared parties.is_active (the edit form never sent the field, so it was
// saved as false). No screen lets a user deactivate a party, so every
// inactive party came from that bug; inactive parties were silently left out
// of marketing campaigns. Runs once, tracked in data_repairs.
func reactivateEditedParties(db *gorm.DB) {
	if !db.Migrator().HasTable(&models.Party{}) {
		return
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS data_repairs (
		name VARCHAR(200) PRIMARY KEY,
		applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP)`).Error; err != nil {
		log.Printf("reactivateEditedParties: create marker table failed: %v", err)
		return
	}
	const marker = "party_is_active_edit_bug_v1"
	var applied int64
	if err := db.Raw(`SELECT COUNT(*) FROM data_repairs WHERE name = ?`, marker).Scan(&applied).Error; err != nil {
		log.Printf("reactivateEditedParties: marker check failed: %v", err)
		return
	}
	if applied > 0 {
		return
	}
	res := db.Exec(`UPDATE parties SET is_active = ? WHERE is_active = ? OR is_active IS NULL`, true, false)
	if res.Error != nil {
		log.Printf("reactivateEditedParties: update failed: %v", res.Error)
		return
	}
	if res.RowsAffected > 0 {
		log.Printf("reactivateEditedParties: reactivated %d parties", res.RowsAffected)
	}
	db.Exec(`INSERT INTO data_repairs (name) VALUES (?)`, marker)
}

// resetInvoicePartyBalanceToggle turns off theme_settings.show_party_balance
// in every saved invoice customization, once. The toggle used to default to
// true but was never rendered, so most saved settings carry a "true" nobody
// chose. Now that invoices actually print the party balance, the option is
// opt-in per store; clearing the stale value keeps existing invoices looking
// exactly as before until a store enables it. Tracked in data_repairs.
func resetInvoicePartyBalanceToggle(db *gorm.DB) {
	if !db.Migrator().HasTable(&models.InvoiceSettings{}) {
		return
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS data_repairs (
		name VARCHAR(200) PRIMARY KEY,
		applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP)`).Error; err != nil {
		log.Printf("resetInvoicePartyBalanceToggle: create marker table failed: %v", err)
		return
	}
	const marker = "invoice_party_balance_opt_in_v1"
	var applied int64
	if err := db.Raw(`SELECT COUNT(*) FROM data_repairs WHERE name = ?`, marker).Scan(&applied).Error; err != nil {
		log.Printf("resetInvoicePartyBalanceToggle: marker check failed: %v", err)
		return
	}
	if applied > 0 {
		return
	}
	var rows []models.InvoiceSettings
	if err := db.Select("id", "customization").Where("customization IS NOT NULL AND customization <> ''").Find(&rows).Error; err != nil {
		log.Printf("resetInvoicePartyBalanceToggle: load failed: %v", err)
		return
	}
	for _, row := range rows {
		custom := ParseInvoiceTemplateCustomization(row.Customization)
		if !custom.ThemeSettings.ShowPartyBalance {
			continue
		}
		custom.ThemeSettings.ShowPartyBalance = false
		encoded := EncodeInvoiceTemplateCustomization(custom)
		if encoded == "" {
			continue
		}
		if err := db.Model(&models.InvoiceSettings{}).Where("id = ?", row.ID).
			Update("customization", encoded).Error; err != nil {
			log.Printf("resetInvoicePartyBalanceToggle: update %s failed: %v", row.ID, err)
			return
		}
	}
	db.Exec(`INSERT INTO data_repairs (name) VALUES (?)`, marker)
}

// backfillPartyOpeningBalances repairs parties whose opening_balance was
// seeded from the myBillBook "Bal." column during migration. That column is
// the party's closing balance at export time — the same transactions are
// imported as real documents, so seeding it as the opening double-counts it
// in the party ledger. The true opening (balance before all transactions)
// is recomputed as balance − Σ(document deltas), matching
// loadPartyLedgerRows. Runs once, tracked in the data_repairs table, so a
// manually entered opening balance is never rewritten later.
func backfillPartyOpeningBalances(db *gorm.DB) {
	if !db.Migrator().HasTable(&models.Party{}) {
		return
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS data_repairs (
		name VARCHAR(200) PRIMARY KEY,
		applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP)`).Error; err != nil {
		log.Printf("backfillPartyOpeningBalances: create marker table failed: %v", err)
		return
	}
	const marker = "party_opening_balance_rebase_v2"
	var applied int64
	if err := db.Raw(`SELECT COUNT(*) FROM data_repairs WHERE name = ?`, marker).Scan(&applied).Error; err != nil {
		log.Printf("backfillPartyOpeningBalances: marker check failed: %v", err)
		return
	}
	if applied > 0 {
		return
	}
	// Recompute every party's opening backwards from its current balance so
	// that opening + Σ(document debits − credits) = balance for each party.
	// Documents the balance cannot explain land in the opening figure.
	res := db.Exec(`UPDATE parties SET opening_balance = balance - (
		COALESCE((SELECT SUM(total_amount) FROM invoices
			WHERE party_id = parties.id AND deleted_at IS NULL
			  AND status NOT IN ('draft', 'cancelled')), 0)
		- COALESCE((SELECT SUM(amount_received) FROM payments
			WHERE party_id = parties.id AND deleted_at IS NULL), 0)
		+ COALESCE((SELECT SUM(payment_in_discount) FROM payments
			WHERE party_id = parties.id AND deleted_at IS NULL), 0)
		+ COALESCE((SELECT SUM(amount_paid) FROM payment_outs
			WHERE party_id = parties.id AND deleted_at IS NULL), 0)
		- COALESCE((SELECT SUM(payment_out_discount) FROM payment_outs
			WHERE party_id = parties.id AND deleted_at IS NULL), 0)
		- COALESCE((SELECT SUM(CASE WHEN amount - deduction_total > 0
				THEN amount - deduction_total ELSE 0 END)
			FROM sales_returns
			WHERE party_id = parties.id AND deleted_at IS NULL AND status = 'processed'), 0)
		- COALESCE((SELECT SUM(total_amount) FROM purchase_bills
			WHERE party_id = parties.id AND deleted_at IS NULL AND status <> 'draft'), 0)
		+ COALESCE((SELECT SUM(amount) FROM purchase_returns
			WHERE party_id = parties.id AND deleted_at IS NULL AND status = 'processed'), 0)
		- COALESCE((SELECT SUM(total_amount) FROM credit_notes
			WHERE party_id = parties.id AND deleted_at IS NULL AND status = 'issued'), 0)
		+ COALESCE((SELECT SUM(total_amount) FROM debit_notes
			WHERE party_id = parties.id AND deleted_at IS NULL AND status = 'issued'), 0)
		)`)
	if res.Error != nil {
		log.Printf("backfillPartyOpeningBalances: update failed: %v", res.Error)
		return
	}
	if res.RowsAffected > 0 {
		log.Printf("backfillPartyOpeningBalances: rebased opening balance for %d parties", res.RowsAffected)
	}
	db.Exec(`INSERT INTO data_repairs (name) VALUES (?)`, marker)
}

// backfillInvoiceSourceLinks moves myBillBook "Invoice link: <url>" segments
// previously stored inside invoices.notes into the dedicated source_url
// column and removes them from notes so they render as a link, not note text.
func backfillInvoiceSourceLinks(db *gorm.DB) {
	if !db.Migrator().HasColumn(&models.Invoice{}, "source_url") {
		return
	}
	const prefix = "Invoice link: "
	var invoices []models.Invoice
	if err := db.Select("id", "notes", "source_url").
		Where("notes LIKE ?", "%"+prefix+"%").
		Find(&invoices).Error; err != nil {
		log.Printf("backfillInvoiceSourceLinks: load invoices failed: %v", err)
		return
	}
	for _, inv := range invoices {
		var link string
		var kept []string
		for _, part := range strings.Split(inv.Notes, " | ") {
			if strings.HasPrefix(part, prefix) {
				if link == "" {
					link = strings.TrimSpace(strings.TrimPrefix(part, prefix))
				}
				continue
			}
			if strings.TrimSpace(part) != "" {
				kept = append(kept, part)
			}
		}
		if link == "" {
			continue
		}
		updates := map[string]interface{}{"notes": strings.Join(kept, " | ")}
		if inv.SourceURL == "" {
			updates["source_url"] = link
		}
		if err := db.Model(&models.Invoice{}).Where("id = ?", inv.ID).Updates(updates).Error; err != nil {
			log.Printf("backfillInvoiceSourceLinks: update invoice %s failed: %v", inv.ID, err)
		}
	}
}

func backfillProductGstEnabled(db *gorm.DB) {
	if !db.Migrator().HasColumn(&models.Product{}, "gst_enabled") {
		return
	}
	db.Exec(`UPDATE products SET gst_enabled = false WHERE tax_rate <= 0`)
}

// migrateWarehouseCodeUnique drops the legacy global unique index on
// warehouses.code so codes can be reused across tenants. Uniqueness is now
// enforced per user via idx_warehouses_user_code.
func migrateWarehouseCodeUnique(db *gorm.DB) {
	legacyIndexes := []string{"idx_warehouses_code", "uni_warehouses_code"}
	for _, name := range legacyIndexes {
		if !db.Migrator().HasIndex(&models.Warehouse{}, name) {
			continue
		}
		if err := db.Migrator().DropIndex(&models.Warehouse{}, name); err != nil {
			log.Printf("migrateWarehouseCodeUnique: drop index %s failed: %v", name, err)
		} else {
			log.Printf("migrateWarehouseCodeUnique: dropped legacy index %s", name)
		}
	}

	if IsSQLite() {
		migrateWarehouseCodeUniqueSQLiteLegacy(db)
	}

	if !db.Migrator().HasIndex(&models.Warehouse{}, "idx_warehouses_user_code") {
		if err := db.Migrator().CreateIndex(&models.Warehouse{}, "idx_warehouses_user_code"); err != nil {
			log.Printf("migrateWarehouseCodeUnique: create idx_warehouses_user_code failed: %v", err)
		}
	}
}

// migrateProductSKUUniqueLive drops the legacy unique indexes on products.sku
// and product_variants.variant_sku. They also covered soft-deleted rows, so a
// deleted product's SKU could never be used again. AutoMigrate now creates
// partial indexes (idx_products_sku_live, idx_product_variants_sku_live) that
// only apply where deleted_at IS NULL.
func migrateProductSKUUniqueLive(db *gorm.DB) {
	for _, name := range []string{"idx_products_sku", "uni_products_sku"} {
		if err := db.Exec(`DROP INDEX IF EXISTS ` + name).Error; err != nil {
			log.Printf("migrateProductSKUUniqueLive: drop index %s failed: %v", name, err)
		}
	}
	for _, name := range []string{"idx_product_variants_variant_sku", "uni_product_variants_variant_sku"} {
		if err := db.Exec(`DROP INDEX IF EXISTS ` + name).Error; err != nil {
			log.Printf("migrateProductSKUUniqueLive: drop index %s failed: %v", name, err)
		}
	}
	if !db.Migrator().HasIndex(&models.Product{}, "idx_products_sku_live") {
		if err := db.Migrator().CreateIndex(&models.Product{}, "idx_products_sku_live"); err != nil {
			log.Printf("migrateProductSKUUniqueLive: create idx_products_sku_live failed: %v", err)
		}
	}
	if !db.Migrator().HasIndex(&models.ProductVariant{}, "idx_product_variants_sku_live") {
		if err := db.Migrator().CreateIndex(&models.ProductVariant{}, "idx_product_variants_sku_live"); err != nil {
			log.Printf("migrateProductSKUUniqueLive: create idx_product_variants_sku_live failed: %v", err)
		}
	}
}

// migrateBankAccountSinglePrimary enforces at most one live primary bank
// account per user. Deleted accounts lose the flag (SetPrimaryBankAccount used
// to skip them, so a deleted former primary could still read as primary), any
// user left with several live primaries keeps only the most recently updated
// one, and a partial unique index stops it happening again.
func migrateBankAccountSinglePrimary(db *gorm.DB) {
	if err := db.Exec(`UPDATE bank_accounts SET is_primary = false WHERE is_primary = true AND deleted_at IS NOT NULL`).Error; err != nil {
		log.Printf("migrateBankAccountSinglePrimary: clear deleted primaries failed: %v", err)
	}

	var accounts []models.BankAccount
	if err := db.Where("is_primary = ?", true).Order("user_id, updated_at DESC, created_at DESC").Find(&accounts).Error; err != nil {
		log.Printf("migrateBankAccountSinglePrimary: load primaries failed: %v", err)
		return
	}
	kept := make(map[string]bool, len(accounts))
	for _, acc := range accounts {
		owner := acc.UserID.String()
		if !kept[owner] {
			kept[owner] = true
			continue
		}
		if err := db.Model(&models.BankAccount{}).Where("id = ?", acc.ID).Update("is_primary", false).Error; err != nil {
			log.Printf("migrateBankAccountSinglePrimary: unset extra primary %s failed: %v", acc.ID, err)
		} else {
			log.Printf("migrateBankAccountSinglePrimary: user %s had several primary accounts; unset %s", owner, acc.ID)
		}
	}

	if err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_bank_accounts_user_primary ON bank_accounts(user_id) WHERE is_primary = true AND deleted_at IS NULL`).Error; err != nil {
		log.Printf("migrateBankAccountSinglePrimary: create idx_bank_accounts_user_primary failed: %v", err)
	}
}

// migratePayrollLabels relabels historical payroll rows so reports and cash-bank
// show "Payroll" instead of "Salary" / "General Expenses" / generic "reduce".
func migratePayrollLabels(db *gorm.DB) {
	if err := db.Exec(`
		UPDATE expenses
		SET category = 'Payroll'
		WHERE category = 'Salary'
		  AND id IN (SELECT expense_id FROM payrolls WHERE expense_id IS NOT NULL)
	`).Error; err != nil {
		log.Printf("migratePayrollLabels: expense category update failed: %v", err)
	}

	if err := db.Exec(`
		UPDATE cash_transactions
		SET transaction_type = 'payroll'
		WHERE is_linked = true
		  AND transaction_type = 'reduce'
		  AND reference LIKE 'PAY-%'
	`).Error; err != nil {
		log.Printf("migratePayrollLabels: cash transaction type update failed: %v", err)
	}

	if err := db.Exec(`
		UPDATE expenses
		SET description = REPLACE(description, 'Salary payment', 'Payroll payment')
		WHERE id IN (SELECT expense_id FROM payrolls WHERE expense_id IS NOT NULL)
		  AND description LIKE 'Salary payment%'
	`).Error; err != nil {
		log.Printf("migratePayrollLabels: expense description update failed: %v", err)
	}

	if err := db.Exec(`
		UPDATE expense_items
		SET description = REPLACE(description, 'Salary payment', 'Payroll payment')
		WHERE expense_id IN (SELECT expense_id FROM payrolls WHERE expense_id IS NOT NULL)
		  AND description LIKE 'Salary payment%'
	`).Error; err != nil {
		log.Printf("migratePayrollLabels: expense item description update failed: %v", err)
	}

	if err := db.Exec(`
		UPDATE cash_transactions
		SET description = REPLACE(description, 'Salary payment', 'Payroll payment')
		WHERE transaction_type = 'payroll'
		  AND description LIKE 'Salary payment%'
	`).Error; err != nil {
		log.Printf("migratePayrollLabels: cash description update failed: %v", err)
	}

	reclassifyPayrollGLAccounts(db)
}

// backfillPayrollPayments records a payroll_payments row for every payroll
// paid before per-payment tracking existed, and fills paid_amount, so
// partial-payment state and reports are consistent for historical data.
func backfillPayrollPayments(db *gorm.DB) {
	var payrolls []models.Payroll
	if err := db.Where("status = 'paid' AND paid_amount = 0").Find(&payrolls).Error; err != nil {
		log.Printf("backfillPayrollPayments: load payrolls failed: %v", err)
		return
	}
	for i := range payrolls {
		p := &payrolls[i]
		var count int64
		db.Model(&models.PayrollPayment{}).Where("payroll_id = ?", p.ID).Count(&count)
		if count == 0 && p.NetSalary > 0 {
			payment := models.PayrollPayment{
				ID:            uuid.New(),
				UserID:        p.UserID,
				PayrollID:     p.ID,
				PaymentNumber: p.PaymentNumber,
				Amount:        p.NetSalary,
				PaymentDate:   p.PaymentDate,
				PaymentMode:   p.PaymentMode,
				BankAccountID: p.BankAccountID,
				ExpenseID:     p.ExpenseID,
				Reference:     p.Reference,
				Notes:         p.Notes,
			}
			if err := db.Create(&payment).Error; err != nil {
				log.Printf("backfillPayrollPayments: create payment for %s failed: %v", p.PaymentNumber, err)
				continue
			}
		}
		if err := db.Model(p).Update("paid_amount", p.NetSalary).Error; err != nil {
			log.Printf("backfillPayrollPayments: update payroll %s failed: %v", p.PaymentNumber, err)
		}
	}
}

// reclassifyPayrollGLAccounts moves payroll ledger/journal debit lines from
// General Expenses (5200) onto a dedicated Payroll (5300) account.
func reclassifyPayrollGLAccounts(db *gorm.DB) {
	const (
		generalExpenseCode = "5200"
		payrollCode        = "5300"
	)

	var userIDs []uuid.UUID
	if err := db.Model(&models.Ledger{}).
		Where("transaction_type = ?", "payroll").
		Distinct("user_id").
		Pluck("user_id", &userIDs).Error; err != nil {
		log.Printf("migratePayrollLabels: list payroll users failed: %v", err)
		return
	}
	if len(userIDs) == 0 {
		// Still ensure the Payroll COA account exists for users who already have books.
		var allUsers []uuid.UUID
		if err := db.Model(&models.Account{}).Distinct("user_id").Pluck("user_id", &allUsers).Error; err != nil {
			return
		}
		for _, userID := range allUsers {
			ensurePayrollAccount(db, userID, payrollCode)
		}
		return
	}

	for _, userID := range userIDs {
		payrollAccount, err := ensurePayrollAccount(db, userID, payrollCode)
		if err != nil {
			log.Printf("migratePayrollLabels: ensure payroll account for %s failed: %v", userID, err)
			continue
		}

		var generalExpense models.Account
		if err := db.Where("user_id = ? AND code = ?", userID, generalExpenseCode).First(&generalExpense).Error; err != nil {
			continue
		}
		if generalExpense.ID == payrollAccount.ID {
			continue
		}

		var ledgerRows []models.Ledger
		if err := db.Where(
			"user_id = ? AND transaction_type = ? AND account_id = ? AND debit > 0",
			userID, "payroll", generalExpense.ID,
		).Find(&ledgerRows).Error; err != nil {
			log.Printf("migratePayrollLabels: load ledger for %s failed: %v", userID, err)
			continue
		}
		if len(ledgerRows) == 0 {
			continue
		}

		var moved float64
		for _, row := range ledgerRows {
			if err := db.Model(&row).Update("account_id", payrollAccount.ID).Error; err != nil {
				log.Printf("migratePayrollLabels: move ledger %s failed: %v", row.ID, err)
				continue
			}
			moved += row.Debit
		}
		if moved == 0 {
			continue
		}

		if err := db.Exec(`
			UPDATE journal_entry_lines
			SET account_id = ?
			WHERE id IN (
				SELECT jel.id
				FROM journal_entry_lines jel
				INNER JOIN journal_entries je ON je.id = jel.entry_id
				WHERE je.user_id = ?
				  AND jel.account_id = ?
				  AND jel.debit > 0
				  AND (
					je.description LIKE 'Salary payment%'
					OR je.description LIKE 'Payroll payment%'
					OR je.description LIKE 'Salary PAY-%'
					OR je.description LIKE 'Payroll %'
				  )
			)
		`, payrollAccount.ID, userID, generalExpense.ID).Error; err != nil {
			log.Printf("migratePayrollLabels: move journal lines for %s failed: %v", userID, err)
		}

		if err := db.Exec(`
			UPDATE ledgers
			SET description = REPLACE(description, 'Salary payment', 'Payroll payment')
			WHERE user_id = ? AND transaction_type = 'payroll' AND description LIKE 'Salary payment%'
		`, userID).Error; err != nil {
			log.Printf("migratePayrollLabels: ledger description update failed: %v", err)
		}

		if err := db.Model(&generalExpense).Update("balance", generalExpense.Balance-moved).Error; err != nil {
			log.Printf("migratePayrollLabels: decrease general expense balance failed: %v", err)
		}
		if err := db.Model(&payrollAccount).Update("balance", payrollAccount.Balance+moved).Error; err != nil {
			log.Printf("migratePayrollLabels: increase payroll balance failed: %v", err)
		}
	}
}

// reclassifyExpenseCategoryGLAccounts moves expense ledger/journal debit lines from
// General Expenses (5200) onto category-specific expense accounts.
func reclassifyExpenseCategoryGLAccounts(db *gorm.DB) {
	const generalExpenseCode = "5200"

	var userIDs []uuid.UUID
	if err := db.Model(&models.Expense{}).Distinct("user_id").Pluck("user_id", &userIDs).Error; err != nil {
		log.Printf("reclassifyExpenseCategoryGLAccounts: list users failed: %v", err)
		return
	}

	for _, userID := range userIDs {
		var generalExpense models.Account
		if err := db.Where("user_id = ? AND code = ?", userID, generalExpenseCode).First(&generalExpense).Error; err != nil {
			continue
		}

		var expenses []models.Expense
		if err := db.Where("user_id = ? AND amount > 0", userID).Find(&expenses).Error; err != nil {
			log.Printf("reclassifyExpenseCategoryGLAccounts: load expenses for %s failed: %v", userID, err)
			continue
		}

		for _, expense := range expenses {
			category := ResolveCategoryName(expense.Category)
			if strings.EqualFold(category, DefaultCategoryName) {
				continue
			}

			targetAccount, err := EnsureExpenseCategoryAccount(db, userID, category)
			if err != nil {
				log.Printf("reclassifyExpenseCategoryGLAccounts: ensure account for %s/%s failed: %v", userID, category, err)
				continue
			}
			if targetAccount.ID == generalExpense.ID {
				continue
			}

			var ledgerRows []models.Ledger
			if err := db.Where(
				"user_id = ? AND transaction_type = ? AND reference_id = ? AND account_id = ? AND debit > 0",
				userID, "expense", expense.ID, generalExpense.ID,
			).Find(&ledgerRows).Error; err != nil {
				log.Printf("reclassifyExpenseCategoryGLAccounts: load ledger for expense %s failed: %v", expense.ID, err)
				continue
			}
			if len(ledgerRows) == 0 {
				continue
			}

			var moved float64
			for _, row := range ledgerRows {
				if err := db.Model(&row).Update("account_id", targetAccount.ID).Error; err != nil {
					log.Printf("reclassifyExpenseCategoryGLAccounts: move ledger %s failed: %v", row.ID, err)
					continue
				}
				moved += row.Debit
			}
			if moved == 0 {
				continue
			}

			journalDesc := fmt.Sprintf("Expense %s", expense.ExpenseNumber)
			if err := db.Exec(`
				UPDATE journal_entry_lines
				SET account_id = ?
				WHERE id IN (
					SELECT jel.id
					FROM journal_entry_lines jel
					INNER JOIN journal_entries je ON je.id = jel.entry_id
					WHERE je.user_id = ?
					  AND jel.account_id = ?
					  AND jel.debit > 0
					  AND je.description = ?
				)
			`, targetAccount.ID, userID, generalExpense.ID, journalDesc).Error; err != nil {
				log.Printf("reclassifyExpenseCategoryGLAccounts: move journal lines for %s failed: %v", expense.ExpenseNumber, err)
			}

			if err := db.Model(&generalExpense).Update("balance", generalExpense.Balance-moved).Error; err != nil {
				log.Printf("reclassifyExpenseCategoryGLAccounts: decrease general expense balance failed: %v", err)
			} else {
				generalExpense.Balance -= moved
			}
			if err := db.Model(&targetAccount).Update("balance", targetAccount.Balance+moved).Error; err != nil {
				log.Printf("reclassifyExpenseCategoryGLAccounts: increase category balance failed: %v", err)
			}
		}
	}
}

// EnsureExpenseCategoryAccount finds or creates a GL expense account for a category name.
func EnsureExpenseCategoryAccount(db *gorm.DB, userID uuid.UUID, category string) (models.Account, error) {
	category = ResolveCategoryName(category)
	if strings.EqualFold(category, DefaultCategoryName) {
		var account models.Account
		err := db.Where("user_id = ? AND code = ?", userID, "5200").First(&account).Error
		return account, err
	}
	if strings.EqualFold(category, "Payroll") {
		return ensurePayrollAccount(db, userID, "5300")
	}

	var account models.Account
	err := db.Where("user_id = ? AND account_type = ? AND name = ? AND is_active = ?", userID, "expense", category, true).
		First(&account).Error
	if err == nil {
		return account, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return account, err
	}

	code := nextExpenseAccountCode(db, userID)
	account = models.Account{
		ID:          uuid.New(),
		UserID:      userID,
		Code:        code,
		Name:        category,
		AccountType: "expense",
		IsActive:    true,
	}
	if err := db.Create(&account).Error; err != nil {
		return account, err
	}
	return account, nil
}

func nextExpenseAccountCode(db *gorm.DB, userID uuid.UUID) string {
	var accounts []models.Account
	db.Where("user_id = ? AND account_type = ?", userID, "expense").Find(&accounts)

	maxNum := 5000
	for _, a := range accounts {
		var n int
		if _, err := fmt.Sscanf(a.Code, "%d", &n); err == nil && n > maxNum {
			maxNum = n
		}
	}
	if maxNum == 5000 && len(accounts) == 0 {
		return "5100"
	}
	return fmt.Sprintf("%d", maxNum+100)
}

func ensurePayrollAccount(db *gorm.DB, userID uuid.UUID, code string) (models.Account, error) {
	var account models.Account
	err := db.Where("user_id = ? AND code = ?", userID, code).First(&account).Error
	if err == nil {
		return account, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return account, err
	}
	account = models.Account{
		ID:          uuid.New(),
		UserID:      userID,
		Code:        code,
		Name:        "Payroll",
		AccountType: "expense",
		IsDefault:   true,
		IsActive:    true,
	}
	if err := db.Create(&account).Error; err != nil {
		return account, err
	}
	return account, nil
}

// backfillExpenseCategories copies distinct expense.category strings into
// expense_categories so existing expenses keep working after the split from product categories.
func backfillExpenseCategories(db *gorm.DB) {
	type row struct {
		UserID   uuid.UUID
		Category string
	}
	var rows []row
	if err := db.Model(&models.Expense{}).
		Select("DISTINCT user_id, category").
		Where("category <> '' AND category IS NOT NULL").
		Scan(&rows).Error; err != nil {
		log.Printf("backfillExpenseCategories: failed to scan expenses: %v", err)
		return
	}

	for _, r := range rows {
		var existing models.ExpenseCategory
		err := db.Where("user_id = ? AND name = ?", r.UserID, r.Category).First(&existing).Error
		if err == nil {
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.Printf("backfillExpenseCategories: lookup failed for %s/%s: %v", r.UserID, r.Category, err)
			continue
		}
		cat := models.ExpenseCategory{
			ID:       uuid.New(),
			UserID:   r.UserID,
			Name:     r.Category,
			IsActive: true,
		}
		if err := db.Create(&cat).Error; err != nil {
			log.Printf("backfillExpenseCategories: create failed for %s/%s: %v", r.UserID, r.Category, err)
		}
	}
}

// migrateOpeningOverrideShape drops the original per-product
// stock_opening_overrides table (product_id/outlet_id/unit_cost columns) — the
// model is now a single business-wide position, and AutoMigrate won't remove
// the old NOT NULL columns. The table is recreated empty by AutoMigrate.
func migrateOpeningOverrideShape(db *gorm.DB) {
	if !db.Migrator().HasTable(&models.StockOpeningOverride{}) {
		return
	}
	if db.Migrator().HasColumn(&models.StockOpeningOverride{}, "product_id") {
		if err := db.Migrator().DropTable(&models.StockOpeningOverride{}); err != nil {
			log.Printf("migrateOpeningOverrideShape: drop legacy table failed: %v", err)
		}
	}
}

// migrateLabelGapColumns fixes GORM's default snake_case for LabelGapHMM / LabelGapVMM
// (label_gap_hmm, label_gap_vm_m) to the intended label_gap_h_mm / label_gap_v_mm names.
func migrateLabelGapColumns(db *gorm.DB) {
	if !db.Migrator().HasTable("businesses") {
		return
	}
	consolidateLabelGapColumn(db, "label_gap_hmm", "label_gap_h_mm")
	consolidateLabelGapColumn(db, "label_gap_vm_m", "label_gap_v_mm")
}

func consolidateLabelGapColumn(db *gorm.DB, legacyCol, canonicalCol string) {
	hasLegacy := tableColumnExists(db, "businesses", legacyCol)
	hasCanonical := tableColumnExists(db, "businesses", canonicalCol)
	if !hasLegacy {
		return
	}
	if hasCanonical {
		if err := db.Exec(fmt.Sprintf(
			`UPDATE businesses SET %s = %s WHERE %s IS NOT NULL`,
			canonicalCol, legacyCol, legacyCol,
		)).Error; err != nil {
			log.Printf("migrateLabelGapColumns: copy %s -> %s failed: %v", legacyCol, canonicalCol, err)
		}
		if err := db.Exec(fmt.Sprintf(`ALTER TABLE businesses DROP COLUMN %s`, legacyCol)).Error; err != nil {
			log.Printf("migrateLabelGapColumns: drop legacy column %s failed: %v", legacyCol, err)
		} else {
			log.Printf("migrateLabelGapColumns: dropped legacy column %s", legacyCol)
		}
		return
	}
	renameColumnIfExists(db, "businesses", legacyCol, canonicalCol)
}

func migrateWarehouseCodeUniqueSQLiteLegacy(db *gorm.DB) {
	var indexNames []string
	rows, err := db.Raw(`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'warehouses'`).Rows()
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var name string
			if scanErr := rows.Scan(&name); scanErr == nil {
				indexNames = append(indexNames, name)
			}
		}
	}
	for _, name := range indexNames {
		if name == "idx_warehouses_user_code" || strings.HasPrefix(name, "sqlite_autoindex_") {
			continue
		}
		var sql string
		if err := db.Raw(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&sql).Error; err != nil {
			continue
		}
		lower := strings.ToLower(sql)
		if strings.Contains(lower, "unique") &&
			strings.Contains(lower, "code") &&
			!strings.Contains(lower, "user_id") {
			if err := db.Exec(`DROP INDEX IF EXISTS "` + strings.ReplaceAll(name, `"`, `""`) + `"`).Error; err != nil {
				log.Printf("migrateWarehouseCodeUnique: drop leftover index %s failed: %v", name, err)
			} else {
				log.Printf("migrateWarehouseCodeUnique: dropped leftover index %s", name)
			}
		}
	}
}

func migrateBarcodeColumnsToItemCode(db *gorm.DB) {
	renameColumnIfExists(db, "products", "barcode", "item_code")
	renameColumnIfExists(db, "stock_entries", "barcode", "item_code")
	renameColumnIfExists(db, "purchase_bill_items", "barcode", "item_code")
	db.Exec(`UPDATE weighing_scale_settings SET csv_item_match_field = 'item_code' WHERE csv_item_match_field = 'barcode'`)
}

func renameColumnIfExists(db *gorm.DB, table, fromCol, toCol string) {
	if !tableColumnExists(db, table, fromCol) {
		return
	}
	if tableColumnExists(db, table, toCol) {
		return
	}
	log.Printf("Migrating %s: renaming column %s to %s", table, fromCol, toCol)
	if err := db.Exec(fmt.Sprintf(
		"ALTER TABLE %s RENAME COLUMN %s TO %s",
		table, fromCol, toCol,
	)).Error; err != nil {
		log.Printf("Warning: failed to rename %s.%s: %v", table, fromCol, err)
	}
}

// migrateInvoicesDropLegacyCustomerID removes the pre-parties customer_id column from invoices.
// Older SQLite schemas required customer_id (FK to customers) while the app now uses party_id only.
func migrateInvoicesDropLegacyCustomerID(db *gorm.DB) {
	if !tableColumnExists(db, "invoices", "customer_id") {
		return
	}

	log.Println("Migrating invoices table: dropping legacy customer_id column")

	db.Exec(`PRAGMA foreign_keys = OFF`)
	defer db.Exec(`PRAGMA foreign_keys = ON`)

	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`
			CREATE TABLE IF NOT EXISTS invoices_new (
				id uuid DEFAULT (uuid_generate_v4()),
				user_id uuid NOT NULL,
				invoice_number text NOT NULL,
				invoice_type text DEFAULT 'tax_invoice',
				party_id uuid NOT NULL,
				date datetime NOT NULL,
				due_date datetime,
				payment_terms integer DEFAULT 0,
				status text DEFAULT 'draft',
				sub_total real DEFAULT 0,
				discount_total real DEFAULT 0,
				invoice_discount real DEFAULT 0,
				additional_charges real DEFAULT 0,
				tax_total real DEFAULT 0,
				cgst_total real DEFAULT 0,
				sgst_total real DEFAULT 0,
				igst_total real DEFAULT 0,
				round_off real DEFAULT 0,
				total_amount real DEFAULT 0,
				amount_paid real DEFAULT 0,
				payment_mode text,
				bank_account_id uuid,
				notes text,
				terms text,
				is_inter_state numeric DEFAULT false,
				e_way_bill_required numeric DEFAULT false,
				e_way_bill_number text,
				e_way_bill_status text DEFAULT 'pending',
				e_way_bill_valid_until datetime,
				signature text,
				place_of_supply text,
				reverse_charge numeric DEFAULT false,
				irn text,
				e_invoice_status text DEFAULT 'pending',
				e_invoice_generated_at datetime,
				created_at datetime,
				updated_at datetime,
				deleted_at datetime,
				PRIMARY KEY (id),
				CONSTRAINT fk_invoices_party FOREIGN KEY (party_id) REFERENCES parties(id)
			)
		`).Error; err != nil {
			return err
		}

		if err := tx.Exec(`
			INSERT INTO invoices_new (
				id, user_id, invoice_number, invoice_type, party_id, date, due_date, payment_terms,
				status, sub_total, discount_total, invoice_discount, additional_charges, tax_total,
				cgst_total, sgst_total, igst_total, round_off, total_amount, amount_paid, payment_mode,
				bank_account_id, notes, terms, is_inter_state, e_way_bill_required, e_way_bill_number,
				e_way_bill_status, e_way_bill_valid_until, signature, place_of_supply, reverse_charge,
				irn, e_invoice_status, e_invoice_generated_at, created_at, updated_at, deleted_at
			)
			SELECT
				id, user_id, invoice_number, invoice_type,
				COALESCE(party_id, customer_id), date, due_date, payment_terms,
				status, sub_total, discount_total, invoice_discount, additional_charges, tax_total,
				cgst_total, sgst_total, igst_total, round_off, total_amount, amount_paid, payment_mode,
				bank_account_id, notes, terms, is_inter_state, e_way_bill_required, e_way_bill_number,
				e_way_bill_status, e_way_bill_valid_until, signature, place_of_supply, reverse_charge,
				irn, e_invoice_status, e_invoice_generated_at, created_at, updated_at, deleted_at
			FROM invoices
		`).Error; err != nil {
			return err
		}

		if err := tx.Exec(`DROP TABLE invoices`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`ALTER TABLE invoices_new RENAME TO invoices`).Error; err != nil {
			return err
		}

		tx.Exec(`CREATE INDEX IF NOT EXISTS idx_invoices_user_id ON invoices(user_id)`)
		tx.Exec(`CREATE INDEX IF NOT EXISTS idx_invoices_invoice_number ON invoices(invoice_number)`)
		tx.Exec(`CREATE INDEX IF NOT EXISTS idx_invoices_deleted_at ON invoices(deleted_at)`)
		tx.Exec(`CREATE INDEX IF NOT EXISTS idx_invoices_bank_account_id ON invoices(bank_account_id)`)

		return nil
	})

	if err != nil {
		log.Printf("Warning: invoices customer_id migration failed: %v", err)
	}
}
