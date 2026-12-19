package routes

import (
	"log"
	"time"
	"truerp/controllers"
	"truerp/mcp"
	"truerp/middleware"

	"github.com/gin-gonic/gin"
)

func SetupRoutes(r *gin.Engine) {
	// Health check
	r.GET("/health", controllers.HealthCheck)

	// Built-in MCP server (/mcp, /sse, /messages): REST API tools for agent
	// platforms and AI connectors, dispatched in-process through r.
	if _, err := mcp.Register(r, mcp.Options{Config: mcp.ConfigFromEnv(), Issuer: controllers.OAuthIssuerURL}); err != nil {
		log.Printf("MCP server not started: %v", err)
	}

	// Auth routes
	auth := r.Group("/api/v1/auth")
	{
		auth.POST("/register", controllers.Register)
		auth.POST("/login", controllers.Login)
		auth.POST("/forgot-password", controllers.ForgotPassword)
		auth.POST("/verify-reset-otp", controllers.VerifyResetOTP)
		auth.POST("/reset-password", controllers.ResetPassword)
		auth.POST("/set-password", middleware.AuthRequired(), controllers.SetPassword)
		auth.GET("/profile", middleware.AuthRequired(), controllers.GetProfile)
		auth.POST("/refresh", middleware.AuthRequired(), controllers.RefreshToken)
		auth.PUT("/profile", middleware.AuthRequired(), controllers.UpdateProfile)
		auth.GET("/my-stores", middleware.AuthRequired(), controllers.MyStores)
		auth.POST("/app-version", middleware.AuthRequired(), controllers.ReportAppVersion)
	}

	// OAuth 2.0 Discovery & Endpoints
	r.GET("/.well-known/oauth-authorization-server", controllers.OAuthDiscovery)
	r.GET("/.well-known/openid-configuration", controllers.OAuthDiscovery)

	oauth := r.Group("/api/v1/oauth")
	{
		oauth.GET("/.well-known/oauth-authorization-server", controllers.OAuthDiscovery)
		oauth.GET("/authorize", controllers.OAuthAuthorize)
		// Sign-in form posts: throttle password guessing.
		oauth.POST("/authorize", middleware.RateLimitByIP(30, time.Minute), controllers.OAuthAuthorize)
		oauth.POST("/token", middleware.RateLimitByIP(300, time.Minute), controllers.OAuthToken)
		oauth.POST("/revoke", controllers.OAuthRevoke)
		// RFC 7591 dynamic client registration (ChatGPT, Claude, Gemini CLI…).
		// AI platforms register from shared egress IPs, so the limit is generous.
		oauth.POST("/register", middleware.RateLimitByIP(120, time.Hour), controllers.OAuthRegister)
		// Customer agents (WhatsApp/Telegram bots) exchange a customer-scope
		// token + a channel-verified identity for a one-customer portal token.
		oauth.POST("/customer-token", middleware.RateLimitByIP(600, time.Minute), controllers.CustomerAgentToken)
		// Staff chat agents: a staff member links their WhatsApp/Telegram chat
		// with a one-time code, then the agent acts as them (staff_chat.go).
		oauth.POST("/staff-link", middleware.RateLimitByIP(60, time.Minute), controllers.StaffChatLinkRedeem)
		oauth.POST("/staff-token", middleware.RateLimitByIP(600, time.Minute), controllers.StaffChatToken)
		oauth.POST("/staff-unlink", middleware.RateLimitByIP(60, time.Minute), controllers.StaffChatUnlink)
		oauth.GET("/userinfo", middleware.AuthRequired(), controllers.OAuthUserInfo)

		// OAuth client management (super admin)
		oauth.GET("/clients", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.ListOAuthClients)
		oauth.POST("/clients", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.CreateOAuthClient)
		oauth.PATCH("/clients/:id", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.UpdateOAuthClient)
		oauth.POST("/clients/:id/rotate-secret", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.RotateOAuthClientSecret)
		oauth.DELETE("/clients/:id", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.DeleteOAuthClient)
	}

	// Store management (super admin)
	stores := r.Group("/api/v1/stores")
	stores.Use(middleware.AuthRequired(), middleware.SuperAdminRequired())
	{
		stores.GET("", controllers.ListStores)
		stores.POST("", controllers.CreateStore)
		stores.GET("/:id", controllers.GetStore)
		stores.PUT("/:id", controllers.UpdateStore)
		stores.PUT("/:id/admin-role-management", controllers.SetAdminRoleManagement)
		stores.DELETE("/:id", controllers.DeleteStore)
		stores.POST("/:id/reset", controllers.ResetStore)
		stores.GET("/:id/users", controllers.ListStoreUsers)
		stores.POST("/:id/users", controllers.CreateStoreUser)
	}

	// Business routes
	business := r.Group("/api/v1/business")
	business.Use(middleware.AuthRequired())
	{
		business.GET("", controllers.GetBusiness)
		business.PUT("", controllers.UpdateBusiness)
		business.POST("/upload-logo", controllers.UploadLogo)
		business.DELETE("/logo", controllers.RemoveLogo)
		business.POST("/upload-signature", controllers.UploadSignature)
	}

	// Invoice routes
	invoices := r.Group("/api/v1/invoices")
	invoices.Use(middleware.AuthRequired())
	{
		invoices.GET("", controllers.GetInvoices)
		invoices.POST("", controllers.CreateInvoice)
		invoices.POST("/:id/whatsapp", controllers.SendInvoiceWhatsApp)
		invoices.POST("/:id/telegram", controllers.SendInvoiceTelegram)
		invoices.POST("/check-stock", controllers.CheckInvoiceStock)
		invoices.POST("/download-pdf", controllers.DownloadInvoicesPDFZip)
		invoices.POST("/import/csv", controllers.ImportInvoicesCSV)
		invoices.GET("/stats", controllers.GetInvoiceStats)
		invoices.GET("/next-number", controllers.GetNextInvoiceNumber)
		invoices.GET("/:id/status-history", controllers.GetInvoiceStatusHistory)
		invoices.PATCH("/:id/status", controllers.UpdateInvoiceStatus)
		invoices.GET("/:id/attachments", controllers.GetInvoiceAttachments)
		invoices.POST("/:id/attachments", controllers.UploadInvoiceAttachment)
		invoices.DELETE("/:id/attachments/:attachmentId", controllers.DeleteInvoiceAttachment)
		invoices.GET("/:id/pdf", controllers.GenerateInvoicePDF)
		invoices.GET("/:id", controllers.GetInvoice)
		invoices.PUT("/:id", controllers.UpdateInvoice)
		invoices.DELETE("/:id", middleware.SensitiveRoute(), controllers.DeleteInvoice)
	}

	invoiceTemplates := r.Group("/api/v1/invoice-templates")
	invoiceTemplates.Use(middleware.AuthRequired())
	{
		invoiceTemplates.GET("", controllers.GetSavedInvoiceTemplates)
		invoiceTemplates.POST("", controllers.CreateSavedInvoiceTemplate)
		invoiceTemplates.PUT("/:id", controllers.UpdateSavedInvoiceTemplate)
		invoiceTemplates.DELETE("/:id", controllers.DeleteSavedInvoiceTemplate)
	}

	// Quotation routes
	quotations := r.Group("/api/v1/quotations")
	quotations.Use(middleware.AuthRequired())
	{
		quotations.GET("", controllers.GetQuotations)
		quotations.POST("", controllers.CreateQuotation)
		quotations.GET("/:id", controllers.GetQuotation)
		quotations.PUT("/:id", controllers.UpdateQuotation)
		quotations.DELETE("/:id", controllers.DeleteQuotation)
		quotations.GET("/next-number", controllers.GetNextQuotationNumber)
		quotations.POST("/:id/approve", controllers.ApproveQuotation)
		quotations.POST("/:id/convert", controllers.ConvertToInvoice)
		quotations.GET("/:id/versions", controllers.GetQuotationVersions)
		quotations.POST("/:id/send", controllers.SendQuotation)
		quotations.POST("/:id/accept", controllers.AcceptQuotation)
		quotations.POST("/:id/reject", controllers.RejectQuotation)
		quotations.GET("/:id/pdf", controllers.GenerateQuotationPDF)
	}

	// Customer Statement routes
	statements := r.Group("/api/v1/customer-statements")
	statements.Use(middleware.AuthRequired())
	{
		statements.POST("", controllers.GenerateCustomerStatement)
		statements.GET("", controllers.GetCustomerStatements)
		statements.GET("/:id", controllers.GetCustomerStatement)
		statements.DELETE("/:id", controllers.DeleteCustomerStatement)
		statements.GET("/:id/pdf", controllers.GenerateStatementPDF)
		statements.GET("/aging-report", controllers.GetAgingReport)
		statements.GET("/parties/:id/aging", controllers.GetPartyAging)
	}

	// Payment routes
	payments := r.Group("/api/v1/payments")
	payments.Use(middleware.AuthRequired())
	{
		payments.GET("", controllers.GetPayments)
		payments.GET("/next-number", controllers.GetNextPaymentInNumber)
		payments.POST("", controllers.CreatePayment)
		payments.POST("/:id/cancel", controllers.CancelPayment)
		payments.DELETE("/:id", middleware.SensitiveRoute(), controllers.DeletePayment)
		payments.GET("/:id/pdf", controllers.GenerateReceiptPDF)
		payments.POST("/import/csv", middleware.SensitiveRoute(), controllers.ImportPaymentsCSV)
	}

	// Document generation routes
	documents := r.Group("/api/v1/documents")
	documents.Use(middleware.AuthRequired())
	{
		documents.POST("/bulk-export", controllers.BulkExportPDFs)
		documents.POST("/barcode", controllers.GenerateBarcode)
		documents.POST("/qrcode", controllers.GenerateQRCode)
	}

	// Payment Out routes
	paymentOuts := r.Group("/api/v1/payment-outs")
	paymentOuts.Use(middleware.AuthRequired())
	{
		paymentOuts.GET("", controllers.GetPaymentOuts)
		paymentOuts.POST("", controllers.CreatePaymentOut)
		paymentOuts.POST("/:id/cancel", controllers.CancelPaymentOut)
		paymentOuts.DELETE("/:id", middleware.SensitiveRoute(), controllers.DeletePaymentOut)
	}

	// Expense routes
	expenses := r.Group("/api/v1/expenses")
	expenses.Use(middleware.AuthRequired())
	{
		expenses.GET("", controllers.GetExpenses)
		expenses.POST("", controllers.CreateExpense)
		expenses.GET("/next-number", controllers.GetNextExpenseNumber)
		expenses.GET("/:id", controllers.GetExpense)
		expenses.PUT("/:id", controllers.UpdateExpense)
		expenses.POST("/:id/cancel", controllers.CancelExpense)
		expenses.DELETE("/:id", middleware.SensitiveRoute(), controllers.DeleteExpense)
		expenses.POST("/import/csv", middleware.SensitiveRoute(), controllers.ImportExpensesCSV)
	}

	// Expense category routes (separate from product categories)
	expenseCategories := r.Group("/api/v1/expense-categories")
	expenseCategories.Use(middleware.AuthRequired())
	{
		expenseCategories.GET("", controllers.GetExpenseCategories)
		expenseCategories.POST("", controllers.CreateExpenseCategory)
		expenseCategories.POST("/bulk/create", controllers.BulkCreateExpenseCategories)
		expenseCategories.GET("/:id", controllers.GetExpenseCategory)
		expenseCategories.PUT("/:id", controllers.UpdateExpenseCategory)
		expenseCategories.DELETE("/:id", controllers.DeleteExpenseCategory)
	}

	// Dashboard routes
	dashboard := r.Group("/api/v1/dashboard")
	dashboard.Use(middleware.AuthRequired())
	{
		dashboard.GET("/stats", controllers.GetDashboardStats)
		dashboard.GET("/recent-invoices", controllers.GetRecentInvoices)
		dashboard.GET("/recent-payments", controllers.GetRecentPayments)
		dashboard.GET("/sales-report", controllers.GetSalesReport)
		dashboard.GET("/gst-report", controllers.GetGSTReport)
		dashboard.GET("/top-parties", controllers.GetTopParties)
		dashboard.GET("/daily-report", controllers.GetDailyReport)
		dashboard.GET("/daily-report/export", controllers.ExportDailyReportCSV)
		dashboard.GET("/daily-report/pdf", controllers.ExportDailyReportPDF)
		dashboard.GET("/periodic-report", controllers.GetPeriodicReport)
		dashboard.GET("/periodic-report/export", controllers.ExportPeriodicReportCSV)
		dashboard.GET("/periodic-report/pdf", controllers.ExportPeriodicReportPDF)
		dashboard.GET("/profit-loss-report", controllers.GetProfitLossReport)
		dashboard.GET("/profit-loss-report/excel", controllers.ExportProfitLossReportExcel)
		dashboard.GET("/profit-loss-report/pdf", controllers.ExportProfitLossReportPDF)
		dashboard.GET("/billwise-profit-report", controllers.GetBillwiseProfitReport)
		dashboard.GET("/invoice-profit/:id", controllers.GetInvoiceProfit)
		dashboard.GET("/product-profit-report", controllers.GetProductProfitReport)
		dashboard.GET("/billwise-profit-report/excel", controllers.ExportBillwiseProfitReportExcel)
		dashboard.GET("/billwise-profit-report/pdf", controllers.ExportBillwiseProfitReportPDF)
		dashboard.GET("/daily-profit-report", controllers.GetDailyProfitReport)
		dashboard.GET("/daily-profit-report/excel", controllers.ExportDailyProfitReportExcel)
		dashboard.GET("/daily-profit-report/pdf", controllers.ExportDailyProfitReportPDF)
		dashboard.POST("/daily-profit-report/refresh", controllers.RefreshDailyProfitReport)
		dashboard.GET("/stock-report", controllers.GetStockReport)
		dashboard.GET("/stock-report/excel", controllers.ExportStockReportExcel)
		dashboard.GET("/stock-report/pdf", controllers.ExportStockReportPDF)
		dashboard.GET("/top-selling-items", controllers.GetTopSellingItemsReport)
		dashboard.GET("/top-selling-items/excel", controllers.ExportTopSellingItemsReportExcel)
		dashboard.GET("/top-selling-items/pdf", controllers.ExportTopSellingItemsReportPDF)
		dashboard.GET("/party-balance-report", controllers.GetPartyBalanceReport)
		dashboard.GET("/party-balance-report/excel", controllers.ExportPartyBalanceReportExcel)
		dashboard.GET("/party-balance-report/pdf", controllers.ExportPartyBalanceReportPDF)
		dashboard.GET("/party-balance-report/email-settings", controllers.GetPartyBalanceReportEmailSettingsHandler)
		dashboard.PUT("/party-balance-report/email-settings", controllers.UpdatePartyBalanceReportEmailSettingsHandler)
		dashboard.POST("/party-balance-report/email-settings/send-now", controllers.SendPartyBalanceReportEmailNowHandler)

		// Daily report email automation (auto-mail PDF export to configured recipients)
		dashboard.GET("/report-email-settings", controllers.GetDailyReportEmailSettingsHandler)
		dashboard.PUT("/report-email-settings", controllers.UpdateDailyReportEmailSettingsHandler)
		dashboard.POST("/report-email-settings/send-now", controllers.SendDailyReportEmailNowHandler)
		dashboard.GET("/report-email-settings/server-time", controllers.GetServerTimeHandler)
	}

	reports := r.Group("/api/v1/reports")
	reports.Use(middleware.AuthRequired())
	{
		reports.GET("/widgets", controllers.GetReportWidgets)
		reports.GET("/sales", controllers.GetSalesReportDetailed)
		reports.GET("/tax", controllers.GetTaxReport)
		reports.GET("/revenue", controllers.GetRevenueReport)
		reports.GET("/outstanding", controllers.GetOutstandingInvoicesReport)
		reports.GET("/customers", controllers.GetCustomerWiseReport)
		reports.GET("/products", controllers.GetProductWiseReport)
		reports.GET("/categories", controllers.GetCategoryWiseReport)
		reports.GET("/payments", controllers.GetPaymentsReport)
		reports.GET("/inventory", controllers.GetInventoryReport)
		reports.GET("/custom", controllers.GetCustomReport)
	}

	// Category routes
	categories := r.Group("/api/v1/categories")
	categories.Use(middleware.AuthRequired())
	{
		categories.GET("", controllers.GetCategories)
		categories.POST("", controllers.CreateCategory)
		categories.POST("/bulk/create", controllers.BulkCreateCategories)
		categories.POST("/bulk/delete", controllers.BulkDeleteCategories)
		categories.POST("/bulk/update-status", controllers.BulkUpdateCategoryStatus)
		categories.GET("/:id", controllers.GetCategory)
		categories.PUT("/:id", controllers.UpdateCategory)
		categories.DELETE("/:id", controllers.DeleteCategory)
	}

	// POS Session routes
	posSessions := r.Group("/api/v1/pos/sessions")
	posSessions.Use(middleware.AuthRequired())
	{
		posSessions.GET("", controllers.GetPOSSessions)
		posSessions.POST("", controllers.OpenPOSSession)
		posSessions.GET("/active", controllers.GetActivePOSSession)
		posSessions.GET("/:id", controllers.GetPOSSession)
		posSessions.POST("/:id/close", controllers.ClosePOSSession)
		posSessions.GET("/:id/summary", controllers.GetPOSSessionSummary)
		posSessions.GET("/:id/cash-movements", controllers.GetCashMovements)
		posSessions.POST("/:id/cash-movements", controllers.AddCashMovement)
	}

	// POS Draft routes for multi-tab and draft support
	posDrafts := r.Group("/api/v1/pos/drafts")
	posDrafts.Use(middleware.AuthRequired())
	{
		posDrafts.GET("", controllers.GetPOSDrafts)
		posDrafts.POST("", controllers.CreatePOSDraft)
		posDrafts.GET("/:id", controllers.GetPOSDraft)
		posDrafts.PUT("/:id", controllers.UpdatePOSDraft)
		posDrafts.DELETE("/:id", controllers.DeletePOSDraft)
		posDrafts.POST("/:id/convert", controllers.ConvertDraftToInvoice)
	}

	// Inventory routes
	inventory := r.Group("/api/v1/inventory")
	inventory.Use(middleware.AuthRequired())
	{
		// Stock Balance & Valuation
		inventory.GET("/balance", controllers.GetStockBalance)
		inventory.GET("/movements", controllers.GetStockMovements)
		inventory.GET("/movements/summary", controllers.GetStockMovementSummary)
		inventory.GET("/valuation", controllers.GetInventoryValuation)
		inventory.GET("/stats", controllers.GetInventoryStats)
		inventory.POST("/snapshots/refresh-closing", controllers.RefreshStockClosing)

		// Opening stock overrides — superadmin only
		inventory.GET("/snapshots/opening-overrides", middleware.SuperAdminRequired(), controllers.ListOpeningStockOverrides)
		inventory.GET("/snapshots/position", middleware.SuperAdminRequired(), controllers.GetStockSnapshotPosition)
		inventory.POST("/snapshots/opening-override", middleware.SuperAdminRequired(), controllers.UpsertOpeningStockOverride)
		inventory.DELETE("/snapshots/opening-override/:id", middleware.SuperAdminRequired(), controllers.DeleteOpeningStockOverride)

		// Stock Entries
		inventory.GET("/entries", controllers.GetStockEntries)
		inventory.POST("/entries", controllers.CreateStockEntry)
		inventory.POST("/entries/approve-all", controllers.ApproveAllPendingStockEntries)
		inventory.PUT("/entries/:id", controllers.UpdateStockEntry)
		inventory.POST("/entries/:id/approve", controllers.ApproveStockEntry)
		inventory.POST("/entries/:id/reject", controllers.RejectStockEntry)

		// Stock Transfers
		inventory.GET("/transfers", controllers.GetStockTransfers)
		inventory.POST("/transfers", controllers.CreateStockTransfer)
		inventory.GET("/transfers/:id", controllers.GetStockTransfer)
		inventory.POST("/transfers/:id/submit", controllers.SubmitStockTransfer)
		inventory.POST("/transfers/:id/receive", controllers.ReceiveStockTransfer)

		// Inventory Stock Management
		inventory.GET("/consumptions", controllers.GetStockConsumptions)
		inventory.GET("/consumptions/purposes", controllers.GetConsumptionPurposes)
		inventory.GET("/consumptions/usage", controllers.GetStockUsageReport)
		inventory.POST("/consumptions", controllers.CreateStockConsumption)
		inventory.DELETE("/consumptions/:id", controllers.DeleteStockConsumption)
		inventory.GET("/stocks", controllers.GetInventoryStocks)
		inventory.GET("/stocks/products/:id", controllers.GetProductStock)
		inventory.GET("/stocks/search", controllers.SearchByItemCode)
		inventory.POST("/stocks/adjust", controllers.AdjustStock)
		inventory.POST("/stocks/bulk-adjust", controllers.BulkAdjustStockCSV)
		inventory.GET("/stocks/bulk-adjust/jobs/:id", controllers.GetBulkAdjustStockJob)
		inventory.POST("/stocks/bulk-update/csv", controllers.BulkUpdateStockCSV)
		inventory.POST("/stocks/bulk-update/excel", controllers.BulkUpdateStockExcel)
		inventory.POST("/stocks/reserve", controllers.ReserveStock)
		inventory.POST("/stocks/release", controllers.ReleaseStock)
		inventory.GET("/alerts/low-stock", controllers.GetLowStockAlerts)

		// Inventory Items for dropdown selection
		inventory.GET("/items", controllers.GetInventoryItems)
	}

	// Serial Number routes
	serialNumbers := r.Group("/api/v1/serial-numbers")
	serialNumbers.Use(middleware.AuthRequired())
	{
		serialNumbers.GET("", controllers.GetSerialNumbers)
		serialNumbers.POST("", controllers.CreateSerialNumber)
		serialNumbers.POST("/bulk", controllers.BulkCreateSerialNumbers)
		serialNumbers.GET("/:id", controllers.GetSerialNumber)
		serialNumbers.PUT("/:id", controllers.UpdateSerialNumber)
		serialNumbers.DELETE("/:id", controllers.DeleteSerialNumber)
	}

	// Warehouse routes
	warehouses := r.Group("/api/v1/warehouses")
	warehouses.Use(middleware.AuthRequired())
	{
		warehouses.GET("", controllers.GetWarehouses)
		warehouses.POST("", controllers.CreateWarehouse)
		warehouses.POST("/bulk/delete", controllers.BulkDeleteWarehouses)
		warehouses.POST("/bulk/update-status", controllers.BulkUpdateWarehouseStatus)
		warehouses.GET("/:id", controllers.GetWarehouse)
		warehouses.PUT("/:id", controllers.UpdateWarehouse)
		warehouses.DELETE("/:id", controllers.DeleteWarehouse)
		warehouses.GET("/:id/stock", controllers.GetWarehouseStock)
	}

	// Purchase routes
	purchase := r.Group("/api/v1/purchase")
	purchase.Use(middleware.AuthRequired())
	{
		purchase.GET("/orders", controllers.GetPurchaseOrders)
		purchase.POST("/orders", controllers.CreatePurchaseOrder)
		purchase.GET("/orders/:id", controllers.GetPurchaseOrder)
		purchase.PUT("/orders/:id", controllers.UpdatePurchaseOrder)
		purchase.POST("/orders/:id/submit", controllers.SubmitPurchaseOrder)
		purchase.DELETE("/orders/:id", controllers.DeletePurchaseOrder)
		purchase.GET("/receipts", controllers.GetPurchaseReceipts)
		purchase.POST("/receipts", controllers.CreatePurchaseReceipt)
		purchase.GET("/receipts/:id", controllers.GetPurchaseReceipt)
		purchase.POST("/receipts/:id/submit", controllers.SubmitPurchaseReceipt)
		purchase.GET("/bills", controllers.GetPurchaseBills)
		purchase.POST("/bills", controllers.CreatePurchaseBill)
		purchase.GET("/bills/stats", controllers.GetPurchaseBillStats)
		purchase.GET("/bills/:id", controllers.GetPurchaseBill)
		purchase.GET("/bills/:id/invoice-file", controllers.GetPurchaseBillInvoiceFile)
		purchase.GET("/bills/:id/invoice-file/serve", controllers.ServePurchaseBillInvoiceFile)
		purchase.GET("/bills/:id/pdf", controllers.GeneratePurchaseBillPDF)
		purchase.GET("/bills/:id/download-pdf", controllers.DownloadPurchaseBillPDF)
		purchase.PUT("/bills/:id", controllers.UpdatePurchaseBill)
		purchase.POST("/bills/:id/cancel", controllers.CancelPurchaseBill)
		purchase.DELETE("/bills/:id", controllers.DeletePurchaseBill)
		purchase.GET("/bills/vendor/:vendorId/recent-products", controllers.GetVendorRecentProducts)
		purchase.POST("/bills/labels", controllers.PrintPurchaseBillLabels)
		purchase.POST("/parse-bill-ai", controllers.ParseBillWithAI)
		purchase.POST("/bills/import/csv", middleware.SensitiveRoute(), controllers.ImportPurchaseBillsCSV)
		purchase.POST("/bills/download-pdf", controllers.DownloadPurchaseBillsPDFZip)
		purchase.POST("/bills/download-source", middleware.SuperAdminRequired(), controllers.DownloadSourcePurchaseBills)
	}

	// GST routes
	gst := r.Group("/api/v1/gst")
	gst.Use(middleware.AuthRequired())
	{
		gst.GET("/summary", controllers.GetGSTSummary)
		gst.GET("/gstr1", controllers.GetGSTR1)
		gst.GET("/gstr2", controllers.GetGSTR2)
		gst.GET("/gstr3b", controllers.GetGSTR3B)
		gst.POST("/einvoice/generate", controllers.GenerateEInvoice)
		gst.POST("/einvoice/cancel", controllers.CancelEInvoice)
		gst.GET("/einvoice/history", controllers.GetEInvoiceHistory)
		gst.POST("/ewaybill/generate", controllers.GenerateEWayBill)
		gst.POST("/ewaybill/cancel", controllers.CancelEWayBill)
		gst.GET("/ewaybill/history", controllers.GetEWayBillHistory)
		gst.GET("/hsn-rates", controllers.GetHSNRates)
		gst.GET("/hsn-search", controllers.SearchHSNCodes)

		// GST Compliance Routes
		gst.POST("/validate-gstin", controllers.ValidateGSTIN)
		gst.GET("/state-codes", controllers.GetStateCodes)

		// Tax Period Management
		gst.POST("/tax-periods", controllers.CreateTaxPeriod)
		gst.GET("/tax-periods", controllers.GetTaxPeriods)
		gst.GET("/tax-periods/:id", controllers.GetTaxPeriod)
		gst.PUT("/tax-periods/:id", controllers.UpdateTaxPeriod)

		// Input Tax Credit (ITC)
		gst.POST("/itc", controllers.CreateITC)
		gst.GET("/itc", controllers.GetITC)
		gst.PUT("/itc/:id/utilize", controllers.UtilizeITC)

		// GST Filing
		gst.POST("/filing", controllers.RecordGSTFiling)
		gst.GET("/filing", controllers.GetGSTFilingStatus)

		// GST Portal Exports
		gst.GET("/export/gstr1", controllers.GenerateGSTR1Export)
		gst.GET("/export/gstr3b", controllers.GenerateGSTR3BExport)

		// Tax Calculation
		gst.POST("/calculate", controllers.CalculateTax)
		gst.POST("/convert-price", controllers.ConvertPrice)
	}

	// HSN Semantic Search routes (public, no auth required)
	hsn := r.Group("/api/v1/hsn")
	{
		hsn.POST("/search", controllers.SearchHSNHandler)
		hsn.GET("/health", controllers.HSNHealthHandler)
	}

	// Tax Exemption routes
	taxExemptions := r.Group("/api/v1/tax-exemptions")
	taxExemptions.Use(middleware.AuthRequired())
	{
		taxExemptions.GET("", controllers.GetTaxExemptions)
		taxExemptions.POST("", controllers.CreateTaxExemption)
		taxExemptions.GET("/:id", controllers.GetTaxExemption)
		taxExemptions.PUT("/:id", controllers.UpdateTaxExemption)
		taxExemptions.DELETE("/:id", controllers.DeleteTaxExemption)
	}

	// Tax Rule routes
	taxRules := r.Group("/api/v1/tax-rules")
	taxRules.Use(middleware.AuthRequired())
	{
		taxRules.GET("", controllers.GetTaxRules)
		taxRules.POST("", controllers.CreateTaxRule)
		taxRules.GET("/applicable", controllers.GetApplicableTaxRule)
		taxRules.GET("/:id", controllers.GetTaxRule)
		taxRules.PUT("/:id", controllers.UpdateTaxRule)
		taxRules.DELETE("/:id", controllers.DeleteTaxRule)
	}

	// Tax module: regime settings (none / GST / VAT), document tax preview
	// and regime-aware returns.
	taxGroup := r.Group("/api/v1/tax")
	taxGroup.Use(middleware.AuthRequired())
	{
		taxGroup.GET("/settings", controllers.GetTaxSettings)
		taxGroup.PUT("/settings", controllers.UpdateTaxSettings)
		taxGroup.GET("/profiles", controllers.GetTaxProfiles)
		taxGroup.POST("/calculate", controllers.CalculateDocumentTax)
		taxGroup.GET("/summary", controllers.GetTaxSummary)
		taxGroup.GET("/vat-return", controllers.GetVATReturn)
	}

	// ZATCA (FATOORA) e-invoicing for Saudi VAT businesses.
	zatcaGroup := r.Group("/api/v1/zatca")
	zatcaGroup.Use(middleware.AuthRequired())
	{
		zatcaGroup.GET("/settings", controllers.GetZatcaSettings)
		zatcaGroup.PUT("/settings", controllers.UpdateZatcaSettings)
		zatcaGroup.POST("/onboard", controllers.OnboardZatca)
		zatcaGroup.POST("/reset", controllers.ResetZatcaOnboarding)
		zatcaGroup.GET("/documents", controllers.ListZatcaDocuments)
		zatcaGroup.POST("/documents/:id/retry", controllers.RetryZatcaDocument)
		zatcaGroup.GET("/documents/:id/xml", controllers.DownloadZatcaXML)
		zatcaGroup.GET("/invoices/:id", controllers.GetInvoiceZatca)
	}

	// Tax Rate routes
	taxRates := r.Group("/api/v1/tax-rates")
	taxRates.Use(middleware.AuthRequired())
	{
		taxRates.GET("", controllers.GetTaxRates)
		taxRates.POST("", controllers.CreateTaxRate)
		taxRates.GET("/default", controllers.GetDefaultTaxRate)
		taxRates.GET("/:id", controllers.GetTaxRate)
		taxRates.PUT("/:id", controllers.UpdateTaxRate)
		taxRates.DELETE("/:id", controllers.DeleteTaxRate)
	}

	// Accounting routes
	accounting := r.Group("/api/v1/accounting")
	accounting.Use(middleware.AuthRequired())
	{
		accounting.GET("/accounts", controllers.GetAccounts)
		accounting.POST("/accounts", controllers.CreateAccount)
		accounting.GET("/accounts/:id", controllers.GetAccount)
		accounting.PUT("/accounts/:id", controllers.UpdateAccount)
		accounting.DELETE("/accounts/:id", controllers.DeleteAccount)
		accounting.GET("/journal", controllers.GetJournalEntries)
		accounting.POST("/journal", controllers.CreateJournalEntry)
		accounting.GET("/journal/:id", controllers.GetJournalEntry)
		accounting.PUT("/journal/:id", controllers.UpdateJournalEntry)
		accounting.POST("/journal/:id/post", controllers.PostJournalEntry)
		accounting.DELETE("/journal/:id", controllers.DeleteJournalEntry)

		// Financial Reports
		accounting.GET("/stats", controllers.GetAccountingStats)
		accounting.GET("/trial-balance", controllers.GetTrialBalance)
		accounting.GET("/profit-loss", controllers.GetProfitLoss)
		accounting.GET("/balance-sheet", controllers.GetBalanceSheet)
		accounting.GET("/general-ledger/:id", controllers.GetGeneralLedger)
		accounting.GET("/ledgers", controllers.GetLedgers)

		// Bank Reconciliation
		accounting.POST("/bank-reconciliation", controllers.CreateBankReconciliation)
		accounting.GET("/bank-reconciliation", controllers.GetBankReconciliations)
		accounting.PUT("/bank-reconciliation/:id/complete", controllers.CompleteBankReconciliation)
	}

	// Notification routes
	notifications := r.Group("/api/v1/notifications")
	notifications.Use(middleware.AuthRequired())
	{
		notifications.GET("", controllers.GetNotifications)
		notifications.POST("", controllers.CreateNotification)
		notifications.GET("/:id", controllers.GetNotification)
		notifications.PUT("/:id/read", controllers.MarkAsRead)
		notifications.PUT("/read-all", controllers.MarkAllAsRead)
		notifications.POST("/:id/send", controllers.SendNotification)
		notifications.DELETE("/:id", controllers.DeleteNotification)

		// Notification Templates
		notifications.GET("/templates", controllers.GetNotificationTemplates)
		notifications.POST("/templates", controllers.CreateNotificationTemplate)
		notifications.PUT("/templates/:id", controllers.UpdateNotificationTemplate)
		notifications.DELETE("/templates/:id", controllers.DeleteNotificationTemplate)

		// Notification Preferences
		notifications.GET("/preferences", controllers.GetNotificationPreferences)
		notifications.PUT("/preferences/:type", controllers.UpdateNotificationPreference)

		// Automation Endpoints
		notifications.POST("/send-invoice-due-reminders", controllers.SendInvoiceDueReminders)
		notifications.POST("/send-payment-reminders", controllers.SendPaymentReminders)
		notifications.POST("/send-overdue-notifications", controllers.SendOverdueNotifications)
	}

	// Compliance & Security routes
	compliance := r.Group("/api/v1/compliance")
	compliance.Use(middleware.AuthRequired())
	{
		// Audit Logs
		compliance.GET("/audit-logs", controllers.GetComplianceAuditLogs)
		compliance.GET("/audit-logs/stats", controllers.GetAuditLogStats)

		// Role & Permission Management
		compliance.GET("/roles", controllers.GetRoles)
		compliance.POST("/roles", controllers.CreateRole)
		compliance.PUT("/roles/:id", controllers.UpdateRole)
		compliance.DELETE("/roles/:id", controllers.DeleteRole)
		compliance.GET("/permissions", controllers.GetPermissions)
		compliance.PUT("/permissions/super-admin-only", middleware.SuperAdminRequired(), controllers.UpdateSuperAdminOnlyPermissions)

		// IP Restrictions
		compliance.GET("/ip-restrictions", controllers.GetIPRestrictions)
		compliance.POST("/ip-restrictions", controllers.CreateIPRestriction)
		compliance.DELETE("/ip-restrictions/:id", controllers.DeleteIPRestriction)

		// Backup & Restore
		compliance.POST("/backups", controllers.CreateBackup)
		compliance.GET("/backups", controllers.GetBackups)
		compliance.POST("/backups/:id/restore", controllers.RestoreBackup)

		// GDPR Compliance
		compliance.POST("/gdpr-requests", controllers.CreateGDPRRequest)
		compliance.GET("/gdpr-requests", controllers.GetGDPRRequests)
		compliance.PUT("/gdpr-requests/:id/process", controllers.ProcessGDPRRequest)
	}

	// Loyalty program routes
	loyalty := r.Group("/api/v1/loyalty")
	loyalty.Use(middleware.AuthRequired())
	{
		loyalty.GET("/settings", controllers.GetLoyaltySettings)
		loyalty.PUT("/settings", controllers.UpdateLoyaltySettings)
		loyalty.GET("/stats", controllers.GetLoyaltyStats)
		loyalty.GET("/transactions", controllers.GetLoyaltyTransactions)
		loyalty.GET("/customers", controllers.GetLoyaltyCustomers)
		loyalty.GET("/parties/:party_id", controllers.GetPartyLoyaltyBalance)
		loyalty.POST("/parties/:party_id/adjust", controllers.AdjustPartyLoyalty)
		loyalty.GET("/excluded", controllers.GetLoyaltyExcludedParties)
		loyalty.PUT("/parties/:party_id/exclusion", controllers.SetPartyLoyaltyExclusion)
		loyalty.POST("/calculate-redemption", controllers.CalculateLoyaltyRedemption)
		loyalty.GET("/card-design", controllers.GetLoyaltyCardDesign)
		loyalty.PUT("/card-design", controllers.UpdateLoyaltyCardDesign)
		loyalty.GET("/cards", controllers.ListLoyaltyCards)
		loyalty.GET("/cards/lookup", controllers.LookupLoyaltyCard)
		loyalty.GET("/cards/next-available", controllers.NextAvailableLoyaltyCard)
		loyalty.POST("/cards/assign-next", controllers.AssignNextLoyaltyCard)
		loyalty.POST("/cards/generate", controllers.GenerateLoyaltyCards)
		loyalty.POST("/cards/:id/assign", controllers.AssignLoyaltyCard)
		loyalty.DELETE("/cards/:id", controllers.DeleteLoyaltyCard)
	}

	// Party routes
	parties := r.Group("/api/v1/parties")
	parties.Use(middleware.AuthRequired())
	{
		parties.GET("", controllers.GetParties)
		parties.GET("/stats", controllers.GetPartyStats)
		parties.GET("/pdf", controllers.ExportPartiesPDF)
		parties.POST("", controllers.CreateParty)
		parties.GET("/:id/ledger", controllers.GetPartyLedger)
		parties.GET("/:id/ledger/excel", controllers.ExportPartyLedgerExcel)
		parties.GET("/:id/ledger/pdf", controllers.GetPartyLedgerPDF)
		// Telegram link for the party (t.me/<bot>?start=<code>) and unlink
		parties.GET("/:id/telegram", controllers.GetPartyTelegramLink)
		parties.DELETE("/:id/telegram", controllers.UnlinkPartyTelegram)
		// Balance statement sent to the party (WhatsApp or Telegram)
		parties.GET("/statement/logs", controllers.GetPartyStatementLogs)
		parties.POST("/statement/send-bulk", controllers.SendPartyStatementsBulk)
		parties.GET("/statement/schedules", controllers.ListPartyStatementSchedules)
		parties.POST("/statement/schedules", controllers.CreatePartyStatementSchedule)
		parties.PUT("/statement/schedules/:sid", controllers.UpdatePartyStatementSchedule)
		parties.PUT("/statement/schedules/:sid/enabled", controllers.SetPartyStatementScheduleEnabled)
		parties.POST("/statement/schedules/:sid/run", controllers.RunPartyStatementScheduleNow)
		parties.DELETE("/statement/schedules/:sid", controllers.DeletePartyStatementSchedule)
		// The schedule's next run: who gets it, preview/download, overrides for that run only
		parties.GET("/statement/schedules/:sid/next-run", controllers.GetPartyStatementSchedulePreview)
		parties.POST("/statement/schedules/:sid/next-run/download", controllers.DownloadPartyStatementScheduleZip)
		parties.GET("/statement/schedules/:sid/next-run/parties/:pid/pdf", controllers.GetPartyStatementSchedulePDF)
		parties.PUT("/statement/schedules/:sid/next-run/parties/:pid", controllers.SavePartyStatementOverride)
		parties.GET("/statement/exclusions", controllers.ListPartyStatementExclusions)
		parties.POST("/statement/exclusions", controllers.AddPartyStatementExclusions)
		parties.DELETE("/statement/exclusions/:pid", controllers.RemovePartyStatementExclusion)
		parties.GET("/:id/statement/pdf", controllers.GetPartyStatementPDF)
		parties.POST("/:id/statement/send", controllers.SendPartyStatement)
		parties.GET("/:id", controllers.GetParty)
		parties.PUT("/:id", controllers.UpdateParty)
		parties.DELETE("/:id", controllers.DeleteParty)
		parties.POST("/bulk/delete", controllers.BulkDeleteParties)
		parties.POST("/bulk/update-category", controllers.BulkUpdatePartyCategory)
		parties.POST("/import/csv", middleware.SensitiveRoute(), controllers.ImportPartiesCSV)
	}

	// Sales Return routes
	salesReturns := r.Group("/api/v1/sales-returns")
	salesReturns.Use(middleware.AuthRequired())
	{
		salesReturns.GET("", controllers.GetSalesReturns)
		salesReturns.POST("", controllers.CreateSalesReturn)
		salesReturns.GET("/:id", controllers.GetSalesReturn)
		salesReturns.PUT("/:id", controllers.UpdateSalesReturn)
		salesReturns.POST("/:id/process", controllers.ProcessSalesReturn)
		salesReturns.POST("/:id/cancel", controllers.CancelSalesReturn)
		salesReturns.DELETE("/:id", controllers.DeleteSalesReturn)
	}

	// Delivery Challan routes
	deliveryChallans := r.Group("/api/v1/delivery-challans")
	deliveryChallans.Use(middleware.AuthRequired())
	{
		deliveryChallans.GET("", controllers.GetDeliveryChallans)
		deliveryChallans.POST("", controllers.CreateDeliveryChallan)
		deliveryChallans.GET("/next-number", controllers.GetNextChallanNumber)
		deliveryChallans.GET("/:id", controllers.GetDeliveryChallan)
		deliveryChallans.PUT("/:id", controllers.UpdateDeliveryChallan)
		deliveryChallans.DELETE("/:id", controllers.DeleteDeliveryChallan)
	}

	// Credit Note routes
	creditNotes := r.Group("/api/v1/credit-notes")
	creditNotes.Use(middleware.AuthRequired())
	{
		creditNotes.GET("", controllers.GetCreditNotes)
		creditNotes.POST("", controllers.CreateCreditNote)
		creditNotes.GET("/next-number", controllers.GetNextCreditNoteNumber)
		creditNotes.GET("/:id", controllers.GetCreditNote)
		creditNotes.PUT("/:id", controllers.UpdateCreditNote)
		creditNotes.POST("/:id/issue", controllers.IssueCreditNote)
		creditNotes.POST("/:id/cancel", controllers.CancelCreditNote)
		creditNotes.DELETE("/:id", middleware.SensitiveRoute(), controllers.DeleteCreditNote)
	}

	// Purchase Return routes
	purchaseReturns := r.Group("/api/v1/purchase-returns")
	purchaseReturns.Use(middleware.AuthRequired())
	{
		purchaseReturns.GET("", controllers.GetPurchaseReturns)
		purchaseReturns.POST("", controllers.CreatePurchaseReturn)
		purchaseReturns.GET("/:id", controllers.GetPurchaseReturn)
		purchaseReturns.PUT("/:id", controllers.UpdatePurchaseReturn)
		purchaseReturns.POST("/:id/process", controllers.ProcessPurchaseReturn)
		purchaseReturns.POST("/:id/cancel", controllers.CancelPurchaseReturn)
		purchaseReturns.DELETE("/:id", controllers.DeletePurchaseReturn)
	}

	// Debit Note routes
	debitNotes := r.Group("/api/v1/debit-notes")
	debitNotes.Use(middleware.AuthRequired())
	{
		debitNotes.GET("", controllers.GetDebitNotes)
		debitNotes.POST("", controllers.CreateDebitNote)
		debitNotes.GET("/next-number", controllers.GetNextDebitNoteNumber)
		debitNotes.GET("/:id", controllers.GetDebitNote)
		debitNotes.PUT("/:id", controllers.UpdateDebitNote)
		debitNotes.POST("/:id/issue", controllers.IssueDebitNote)
		debitNotes.POST("/:id/cancel", controllers.CancelDebitNote)
		debitNotes.DELETE("/:id", middleware.SensitiveRoute(), controllers.DeleteDebitNote)
	}

	// Cash & Bank routes
	cashBank := r.Group("/api/v1/cash-bank")
	cashBank.Use(middleware.AuthRequired())
	{
		cashBank.GET("/summary", controllers.GetCashBankSummary)
		cashBank.GET("/accounts", controllers.GetBankAccounts)
		cashBank.POST("/accounts", controllers.CreateBankAccount)
		cashBank.GET("/accounts/:id", controllers.GetBankAccount)
		cashBank.PUT("/accounts/:id", controllers.UpdateBankAccount)
		cashBank.PUT("/accounts/:id/set-primary", controllers.SetPrimaryBankAccount)
		cashBank.DELETE("/accounts/:id", controllers.DeleteBankAccount)
		cashBank.GET("/payment-method-mappings", controllers.GetPaymentMethodMappings)
		cashBank.PUT("/payment-method-mappings", controllers.UpdatePaymentMethodMappings)
		cashBank.GET("/transactions", controllers.GetCashTransactions)
		cashBank.GET("/transactions/:id", controllers.GetCashTransaction)
		cashBank.POST("/transactions/add", controllers.AddMoney)
		cashBank.POST("/transactions/reduce", controllers.ReduceMoney)
		cashBank.POST("/transactions/transfer", controllers.TransferMoney)
		cashBank.DELETE("/transactions/:id", middleware.SensitiveRoute(), controllers.DeleteCashTransaction)
	}

	// Partner routes (profit sharing)
	partners := r.Group("/api/v1/partners")
	partners.Use(middleware.AuthRequired())
	{
		partners.GET("", controllers.GetPartners)
		partners.POST("", controllers.CreatePartner)
		partners.GET("/:id", controllers.GetPartner)
		partners.PUT("/:id", controllers.UpdatePartner)
		partners.DELETE("/:id", controllers.DeletePartner)
	}

	// Profit Distribution routes
	profitDistributions := r.Group("/api/v1/profit-distributions")
	profitDistributions.Use(middleware.AuthRequired())
	{
		profitDistributions.GET("", controllers.GetProfitDistributions)
		profitDistributions.POST("", controllers.CreateProfitDistribution)
		profitDistributions.GET("/next-number", controllers.GetNextDistributionNumber)
		profitDistributions.GET("/:id", controllers.GetProfitDistribution)
		profitDistributions.DELETE("/:id", controllers.DeleteProfitDistribution)
	}

	// Staff routes
	staff := r.Group("/api/v1/staff")
	staff.Use(middleware.AuthRequired())
	{
		staff.GET("", controllers.GetStaffs)
		staff.POST("", controllers.CreateStaff)
		staff.POST("/bulk/delete", controllers.BulkDeleteStaff)
		staff.POST("/bulk/update-status", controllers.BulkUpdateStaffStatus)
		staff.GET("/:id", controllers.GetStaff)
		staff.PUT("/:id", controllers.UpdateStaff)
		staff.DELETE("/:id", controllers.DeleteStaff)
		staff.GET("/:id/balance", controllers.GetStaffBalance)
		staff.GET("/balances", controllers.GetStaffBalances)
		staff.GET("/login-accounts", controllers.GetStaffLoginAccounts)
		staff.PUT("/:id/login", controllers.SetStaffLogin)

		// Staff Deductions routes
		staff.GET("/deductions", controllers.GetStaffDeductions)
		staff.GET("/deductions/stats", controllers.GetStaffDeductionStats)
		staff.GET("/deductions/next-number", controllers.GetNextDeductionNumber)
		staff.POST("/deductions", controllers.CreateStaffDeduction)
		staff.GET("/deductions/:id", controllers.GetStaffDeduction)
		staff.PUT("/deductions/:id", controllers.UpdateStaffDeduction)
		staff.DELETE("/deductions/:id", controllers.DeleteStaffDeduction)

		// Staff Advance Payments routes
		staff.GET("/advances", controllers.GetStaffAdvancePayments)
		staff.GET("/advances/stats", controllers.GetStaffAdvanceStats)
		staff.GET("/advances/next-number", controllers.GetNextAdvanceNumber)
		staff.POST("/advances", controllers.CreateStaffAdvancePayment)
		staff.GET("/advances/:id", controllers.GetStaffAdvancePayment)
		staff.PUT("/advances/:id", controllers.UpdateStaffAdvancePayment)
		staff.POST("/advances/:id/recover", controllers.RecoverStaffAdvance)
		staff.POST("/advances/:id/cancel", controllers.CancelStaffAdvance)
		staff.DELETE("/advances/:id", controllers.DeleteStaffAdvancePayment)

		// Salary advances staff asked for from My Work
		staff.GET("/advance-requests", controllers.GetAdvanceRequests)
		staff.POST("/advance-requests/:id/approve", controllers.ApproveAdvanceRequest)
		staff.POST("/advance-requests/:id/reject", controllers.RejectAdvanceRequest)

		// Staff Extra Amounts routes
		staff.GET("/extras", controllers.GetStaffExtraAmounts)
		staff.GET("/extras/next-number", controllers.GetNextExtraNumber)
		staff.POST("/extras", controllers.CreateStaffExtraAmount)
		staff.GET("/extras/:id", controllers.GetStaffExtraAmount)
		staff.PUT("/extras/:id", controllers.UpdateStaffExtraAmount)
		staff.POST("/extras/:id/redeem", controllers.RedeemStaffExtra)
		staff.DELETE("/extras/:id", controllers.DeleteStaffExtraAmount)
	}

	// My Work: the caller's own attendance and pay
	myWork := r.Group("/api/v1/my-work")
	myWork.Use(middleware.AuthRequired())
	{
		myWork.GET("", controllers.GetMyWork)
		myWork.GET("/attendance", controllers.GetMyAttendance)
		myWork.POST("/attendance", controllers.MarkMyAttendance)
		myWork.POST("/attendance/check-out", controllers.CheckOutMyAttendance)
		myWork.GET("/salary", controllers.GetMySalary)
		myWork.GET("/payroll", controllers.GetMyPayrolls)
		myWork.GET("/advances", controllers.GetMyAdvances)
		myWork.GET("/advance-requests", controllers.GetMyAdvanceRequests)
		myWork.POST("/advance-requests", controllers.CreateMyAdvanceRequest)
		myWork.POST("/advance-requests/:id/withdraw", controllers.WithdrawMyAdvanceRequest)
	}

	// Attendance routes
	attendance := r.Group("/api/v1/attendance")
	attendance.Use(middleware.AuthRequired())
	{
		attendance.GET("", controllers.GetAttendance)
		attendance.GET("/stats", controllers.GetAttendanceStats)
		attendance.POST("", controllers.MarkAttendance)
		attendance.POST("/bulk", controllers.BulkMarkAttendance)
		attendance.POST("/bulk/delete", controllers.BulkDeleteAttendance)
		attendance.GET("/staff/:staff_id", controllers.GetStaffAttendance)
		attendance.DELETE("/:id", controllers.DeleteAttendance)
	}

	// Payroll routes
	payroll := r.Group("/api/v1/payroll")
	payroll.Use(middleware.AuthRequired())
	{
		payroll.GET("", controllers.GetPayrolls)
		payroll.GET("/stats", controllers.GetPayrollStats)
		payroll.GET("/next-number", controllers.GetNextPaymentNumber)
		payroll.GET("/calculate", controllers.CalculatePayroll)
		payroll.POST("", controllers.CreatePayroll)
		payroll.POST("/bulk/delete", controllers.BulkDeletePayrolls)
		payroll.POST("/bulk/update-status", controllers.BulkUpdatePayrollStatus)
		payroll.GET("/:id", controllers.GetPayroll)
		payroll.PUT("/:id", controllers.UpdatePayroll)
		payroll.DELETE("/:id", controllers.DeletePayroll)
		payroll.POST("/:id/cancel", controllers.CancelPayroll)
		payroll.GET("/:id/payments", controllers.GetPayrollPayments)
		payroll.POST("/:id/payments", controllers.CreatePayrollPayment)
		payroll.DELETE("/:id/payments/:paymentId", controllers.DeletePayrollPayment)
	}

	// Settings routes
	settings := r.Group("/api/v1/settings")
	settings.Use(middleware.AuthRequired())
	{
		// Invoice Settings
		settings.GET("/invoice", controllers.GetInvoiceSettings)
		settings.PUT("/invoice", controllers.UpdateInvoiceSettings)

		// App appearance (colour theme)
		settings.GET("/appearance", controllers.GetAppearanceSettings)
		settings.PUT("/appearance", controllers.UpdateAppearanceSettings)
		settings.GET("/invoice-custom-fields", controllers.GetInvoiceCustomFieldDefinitions)
		settings.POST("/invoice-custom-fields", controllers.CreateInvoiceCustomFieldDefinition)
		settings.PUT("/invoice-custom-fields/:id", controllers.UpdateInvoiceCustomFieldDefinition)
		settings.DELETE("/invoice-custom-fields/:id", controllers.DeleteInvoiceCustomFieldDefinition)

		// Print Settings
		settings.GET("/print", controllers.GetPrintSettings)
		settings.PUT("/print", controllers.UpdatePrintSettings)

		// Weighing scale settings
		settings.GET("/weighing-scale", controllers.GetWeighingScaleSettings)
		settings.PUT("/weighing-scale", controllers.UpdateWeighingScaleSettings)

		// Attendance reminder settings
		settings.GET("/attendance-reminder", controllers.GetAttendanceReminderSettings)
		settings.PUT("/attendance-reminder", controllers.UpdateAttendanceReminderSettings)

		// WhatsApp invoice message (WhatsApp Cloud API), per store
		settings.GET("/whatsapp-invoice", controllers.GetWhatsAppInvoiceSettings)
		settings.PUT("/whatsapp-invoice", controllers.UpdateWhatsAppInvoiceSettings)
		settings.PUT("/whatsapp-invoice/enabled", controllers.SetWhatsAppInvoiceEnabled)
		settings.POST("/whatsapp-invoice/test", controllers.TestWhatsAppInvoice)
		settings.GET("/whatsapp-invoice/logs", controllers.GetWhatsAppInvoiceLogs)

		// Telegram bot (invoices, statements, owner alerts, reports), per store
		settings.GET("/telegram", controllers.GetTelegramSettings)
		settings.PUT("/telegram", controllers.UpdateTelegramSettings)
		settings.POST("/telegram/test", controllers.TestTelegram)
		settings.GET("/telegram/logs", controllers.GetTelegramLogs)

		// Party balance statement messages (template + default period), per store
		settings.GET("/party-statement", controllers.GetPartyStatementSettings)
		settings.PUT("/party-statement", controllers.UpdatePartyStatementSettings)
		settings.POST("/party-statement/test", controllers.TestPartyStatement)

		// Scheduled custom messages (reminders etc.) to parties, staff, users and
		// extra contacts over WhatsApp / Telegram / email / SMS, per store
		settings.GET("/scheduled-messages", controllers.ListScheduledMessages)
		settings.GET("/scheduled-messages/options", controllers.GetScheduledMessageOptions)
		settings.POST("/scheduled-messages", controllers.CreateScheduledMessage)
		settings.POST("/scheduled-messages/preview", controllers.PreviewScheduledMessage)
		settings.PUT("/scheduled-messages/:id", controllers.UpdateScheduledMessage)
		settings.PUT("/scheduled-messages/:id/active", controllers.SetScheduledMessageActive)
		settings.DELETE("/scheduled-messages/:id", controllers.DeleteScheduledMessage)
		settings.POST("/scheduled-messages/:id/send-now", controllers.SendScheduledMessageNow)
		settings.GET("/scheduled-messages/:id/deliveries", controllers.GetScheduledMessageDeliveries)

		// Reminders
		settings.GET("/reminders", controllers.GetReminders)
		settings.POST("/reminders", controllers.CreateReminder)
		settings.PUT("/reminders/:id", controllers.UpdateReminder)
		settings.DELETE("/reminders/:id", controllers.DeleteReminder)

		// CA Report Sharing
		settings.GET("/ca-sharing", controllers.GetCAReportSharing)
		settings.POST("/ca-sharing", controllers.CreateCAReportSharing)
		settings.PUT("/ca-sharing/:id", controllers.UpdateCAReportSharing)
		settings.DELETE("/ca-sharing/:id", controllers.DeleteCAReportSharing)

		// Account Settings
		settings.POST("/change-password", controllers.ChangePassword)
		settings.POST("/users/:id/reset-password", controllers.ResetUserPassword)

		// User Management
		settings.GET("/users", controllers.GetBusinessUsers)
		settings.POST("/users", controllers.CreateBusinessUser)
		settings.PUT("/users/:id", controllers.UpdateBusinessUser)
		settings.DELETE("/users/:id", controllers.DeleteBusinessUser)
	}

	userMgmt := r.Group("/api/v1/user-management")
	userMgmt.Use(middleware.AuthRequired())
	{
		userMgmt.GET("/overview", controllers.GetUserManagementOverview)
		userMgmt.GET("/activity-logs", controllers.GetActivityLogs)
		userMgmt.GET("/2fa/status", controllers.GetTwoFactorStatus)
		userMgmt.POST("/2fa/setup", controllers.SetupTwoFactor)
		userMgmt.POST("/2fa/enable", controllers.EnableTwoFactor)
		userMgmt.POST("/2fa/disable", controllers.DisableTwoFactor)
	}

	// Products routes
	products := r.Group("/api/v1/products")
	products.Use(middleware.AuthRequired())
	{
		products.GET("", controllers.GetProducts)
		products.POST("", controllers.CreateProduct)
		products.GET("/generate-item-code", controllers.GenerateProductItemCode)
		products.GET("/next-plu", controllers.NextProductPLU)
		products.GET("/check-item-code", controllers.CheckProductItemCode)
		products.GET("/check-plu", controllers.CheckProductPLU)
		products.GET("/units", controllers.GetProductUnits)
		products.GET("/:id", controllers.GetProduct)
		products.PUT("/:id", controllers.UpdateProduct)
		products.DELETE("/:id", controllers.DeleteProduct)
		products.GET("/export/csv", controllers.ExportProductsCSV)
		products.GET("/export/excel", controllers.ExportProductsExcel)
		products.POST("/import/csv", controllers.ImportProductsCSV)
		products.POST("/import/excel", controllers.ImportProductsExcel)
		products.GET("/:id/print-label", controllers.PrintProductLabel)
		products.POST("/:id/print-label", controllers.PrintProductLabel)
		products.POST("/print-labels", controllers.PrintProductLabels)
		products.GET("/:id/images", controllers.GetProductImages)
		products.POST("/:id/images", controllers.CreateProductImage)
		products.GET("/:id/variants", controllers.GetProductVariants)
		products.POST("/:id/variants", controllers.CreateProductVariant)
	}

	// Product Image routes
	productImages := r.Group("/api/v1/product-images")
	productImages.Use(middleware.AuthRequired())
	{
		productImages.PUT("/:id", controllers.UpdateProductImage)
		productImages.DELETE("/:id", controllers.DeleteProductImage)
		productImages.POST("/:product-id/reorder", controllers.ReorderProductImages)
	}

	// Product Variant routes
	productVariants := r.Group("/api/v1/product-variants")
	productVariants.Use(middleware.AuthRequired())
	{
		productVariants.GET("/:id", controllers.GetProductVariant)
		productVariants.PUT("/:id", controllers.UpdateProductVariant)
		productVariants.DELETE("/:id", controllers.DeleteProductVariant)
	}

	// Drafts routes
	drafts := r.Group("/api/v1/drafts")
	drafts.Use(middleware.AuthRequired())
	{
		drafts.GET("", controllers.GetDrafts)
		drafts.POST("", controllers.CreateDraft)
		drafts.GET("/:id", controllers.GetDraft)
		drafts.PUT("/:id", controllers.UpdateDraft)
		drafts.DELETE("/:id", controllers.DeleteDraft)
	}

	// Sync routes for offline functionality
	sync := r.Group("/api/v1/sync")
	sync.Use(middleware.AuthRequired())
	{
		sync.POST("/queue", controllers.QueueOfflineOperation)
		sync.GET("/pending", controllers.GetPendingSyncs)
		sync.POST("/sync", controllers.SyncOfflineData)
		sync.POST("/clear", controllers.ClearSyncedItems)
		sync.GET("/status", controllers.GetSyncStatus)
	}

	// SMS Marketing routes
	smsMarketing := r.Group("/api/v1/sms-marketing")
	smsMarketing.Use(middleware.AuthRequired())
	{
		smsMarketing.GET("", controllers.GetSMSCampaigns)
		smsMarketing.GET("/stats", controllers.GetSMSStats)
		smsMarketing.POST("", controllers.CreateSMSCampaign)
		smsMarketing.GET("/:id", controllers.GetSMSCampaign)
		smsMarketing.PUT("/:id", controllers.UpdateSMSCampaign)
		smsMarketing.DELETE("/:id", controllers.DeleteSMSCampaign)
		smsMarketing.POST("/:id/send", controllers.SendSMSCampaign)
		smsMarketing.POST("/:id/schedule", controllers.ScheduleSMSCampaign)
	}

	// Email Marketing routes
	emailMarketing := r.Group("/api/v1/email-marketing")
	emailMarketing.Use(middleware.AuthRequired())
	{
		emailMarketing.GET("", controllers.GetEmailCampaigns)
		emailMarketing.GET("/stats", controllers.GetEmailStats)
		emailMarketing.POST("", controllers.CreateEmailCampaign)
		emailMarketing.GET("/:id", controllers.GetEmailCampaign)
		emailMarketing.PUT("/:id", controllers.UpdateEmailCampaign)
		emailMarketing.DELETE("/:id", controllers.DeleteEmailCampaign)
		emailMarketing.POST("/:id/send", controllers.SendEmailCampaign)
		emailMarketing.POST("/:id/resend", controllers.ResendEmailCampaign)
		emailMarketing.POST("/:id/schedule", controllers.ScheduleEmailCampaign)
	}

	// Marketing campaigns (per store): multi-channel offers / promotions sent
	// over the store's existing WhatsApp, Telegram, email and SMS connections.
	marketing := r.Group("/api/v1/marketing")
	marketing.Use(middleware.AuthRequired(), controllers.MarketingPageRequired())
	{
		marketing.GET("/channels", controllers.GetMarketingChannels)
		marketing.GET("/stats", controllers.GetMarketingStats)
		marketing.GET("/occasions", controllers.GetMarketingOccasions)
		marketing.GET("/calendar", controllers.GetMarketingCalendar)
		marketing.POST("/audience/preview", controllers.PreviewMarketingAudience)
		// Audience groups (non-overlapping batches) and the always-include list
		marketing.GET("/audience-groups", controllers.ListMarketingAudienceGroups)
		marketing.POST("/audience-groups", controllers.CreateMarketingAudienceGroup)
		marketing.POST("/audience-groups/split", controllers.SplitMarketingAudience)
		marketing.POST("/audience-groups/distribute", controllers.DistributeMarketingAudience)
		marketing.PUT("/audience-groups/:id", controllers.UpdateMarketingAudienceGroup)
		marketing.DELETE("/audience-groups/:id", controllers.DeleteMarketingAudienceGroup)
		marketing.POST("/audience-groups/:id/members", controllers.AddMarketingAudienceMembers)
		marketing.POST("/audience-groups/:id/members/remove", controllers.RemoveMarketingAudienceMembers)
		marketing.POST("/test", controllers.TestMarketingMessage)
		marketing.POST("/banner", controllers.UploadMarketingBanner)
		marketing.GET("/campaigns", controllers.ListMarketingCampaigns)
		marketing.POST("/campaigns", controllers.CreateMarketingCampaign)
		marketing.GET("/campaigns/:id", controllers.GetMarketingCampaign)
		marketing.PUT("/campaigns/:id", controllers.UpdateMarketingCampaign)
		marketing.DELETE("/campaigns/:id", controllers.DeleteMarketingCampaign)
		marketing.POST("/campaigns/:id/send", controllers.SendMarketingCampaign)
		marketing.POST("/campaigns/:id/cancel-schedule", controllers.CancelMarketingSchedule)
		marketing.POST("/campaigns/:id/duplicate", controllers.DuplicateMarketingCampaign)
		marketing.GET("/campaigns/:id/deliveries", controllers.GetMarketingDeliveries)
		// WhatsApp opt-outs ("Reply STOP to unsubscribe")
		marketing.GET("/whatsapp-inbound", controllers.GetWhatsAppInboundSettings)
		marketing.GET("/opt-outs", controllers.ListMarketingOptOuts)
		marketing.POST("/opt-outs", controllers.AddMarketingOptOut)
		marketing.DELETE("/opt-outs/:id", controllers.DeleteMarketingOptOut)
	}

	// WhatsApp Marketing routes
	whatsappMarketing := r.Group("/api/v1/whatsapp-marketing")
	whatsappMarketing.Use(middleware.AuthRequired())
	{
		whatsappMarketing.GET("", controllers.GetWhatsAppCampaigns)
		whatsappMarketing.GET("/stats", controllers.GetWhatsAppStats)
		whatsappMarketing.POST("", controllers.CreateWhatsAppCampaign)
		whatsappMarketing.GET("/:id", controllers.GetWhatsAppCampaign)
		whatsappMarketing.PUT("/:id", controllers.UpdateWhatsAppCampaign)
		whatsappMarketing.DELETE("/:id", controllers.DeleteWhatsAppCampaign)
		whatsappMarketing.POST("/:id/send", controllers.SendWhatsAppCampaign)
		whatsappMarketing.POST("/:id/schedule", controllers.ScheduleWhatsAppCampaign)
	}

	// Developer Settings routes (super admin only)
	developerSettings := r.Group("/api/v1/developer-settings")
	developerSettings.Use(middleware.AuthRequired(), middleware.SuperAdminRequired())
	{
		developerSettings.GET("", controllers.GetDeveloperSettings)
		developerSettings.PUT("", controllers.UpdateDeveloperSettings)
		developerSettings.POST("/test-email", controllers.TestEmailConnection)
		developerSettings.POST("/test-whatsapp", controllers.TestWhatsAppConnection)
		developerSettings.POST("/test-sms", controllers.TestSMSConnection)

		// Integrations (per active store): status overview plus the
		// credentials that used to be editable outside Developer Settings.
		developerSettings.GET("/integrations", controllers.GetIntegrationsOverview)
		developerSettings.GET("/integrations/ai", controllers.GetAIIntegration)
		developerSettings.PUT("/integrations/ai", controllers.UpdateAIIntegration)
		developerSettings.POST("/integrations/ai/test", controllers.TestAIIntegration)
		developerSettings.POST("/integrations/ai/models", controllers.ListAIModels)
		developerSettings.GET("/integrations/whatsapp-gateway", controllers.GetWhatsAppGatewayIntegration)
		developerSettings.PUT("/integrations/whatsapp-gateway", controllers.UpdateWhatsAppGatewayIntegration)
		developerSettings.GET("/integrations/whatsapp-gateway/fast2sms-wallet", controllers.GetFast2SMSWalletBalance)

		// Nightly database maintenance (dead-tuple / bloat cleanup, IST schedule)
		developerSettings.GET("/db-maintenance", controllers.GetDBMaintenanceSettingsHandler)
		developerSettings.PUT("/db-maintenance", controllers.UpdateDBMaintenanceSettingsHandler)
		developerSettings.POST("/db-maintenance/run-now", controllers.RunDBMaintenanceNowHandler)

		// Database backups (scheduled dumps + optional cloud upload)
		developerSettings.GET("/db-backup", controllers.GetDBBackupSettingsHandler)
		developerSettings.PUT("/db-backup", controllers.UpdateDBBackupSettingsHandler)
		developerSettings.POST("/db-backup/run-now", controllers.RunDBBackupNowHandler)
		developerSettings.POST("/db-backup/test-destination", controllers.TestDBBackupDestinationHandler)
		developerSettings.GET("/db-backup/records/:id/download", controllers.DownloadDBBackupRecordHandler)
		developerSettings.DELETE("/db-backup/records/:id", controllers.DeleteDBBackupRecordHandler)

		// Inbound webhook monitor: logged requests, detail, stats, purge
		developerSettings.GET("/webhooks/logs", controllers.ListWebhookLogs)
		developerSettings.DELETE("/webhooks/logs", controllers.DeleteWebhookLogs)
		developerSettings.GET("/webhooks/logs/:id", controllers.GetWebhookLog)
		developerSettings.GET("/webhooks/stats", controllers.GetWebhookStats)
		developerSettings.GET("/webhooks/endpoints", controllers.ListWebhookEndpoints)
	}

	// Page / menu feature flags (read: any auth user; write: super admin)
	pageFeatures := r.Group("/api/v1/page-features")
	pageFeatures.Use(middleware.AuthRequired())
	{
		pageFeatures.GET("", controllers.GetPageFeatures)
		pageFeatures.PUT("", middleware.SuperAdminRequired(), controllers.UpdatePageFeatures)
	}

	// Sale discount mode + auto-discount rule (read: any auth user; write: super admin)
	saleDiscountSettings := r.Group("/api/v1/sale-discount-settings")
	saleDiscountSettings.Use(middleware.AuthRequired())
	{
		saleDiscountSettings.GET("", controllers.GetSaleDiscountSettings)
		saleDiscountSettings.PUT("", middleware.SensitiveRoute(), controllers.UpdateSaleDiscountSettings)
	}

	// Discount transaction history for the dedicated Discount page.
	discounts := r.Group("/api/v1/discounts")
	discounts.Use(middleware.AuthRequired())
	{
		discounts.GET("/transactions", controllers.GetDiscountTransactions)
	}

	// Scheduled promotional discounts offered while billing (invoice form + POS).
	promotions := r.Group("/api/v1/promotions")
	promotions.Use(middleware.AuthRequired())
	{
		promotions.GET("", controllers.ListPromotions)
		promotions.POST("", controllers.CreatePromotion)
		promotions.PUT("/:id", controllers.UpdatePromotion)
		promotions.DELETE("/:id", controllers.DeletePromotion)
	}

	// In-app support requests (users → platform super admin)
	supportRequests := r.Group("/api/v1/support-requests")
	supportRequests.Use(middleware.AuthRequired())
	{
		supportRequests.GET("", controllers.ListMySupportRequests)
		supportRequests.POST("", controllers.CreateSupportRequest)
		supportRequests.GET("/:id", controllers.GetSupportRequest)
		supportRequests.PUT("/:id/close", controllers.CloseSupportRequest)
		supportRequests.POST("/:id/replies", controllers.CreateSupportRequestReply)
	}

	adminSupportRequests := r.Group("/api/v1/admin/support-requests")
	adminSupportRequests.Use(middleware.AuthRequired(), middleware.SuperAdminRequired())
	{
		adminSupportRequests.GET("", controllers.AdminListSupportRequests)
		adminSupportRequests.GET("/:id", controllers.AdminGetSupportRequest)
		adminSupportRequests.PUT("/:id", controllers.AdminUpdateSupportRequest)
		adminSupportRequests.POST("/:id/replies", controllers.CreateSupportRequestReply)
	}

	// Backoffice notification module (super admin only): event registry,
	// external channel configuration (SMTP/Telegram/WhatsApp/SMS/Push),
	// broadcasts and delivery log.
	adminNotifications := r.Group("/api/v1/admin/notifications")
	adminNotifications.Use(middleware.AuthRequired(), middleware.SuperAdminRequired())
	{
		adminNotifications.GET("/events", controllers.AdminListNotificationEvents)
		adminNotifications.POST("/events", controllers.AdminCreateNotificationEvent)
		adminNotifications.GET("/events/:id", controllers.AdminGetNotificationEvent)
		adminNotifications.PUT("/events/:id", controllers.AdminUpdateNotificationEvent)
		adminNotifications.DELETE("/events/:id", controllers.AdminDeleteNotificationEvent)
		adminNotifications.POST("/events/:id/trigger", controllers.AdminTriggerNotificationEvent)

		adminNotifications.GET("/channels", controllers.AdminListNotificationChannels)
		adminNotifications.PUT("/channels/:channel", controllers.AdminUpdateNotificationChannel)
		adminNotifications.POST("/channels/:channel/test", controllers.AdminTestNotificationChannel)

		adminNotifications.POST("/broadcast", controllers.AdminBroadcastNotification)

		adminNotifications.GET("/deliveries", controllers.AdminListNotificationDeliveries)
		adminNotifications.DELETE("/deliveries", controllers.AdminClearNotificationDeliveries)
	}

	// In-app announcements — active list readable by any signed-in user.
	announcements := r.Group("/api/v1/announcements")
	announcements.Use(middleware.AuthRequired())
	{
		announcements.GET("/active", controllers.ListActiveAnnouncements)
	}

	// Subscription plans & store subscriptions (super admin backoffice).
	adminSubscriptions := r.Group("/api/v1/admin/subscriptions")
	adminSubscriptions.Use(middleware.AuthRequired(), middleware.SuperAdminRequired())
	{
		adminSubscriptions.GET("/overview", controllers.AdminSubscriptionOverview)
		adminSubscriptions.GET("/billing-settings", controllers.AdminGetSubscriptionBillingSettings)
		adminSubscriptions.PUT("/billing-settings", controllers.AdminUpdateSubscriptionBillingSettings)
		adminSubscriptions.POST("/billing-settings/preview", controllers.AdminPreviewSubscriptionDocument)
		adminSubscriptions.GET("/plans", controllers.AdminListSubscriptionPlans)
		adminSubscriptions.POST("/plans", controllers.AdminCreateSubscriptionPlan)
		adminSubscriptions.PUT("/plans/:id", controllers.AdminUpdateSubscriptionPlan)
		adminSubscriptions.DELETE("/plans/:id", controllers.AdminDeleteSubscriptionPlan)
		adminSubscriptions.GET("", controllers.AdminListSubscriptions)
		adminSubscriptions.POST("", controllers.AdminCreateSubscription)
		adminSubscriptions.GET("/:id", controllers.AdminGetSubscription)
		adminSubscriptions.PATCH("/:id", controllers.AdminUpdateSubscription)
		adminSubscriptions.POST("/:id/cancel", controllers.AdminCancelSubscription)
		adminSubscriptions.POST("/:id/payments", controllers.AdminCreateSubscriptionPayment)
		adminSubscriptions.DELETE("/:id/payments/:paymentId", controllers.AdminDeleteSubscriptionPayment)
		adminSubscriptions.GET("/:id/cycles/:cycleId/invoice", controllers.AdminSubscriptionInvoicePDF)
		adminSubscriptions.GET("/:id/payments/:paymentId/receipt", controllers.AdminSubscriptionReceiptPDF)
	}

	// My Plan: the active store's subscription and history (any store user).
	myPlan := r.Group("/api/v1/my-plan")
	myPlan.Use(middleware.AuthRequired(), controllers.MyPlanPageRequired())
	{
		myPlan.GET("", controllers.GetMyPlan)
		myPlan.GET("/history", controllers.GetMyPlanHistory)
		myPlan.GET("/invoices/:cycleId", controllers.MyPlanInvoicePDF)
		myPlan.GET("/receipts/:paymentId", controllers.MyPlanReceiptPDF)
	}

	// Announcement publishing (super admin backoffice): CRUD + image upload.
	adminAnnouncements := r.Group("/api/v1/admin/announcements")
	adminAnnouncements.Use(middleware.AuthRequired(), middleware.SuperAdminRequired())
	{
		adminAnnouncements.GET("", controllers.AdminListAnnouncements)
		adminAnnouncements.POST("", controllers.AdminCreateAnnouncement)
		adminAnnouncements.GET("/:id", controllers.AdminGetAnnouncement)
		adminAnnouncements.PUT("/:id", controllers.AdminUpdateAnnouncement)
		adminAnnouncements.DELETE("/:id", controllers.AdminDeleteAnnouncement)
		adminAnnouncements.POST("/image", controllers.AdminUploadAnnouncementImage)
	}

	// Public support contact channels (read: any auth user; write: super admin)
	supportSettings := r.Group("/api/v1/support-settings")
	supportSettings.Use(middleware.AuthRequired())
	{
		supportSettings.GET("", controllers.GetSupportContactSettings)
		supportSettings.PUT("", middleware.SuperAdminRequired(), controllers.UpdateSupportContactSettings)
	}

	// Audit Log routes (super admin only)
	audit := r.Group("/api/v1/audit")
	audit.Use(middleware.AuthRequired(), middleware.SensitiveRoute())
	{
		audit.GET("/logs", controllers.GetAuditLogs)
		audit.GET("/logs/:id", controllers.GetAuditLog)
		audit.GET("/stats", controllers.GetAuditStats)
		audit.GET("/logs/export", controllers.ExportAuditLogs)
		audit.DELETE("/logs", middleware.SuperAdminRequired(), controllers.DeleteAuditLogs)
		audit.GET("/retention", middleware.SuperAdminRequired(), controllers.GetAuditRetentionSettings)
		audit.PUT("/retention", middleware.SuperAdminRequired(), controllers.UpdateAuditRetentionSettings)
		audit.POST("/archive", middleware.SuperAdminRequired(), controllers.ArchiveAuditLogs)
		audit.GET("/archives", controllers.GetArchivedAuditLogs)
	}

	// Printer routes (thermal + A4 document print)
	printer := r.Group("/api/v1/printer")
	printer.Use(middleware.AuthRequired())
	{
		printer.POST("/thermal", controllers.GenerateThermalPrint)
		printer.POST("/document", controllers.GenerateDocumentPrint)
		printer.GET("/thermal/preview", controllers.GetThermalPrintPreview)
		printer.GET("/barcode/preview", controllers.GetBarcodePrintPreview)
	}

	// Customer portal — business admin (super admin only)
	chatAccess := r.Group("/api/v1/chat-access", middleware.AuthRequired())
	{
		chatAccess.POST("/codes", middleware.RateLimitByIP(30, time.Minute), controllers.CreateStaffChatLinkCode)
		chatAccess.GET("/links", controllers.ListStaffChatLinks)
		chatAccess.DELETE("/links/:id", controllers.DeleteStaffChatLink)
	}

	customerPortalAdmin := r.Group("/api/v1/customer-portal")
	customerPortalAdmin.Use(middleware.AuthRequired(), middleware.SensitiveRoute())
	{
		customerPortalAdmin.GET("/settings", controllers.GetCustomerPortalSettings)
		customerPortalAdmin.PUT("/settings", controllers.UpdateCustomerPortalSettings)
		customerPortalAdmin.GET("/access", controllers.ListCustomerPortalAccess)
		customerPortalAdmin.PUT("/access/:party_id", controllers.UpsertCustomerPortalAccess)
		customerPortalAdmin.GET("/tickets", controllers.AdminListSupportTickets)
		customerPortalAdmin.PUT("/tickets/:id", controllers.AdminUpdateSupportTicket)
	}

	// Buyer mobile app (TruERP Shop): which stores it offers. Configured by
	// super admins; the app reads the public config at launch.
	shopApp := r.Group("/api/v1/shop-app")
	{
		shopApp.GET("/config", middleware.RateLimitByIP(120, time.Minute), controllers.GetPublicShopAppConfig)
		shopApp.GET("/settings", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.GetShopAppSettings)
		shopApp.PUT("/settings", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.UpdateShopAppSettings)
		// App versions: the app checks /version in the background.
		shopApp.GET("/version", middleware.RateLimitByIP(120, time.Minute), controllers.GetPublicShopAppVersion)
		shopApp.GET("/versions", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.GetShopAppVersions)
		shopApp.POST("/versions", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.CreateShopAppVersion)
		shopApp.PUT("/versions/:id", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.UpdateShopAppVersion)
		shopApp.DELETE("/versions/:id", middleware.AuthRequired(), middleware.SuperAdminRequired(), controllers.DeleteShopAppVersion)
	}

	// Public Downloads page (mobile and desktop apps): anyone can read it,
	// super admins manage what it offers.
	r.GET("/api/v1/downloads", middleware.RateLimitByIP(120, time.Minute), controllers.GetPublicAppDownloads)
	// In-app update check for the TruERP mobile app (public: works signed out).
	r.GET("/api/v1/app-update", middleware.RateLimitByIP(120, time.Minute), controllers.GetPublicAppUpdate)
	adminDownloads := r.Group("/api/v1/admin/downloads")
	adminDownloads.Use(middleware.AuthRequired(), middleware.SuperAdminRequired())
	{
		adminDownloads.GET("", controllers.AdminGetAppDownloads)
		adminDownloads.PUT("/settings", controllers.AdminUpdateAppDownloadSettings)
		adminDownloads.PUT("/update-check", controllers.AdminUpdateAppUpdateSettings)
		adminDownloads.POST("/update-check/test", controllers.AdminTestAppUpdate)
		adminDownloads.POST("/releases", controllers.AdminCreateAppRelease)
		adminDownloads.PUT("/releases/:id", controllers.AdminUpdateAppRelease)
		adminDownloads.DELETE("/releases/:id", controllers.AdminDeleteAppRelease)
	}

	// B2B shop — store-side management of the storefront, catalogue and orders.
	// Scoped to the active store like every other operational route.
	b2bShop := r.Group("/api/v1/b2b-shop")
	b2bShop.Use(middleware.AuthRequired())
	{
		b2bShop.GET("/settings", controllers.GetB2BShopSettings)
		b2bShop.PUT("/settings", controllers.UpdateB2BShopSettings)
		b2bShop.GET("/catalog", controllers.ListB2BCatalog)
		b2bShop.POST("/catalog/bulk", controllers.BulkUpdateB2BCatalog)
		b2bShop.PUT("/catalog/:product_id", controllers.UpsertB2BCatalogItem)
		b2bShop.GET("/catalog/:product_id/images", controllers.GetB2BCatalogImages)
		b2bShop.PUT("/catalog/:product_id/image", controllers.SetB2BCatalogMainImage)
		b2bShop.GET("/orders", controllers.ListB2BOrders)
		b2bShop.GET("/orders/pending-items", controllers.ListB2BPendingItems)
		b2bShop.GET("/orders/export", controllers.ExportB2BOrders)
		b2bShop.GET("/orders/:id", controllers.GetB2BOrder)
		b2bShop.PUT("/orders/:id", controllers.UpdateB2BOrder)
		b2bShop.PATCH("/orders/:id/status", controllers.UpdateB2BOrderStatus)
		b2bShop.POST("/orders/:id/estimate", controllers.CreateB2BOrderEstimate)
		b2bShop.DELETE("/orders/:id", controllers.DeleteB2BOrder)
	}

	// B2B shop — public storefront (no auth). Rate limited per IP; order
	// placement and buyer lookup get tighter budgets than browsing.
	shopPublic := r.Group("/api/v1/shop/:slug")
	shopPublic.Use(middleware.RateLimitByIP(240, time.Minute))
	{
		shopPublic.GET("", controllers.GetPublicB2BShop)
		shopPublic.GET("/products", controllers.ListPublicB2BProducts)
		shopPublic.GET("/products/:id", controllers.GetPublicB2BProduct)
		shopPublic.GET("/buyers", middleware.RateLimitByIP(30, time.Minute), controllers.SearchPublicB2BBuyers)
		shopPublic.POST("/orders", middleware.RateLimitByIP(10, 10*time.Minute), controllers.PlacePublicB2BOrder)
		shopPublic.GET("/orders/:number", middleware.RateLimitByIP(20, time.Minute), controllers.TrackPublicB2BOrder)
	}

	// Signed, expiring public invoice PDF link (WhatsApp document attachment)
	r.GET("/api/v1/public/invoice-pdf/:token", controllers.PublicInvoicePDF)
	// Signed, expiring public party statement PDF link (WhatsApp document attachment)
	r.GET("/api/v1/public/party-statement-pdf/:token", middleware.RateLimitByIP(60, time.Minute), controllers.PublicPartyStatementPDF)
	// Inbound WhatsApp webhook per store (Meta / Fast2SMS / Twilio): STOP and
	// START replies opt a number out of / back into marketing campaigns.
	// Every request is recorded for the Developer Settings webhook monitor.
	r.GET("/api/v1/public/whatsapp-webhook/:token", middleware.RateLimitByIP(60, time.Minute), controllers.WebhookLogger("whatsapp"), controllers.WhatsAppWebhookVerify)
	r.POST("/api/v1/public/whatsapp-webhook/:token", middleware.RateLimitByIP(1200, time.Minute), controllers.WebhookLogger("whatsapp"), controllers.WhatsAppWebhookReceive)

	// Customer portal — public & customer session
	portalPublic := r.Group("/api/v1/portal")
	{
		portalPublic.GET("/public/:slug", controllers.GetPortalPublicInfo)
		portalPublic.POST("/login", controllers.PortalLogin)
	}

	portal := r.Group("/api/v1/portal")
	portal.Use(middleware.PortalAuthRequired())
	{
		portal.GET("/me", controllers.PortalGetProfile)
		portal.GET("/invoices", controllers.PortalListInvoices)
		portal.GET("/invoices/:id/pdf", controllers.PortalInvoicePDF)
		portal.GET("/invoices/:id", controllers.PortalGetInvoice)
		portal.GET("/payments", controllers.PortalListPayments)
		portal.GET("/loyalty", controllers.PortalGetLoyalty)
		portal.GET("/statements", controllers.PortalListStatements)
		portal.GET("/statements/:id/pdf", controllers.PortalStatementPDF)
		portal.GET("/tickets", controllers.PortalListTickets)
		portal.POST("/tickets", controllers.PortalCreateTicket)
		portal.GET("/marketing-preference", controllers.PortalGetMarketingPreference)
		portal.PUT("/marketing-preference", controllers.PortalSetMarketingPreference)
	}

	// Migration routes (myBillBook and other source imports) — super admin only
	migration := r.Group("/api/v1/migration")
	migration.Use(middleware.AuthRequired(), middleware.SuperAdminRequired())
	{
		migration.POST("/mybillbook", controllers.MigrateMyBillBookZIP)

		// Per-entity CSV importers (generic, header-first CSV).
		migration.POST("/categories/import/csv", controllers.ImportCategoriesCSV)
		migration.POST("/expense-categories/import/csv", controllers.ImportExpenseCategoriesCSV)
		migration.POST("/inventory/import/csv", controllers.ImportInventoryCSV)
		migration.POST("/bank-accounts/import/csv", controllers.ImportBankAccountsCSV)
		migration.POST("/cash-transactions/import/csv", controllers.ImportCashTransactionsCSV)
		migration.POST("/users/import/csv", controllers.ImportUsersCSV)
		migration.POST("/staff/import/csv", controllers.ImportStaffCSV)
		migration.POST("/stock-summary/import/csv", controllers.ImportStockSummaryCSV)
		migration.POST("/batched-items/import/csv", controllers.ImportBatchedItemsCSV)
		migration.POST("/purchase-payments/import/csv", controllers.ImportPurchasePaymentStatusCSV)
		migration.POST("/purchase-items/import/csv", controllers.ImportPurchaseItemsCSV)
		migration.POST("/sales-items/import/csv", controllers.ImportSalesItemsCSV)
		migration.POST("/sales-links/import/csv", controllers.ImportSalesInvoiceLinksCSV)
		migration.POST("/sales/import/csv", controllers.ImportSalesCSV)
		migration.POST("/purchase-returns/import/csv", controllers.ImportPurchaseReturnsCSV)
		migration.POST("/sales-returns/import/csv", controllers.ImportSalesReturnsCSV)
		migration.POST("/cash-bank-statement/import/csv", controllers.ImportCashBankStatementCSV)
		migration.POST("/daybook/import/csv", controllers.ImportDaybookCSV)

		// Asynchronous migration jobs — enqueue, poll, list. These accept
		// any of the per-entity CSV importers above (and the myBillBook ZIP)
		// via the "kind" form field and report per-row progress.
		migration.POST("/jobs", controllers.EnqueueMigrationJobHandler)
		migration.GET("/jobs/:id", controllers.GetMigrationJobHandler)
		migration.GET("/jobs", controllers.ListMigrationJobsHandler)
	}
}
