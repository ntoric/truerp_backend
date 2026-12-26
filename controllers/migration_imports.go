package controllers

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"truerp/models"
	"truerp/pii"
	"truerp/services"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// -----------------------------------------------------------------------------
// Generic CSV importers for the Data Migration tab.
//
// These importers accept a plain CSV (header row first, no myBillBook preamble)
// and create rows one-per-line. They are idempotent: duplicates are skipped by
// name / email / number so re-running with the same file is safe.
//
// All handlers read the "file" multipart field and return:
//   { "imported": <int>, "errors": [string, ...] }
// -----------------------------------------------------------------------------

// readPlainCSV reads an uploaded CSV file and returns (header, rows). The first
// non-empty line is treated as the header. BOM and CRLF are normalized.
func readPlainCSV(content []byte) (header []string, rows [][]string, err error) {
	content = stripBOM(content)
	content = normalizeCRLF(content)
	reader := csv.NewReader(strings.NewReader(string(content)))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	all, rerr := reader.ReadAll()
	if rerr != nil {
		return nil, nil, fmt.Errorf("failed to parse CSV: %w", rerr)
	}
	if len(all) == 0 {
		return nil, nil, errors.New("CSV file is empty")
	}
	header = all[0]
	for _, row := range all[1:] {
		if len(row) == 0 || strings.TrimSpace(strings.Join(row, "")) == "" {
			continue
		}
		rows = append(rows, row)
	}
	return header, rows, nil
}

func stripBOM(content []byte) []byte {
	if len(content) >= 3 && content[0] == 0xEF && content[1] == 0xBB && content[2] == 0xBF {
		return content[3:]
	}
	return content
}

func normalizeCRLF(content []byte) []byte {
	return []byte(strings.ReplaceAll(string(content), "\r\n", "\n"))
}

// csvVal looks up a column by header name (case-insensitive, trimmed).
func csvVal(record, headers []string, key string) string {
	for i, h := range headers {
		if strings.EqualFold(strings.TrimSpace(h), key) && i < len(record) {
			return strings.TrimSpace(record[i])
		}
	}
	return ""
}

func csvFirst(record, headers []string, keys ...string) string {
	for _, k := range keys {
		if v := csvVal(record, headers, k); v != "" {
			return v
		}
	}
	return ""
}

// csvHeaderHas reports whether the header row contains any of the given
// column names (case-insensitive, trimmed).
func csvHeaderHas(headers []string, keys ...string) bool {
	for _, h := range headers {
		for _, k := range keys {
			if strings.EqualFold(strings.TrimSpace(h), k) {
				return true
			}
		}
	}
	return false
}

// importFile reads the "file" multipart field and returns its full content.
func importFile(c *gin.Context) ([]byte, error) {
	file, err := c.FormFile("file")
	if err != nil {
		return nil, errors.New("no file uploaded")
	}
	src, err := file.Open()
	if err != nil {
		return nil, errors.New("failed to open uploaded file")
	}
	defer src.Close()
	content, err := io.ReadAll(src)
	if err != nil {
		return nil, errors.New("failed to read uploaded file")
	}
	return content, nil
}

// -----------------------------------------------------------------------------
// Product categories  —  POST /api/v1/migration/categories/import/csv
//
// Header: Name, Description, Parent Category, Is Active
// "Parent Category" is matched by name (case-insensitive) within this user's
// top-level categories and makes the row a sub-category; leave blank for a
// top-level category.
// -----------------------------------------------------------------------------

func ImportCategoriesCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	result, errs, perr := importCategoriesRows(userID, content, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importCategoriesRows(userID uuid.UUID, content []byte, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	header, rows, err := readPlainCSV(content)
	if err != nil {
		return nil, nil, err
	}

	imported := 0
	var errs []string

	// Top-level rows go first so that a sub-category may be listed before its
	// parent.
	order := make([]int, 0, len(rows))
	var children []int
	for i, row := range rows {
		if strings.TrimSpace(csvFirst(row, header, "Parent Category", "Parent")) == "" {
			order = append(order, i)
		} else {
			children = append(children, i)
		}
	}
	order = append(order, children...)

	for done, i := range order {
		row := rows[i]
		if progress != nil {
			progress(done+1, len(rows), imported)
		}
		rowNum := i + 1
		name := strings.TrimSpace(csvVal(row, header, "Name"))
		if name == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Name is required", rowNum))
			continue
		}

		isActive := csvFirst(row, header, "Is Active", "IsActive")
		cat := models.Category{
			ID:          uuid.New(),
			UserID:      userID,
			Name:        name,
			Description: csvVal(row, header, "Description"),
			IsActive:    isActive == "" || parseBool(isActive),
		}

		if parentName := strings.TrimSpace(csvFirst(row, header, "Parent Category", "Parent")); parentName != "" {
			parent, err := findTopLevelCategory(utils.DB, userID, parentName)
			if err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, name, err))
				continue
			}
			if parent == nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): parent category %q not found", rowNum, name, parentName))
				continue
			}
			cat.ParentID = &parent.ID
			existing, err := subCategoriesNamed(utils.DB, userID, parentName, name)
			if err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, name, err))
				continue
			}
			if len(existing) > 0 {
				continue
			}
		} else {
			var existing int64
			if err := utils.DB.Model(&models.Category{}).Where("user_id = ? AND name = ?", userID, name).
				Where(topLevelCategorySQL, userID).Count(&existing).Error; err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, name, err))
				continue
			}
			if existing > 0 {
				continue
			}
		}

		if err := utils.DB.Create(&cat).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, name, err))
			continue
		}
		imported++
	}

	return map[string]interface{}{"imported": imported}, errs, nil
}

// -----------------------------------------------------------------------------
// Expense categories  —  POST /api/v1/migration/expense-categories/import/csv
//
// Header: Name, Description, Is Active
// -----------------------------------------------------------------------------

func ImportExpenseCategoriesCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	result, errs, perr := importExpenseCategoriesRows(userID, content, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importExpenseCategoriesRows(userID uuid.UUID, content []byte, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	header, rows, err := readPlainCSV(content)
	if err != nil {
		return nil, nil, err
	}

	imported := 0
	var errs []string
	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		name := strings.TrimSpace(csvVal(row, header, "Name"))
		if name == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Name is required", rowNum))
			continue
		}

		var existing models.ExpenseCategory
		if err := utils.DB.Where("user_id = ? AND name = ?", userID, name).First(&existing).Error; err == nil {
			continue
		}

		isActive := csvFirst(row, header, "Is Active", "IsActive")
		active := isActive == "" || parseBool(isActive)

		cat := models.ExpenseCategory{
			ID:          uuid.New(),
			UserID:      userID,
			Name:        name,
			Description: csvVal(row, header, "Description"),
			IsActive:    active,
		}
		if err := utils.DB.Create(&cat).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, name, err))
			continue
		}
		// Best-effort accounting setup (matches CreateExpenseCategory handler).
		_, _ = utils.EnsureExpenseCategoryAccount(utils.DB, userID, cat.Name)
		imported++
	}

	return map[string]interface{}{"imported": imported}, errs, nil
}

// -----------------------------------------------------------------------------
// Inventory (opening stock)  —  POST /api/v1/migration/inventory/import/csv
//
// Header: Product Name, Product Code (SKU/Item Code), Warehouse, Quantity,
//         Cost Price, Batch No, Mfg Date, Exp Date
//
// Creates an "opening" StockEntry and upserts the InventoryStock row for the
// product + warehouse. Products and warehouses are matched by name/code; the
// default warehouse is used when "Warehouse" is blank.
// -----------------------------------------------------------------------------

func ImportInventoryCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	result, errs, perr := importInventoryRows(userID, content, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importInventoryRows(userID uuid.UUID, content []byte, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	header, rows, err := readPlainCSV(content)
	if err != nil {
		return nil, nil, err
	}

	defaultWH := resolveDefaultWarehouseID(userID)

	imported := 0
	var errs []string
	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		productName := strings.TrimSpace(csvFirst(row, header, "Product Name", "Name"))
		productCode := strings.TrimSpace(csvFirst(row, header, "Product Code", "SKU", "Item Code", "ItemCode"))
		if productName == "" && productCode == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Product Name or Product Code is required", rowNum))
			continue
		}

		// Resolve product by name, then by code.
		var product models.Product
		perr := utils.DB.Where("user_id = ? AND name = ?", userID, productName).First(&product).Error
		if perr != nil && productCode != "" {
			perr = utils.DB.Where("user_id = ? AND (sku = ? OR item_code = ?)", userID, productCode, productCode).First(&product).Error
		}
		if perr != nil {
			errs = append(errs, fmt.Sprintf("Row %d: product not found (%s / %s)", rowNum, productName, productCode))
			continue
		}

		// Resolve warehouse.
		whName := strings.TrimSpace(csvVal(row, header, "Warehouse"))
		whID := defaultWH
		if whName != "" {
			var wh models.Warehouse
			if err := utils.DB.Where("user_id = ? AND name = ?", userID, whName).First(&wh).Error; err == nil {
				whID = wh.ID
			} else if err := utils.DB.Where("user_id = ? AND code = ?", userID, whName).First(&wh).Error; err == nil {
				whID = wh.ID
			}
		}
		if whID == uuid.Nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): no warehouse available", rowNum, product.Name))
			continue
		}

		qty := parseFloat(csvFirst(row, header, "Quantity", "Qty"))
		if qty == 0 {
			errs = append(errs, fmt.Sprintf("Row %d (%s): quantity is required", rowNum, product.Name))
			continue
		}
		cost := parseFloat(csvFirst(row, header, "Cost Price", "Cost"))
		batchNo := strings.TrimSpace(csvFirst(row, header, "Batch No", "Batch"))

		var mfgDate, expDate *time.Time
		if v := csvFirst(row, header, "Mfg Date", "MfgDate"); v != "" {
			if t, e := parseImportDate(v); e == nil {
				mfgDate = &t
			}
		}
		if v := csvFirst(row, header, "Exp Date", "ExpDate"); v != "" {
			if t, e := parseImportDate(v); e == nil {
				expDate = &t
			}
		}

		tx := utils.DB.Begin()

		// Upsert inventory stock row.
		var stock models.InventoryStock
		if err := tx.Where("user_id = ? AND product_id = ? AND outlet_id = ? AND batch_no = ?",
			userID, product.ID, whID, batchNo).First(&stock).Error; err == nil {
			stock.Quantity += qty
			stock.InitialQuantity += qty
			stock.AvailableQty += qty
			if cost > 0 && stock.AverageCost == 0 {
				stock.AverageCost = cost
			}
			if err := tx.Save(&stock).Error; err != nil {
				tx.Rollback()
				errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, product.Name, err))
				continue
			}
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			stock = models.InventoryStock{
				ID:              uuid.New(),
				UserID:          userID,
				ProductID:       product.ID,
				OutletID:        whID,
				BatchNo:         batchNo,
				MfgDate:         mfgDate,
				ExpDate:         expDate,
				Quantity:        qty,
				InitialQuantity: qty,
				AvailableQty:    qty,
				AverageCost:     cost,
				LastUpdated:     time.Now(),
			}
			if err := tx.Create(&stock).Error; err != nil {
				tx.Rollback()
				errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, product.Name, err))
				continue
			}
		} else {
			tx.Rollback()
			errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, product.Name, err))
			continue
		}

		entry := models.StockEntry{
			ID:             uuid.New(),
			UserID:         userID,
			ProductID:      &product.ID,
			ItemName:       product.Name,
			OutletID:       whID,
			EntryType:      "opening",
			Quantity:       qty,
			BalanceQty:     stock.Quantity,
			CostPrice:      cost,
			BatchNo:        batchNo,
			ItemCode:       product.ItemCode,
			MfgDate:        mfgDate,
			ExpDate:        expDate,
			ApprovalStatus: "approved",
			EntryDate:      time.Now(),
		}
		if err := tx.Create(&entry).Error; err != nil {
			tx.Rollback()
			errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, product.Name, err))
			continue
		}

		if err := tx.Commit().Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, product.Name, err))
			continue
		}
		imported++
	}

	return map[string]interface{}{"imported": imported}, errs, nil
}

// -----------------------------------------------------------------------------
// Cash & Bank — bank accounts  —  POST /api/v1/migration/bank-accounts/import/csv
//
// Header: Account Name, Account Number, Bank Name, IFSC Code, Account Type,
//         Opening Balance, Notes
// The first account created for the user is marked primary (matches the
// CreateBankAccount handler behavior).
// -----------------------------------------------------------------------------

func ImportBankAccountsCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	options := map[string]string{
		"default_account_type": strings.TrimSpace(c.PostForm("default_account_type")),
	}
	result, errs, perr := importBankAccountsRows(userID, content, options, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importBankAccountsRows(userID uuid.UUID, content []byte, options map[string]string, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	header, rows, err := readPlainCSV(content)
	if err != nil {
		return nil, nil, err
	}

	// Optional default account type applied when the CSV cell is blank.
	defaultAccountType := options["default_account_type"]

	imported := 0
	var errs []string
	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		accountName := strings.TrimSpace(csvFirst(row, header, "Account Name", "AccountName"))
		accountNumber := strings.TrimSpace(csvFirst(row, header, "Account Number", "AccountNumber"))
		bankName := strings.TrimSpace(csvFirst(row, header, "Bank Name", "BankName"))
		if accountName == "" || accountNumber == "" || bankName == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Account Name, Account Number and Bank Name are required", rowNum))
			continue
		}

		// Skip duplicates by account number.
		var existing models.BankAccount
		if err := utils.DB.Where("user_id = ? AND account_number = ?", userID, accountNumber).First(&existing).Error; err == nil {
			continue
		}

		accountType := strings.TrimSpace(csvFirst(row, header, "Account Type", "AccountType"))
		if accountType == "" {
			if defaultAccountType != "" {
				accountType = defaultAccountType
			} else {
				accountType = "savings"
			}
		}
		opening := parseFloat(csvFirst(row, header, "Opening Balance", "OpeningBalance"))

		account := models.BankAccount{
			ID:             uuid.New(),
			UserID:         userID,
			AccountName:    accountName,
			AccountNumber:  accountNumber,
			BankName:       bankName,
			IFSCCode:       strings.TrimSpace(csvFirst(row, header, "IFSC Code", "IFSC")),
			AccountType:    accountType,
			OpeningBalance: opening,
			Balance:        opening,
			IsActive:       true,
			Notes:          csvVal(row, header, "Notes"),
		}

		if err := utils.DB.Create(&account).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, accountName, err))
			continue
		}

		// First account becomes primary.
		var count int64
		utils.DB.Model(&models.BankAccount{}).Where("user_id = ?", userID).Count(&count)
		if count == 1 {
			utils.DB.Model(&account).Update("is_primary", true)
		}
		imported++
	}

	return map[string]interface{}{"imported": imported}, errs, nil
}

// -----------------------------------------------------------------------------
// Cash & Bank — cash transactions  —  POST /api/v1/migration/cash-transactions/import/csv
//
// Header: Date, Type, Account Name, Amount, Description, Reference
// Type: add | reduce  (add = money in, reduce = money out)
// "Account Name" is matched to a BankAccount by name; leave blank for cash in
// hand (no account linkage).
// -----------------------------------------------------------------------------

func ImportCashTransactionsCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	result, errs, perr := importCashTransactionsRows(userID, content, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importCashTransactionsRows(userID uuid.UUID, content []byte, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	header, rows, err := readPlainCSV(content)
	if err != nil {
		return nil, nil, err
	}

	imported := 0
	var errs []string
	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		dateStr := strings.TrimSpace(csvVal(row, header, "Date"))
		date, derr := parseImportDate(dateStr)
		if derr != nil {
			errs = append(errs, fmt.Sprintf("Row %d: invalid date %q", rowNum, dateStr))
			continue
		}

		typ := strings.ToLower(strings.TrimSpace(csvFirst(row, header, "Type", "Transaction Type")))
		if typ != "add" && typ != "reduce" {
			errs = append(errs, fmt.Sprintf("Row %d: Type must be 'add' or 'reduce'", rowNum))
			continue
		}

		amount := parseFloat(csvVal(row, header, "Amount"))
		if amount <= 0 {
			errs = append(errs, fmt.Sprintf("Row %d: Amount must be greater than 0", rowNum))
			continue
		}

		var accountID *uuid.UUID
		accountName := strings.TrimSpace(csvFirst(row, header, "Account Name", "AccountName"))
		if accountName != "" {
			var account models.BankAccount
			if err := utils.DB.Where("user_id = ? AND account_name = ?", userID, accountName).First(&account).Error; err == nil {
				accountID = &account.ID
				// Update balance.
				if typ == "add" {
					account.Balance += amount
				} else {
					account.Balance -= amount
				}
				utils.DB.Save(&account)
			}
		}

		txn := models.CashTransaction{
			ID:              uuid.New(),
			UserID:          userID,
			AccountID:       accountID,
			TransactionType: typ,
			Amount:          amount,
			Date:            date,
			Description:     csvVal(row, header, "Description"),
			Reference:       csvVal(row, header, "Reference"),
		}
		if err := utils.DB.Create(&txn).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d: %v", rowNum, err))
			continue
		}
		imported++
	}

	return map[string]interface{}{"imported": imported}, errs, nil
}

// -----------------------------------------------------------------------------
// Users (business users)  —  POST /api/v1/migration/users/import/csv
//
// Header: Name, Email, Password, Phone, Role
// Role: admin | staff (super admins can also create owner). Passwords are
// hashed with bcrypt. Duplicates by email are skipped.
// -----------------------------------------------------------------------------

func ImportUsersCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	options := map[string]string{
		"default_role": strings.TrimSpace(strings.ToLower(c.PostForm("default_role"))),
	}
	result, errs, perr := importUsersRows(userID, content, options, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importUsersRows(userID uuid.UUID, content []byte, options map[string]string, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	header, rows, err := readPlainCSV(content)
	if err != nil {
		return nil, nil, err
	}

	// The new users are attached to the same store as the importing user.
	var storeID *uuid.UUID
	var actor models.User
	if err := utils.DB.First(&actor, "id = ?", userID).Error; err == nil && actor.StoreID != nil {
		storeID = actor.StoreID
	}

	// Optional default role applied when the CSV cell is blank.
	defaultRole := options["default_role"]

	imported := 0
	var errs []string
	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		name := strings.TrimSpace(csvVal(row, header, "Name"))
		email := strings.TrimSpace(strings.ToLower(csvVal(row, header, "Email")))
		password := strings.TrimSpace(csvVal(row, header, "Password"))
		if name == "" || email == "" || password == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Name, Email and Password are required", rowNum))
			continue
		}

		// Skip duplicates by email.
		var existing models.User
		if err := utils.DB.Where("email = ?", email).First(&existing).Error; err == nil {
			continue
		}

		role := strings.TrimSpace(strings.ToLower(csvVal(row, header, "Role")))
		if role == "" {
			if defaultRole != "" {
				role = defaultRole
			} else {
				role = "staff"
			}
		}

		hashed, herr := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if herr != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): failed to hash password", rowNum, email))
			continue
		}

		user := models.User{
			ID:       uuid.New(),
			Name:     name,
			Email:    email,
			Password: string(hashed),
			Phone:    csvVal(row, header, "Phone"),
			Role:     role,
			StoreID:  storeID,
			IsActive: true,
		}
		if err := utils.DB.Create(&user).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, email, err))
			continue
		}
		imported++
	}

	return map[string]interface{}{"imported": imported}, errs, nil
}

// -----------------------------------------------------------------------------
// HR & Payroll — staff  —  POST /api/v1/migration/staff/import/csv
//
// Header: Name, Phone, Email, Designation, Department, Joining Date, Salary,
//         Salary Type, Bank Name, Account Number, IFSC Code, Aadhar Number,
//         PAN Number, Notes
// Duplicates are skipped by name + phone.
// -----------------------------------------------------------------------------

func ImportStaffCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	options := map[string]string{
		"default_salary_type": strings.TrimSpace(c.PostForm("default_salary_type")),
	}
	result, errs, perr := importStaffRows(userID, content, options, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importStaffRows(userID uuid.UUID, content []byte, options map[string]string, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	header, rows, err := readPlainCSV(content)
	if err != nil {
		return nil, nil, err
	}

	// Optional default salary type applied when the CSV cell is blank.
	defaultSalaryType := options["default_salary_type"]

	imported := 0
	var errs []string
	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		name := strings.TrimSpace(csvVal(row, header, "Name"))
		if name == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Name is required", rowNum))
			continue
		}
		phone := strings.TrimSpace(csvVal(row, header, "Phone"))

		// Skip duplicates by name + phone (phone may be empty).
		if phone != "" {
			var existing models.Staff
			if err := utils.DB.Where("user_id = ? AND name = ? AND phone = ?", userID, name, phone).First(&existing).Error; err == nil {
				continue
			}
		} else {
			var existing models.Staff
			if err := utils.DB.Where("user_id = ? AND name = ? AND (phone = '' OR phone IS NULL)", userID, name).First(&existing).Error; err == nil {
				continue
			}
		}

		salaryType := strings.TrimSpace(csvFirst(row, header, "Salary Type", "SalaryType"))
		if salaryType == "" {
			if defaultSalaryType != "" {
				salaryType = defaultSalaryType
			} else {
				salaryType = "monthly"
			}
		}

		var joiningDate *time.Time
		if v := csvFirst(row, header, "Joining Date", "JoiningDate"); v != "" {
			if t, e := parseImportDate(v); e == nil {
				joiningDate = &t
			}
		}

		staff := models.Staff{
			ID:            uuid.New(),
			UserID:        userID,
			Name:          name,
			Phone:         phone,
			Email:         strings.TrimSpace(csvVal(row, header, "Email")),
			Address:       csvVal(row, header, "Address"),
			Designation:   csvVal(row, header, "Designation"),
			Department:    csvVal(row, header, "Department"),
			JoiningDate:   joiningDate,
			Salary:        parseFloat(csvVal(row, header, "Salary")),
			SalaryType:    salaryType,
			BankName:      csvFirst(row, header, "Bank Name", "BankName"),
			AccountNumber: pii.String(csvFirst(row, header, "Account Number", "AccountNumber")),
			IFSCCode:      pii.String(csvFirst(row, header, "IFSC Code", "IFSC")),
			AadharNumber:  pii.String(csvFirst(row, header, "Aadhar Number", "AadharNumber")),
			PANNumber:     pii.String(csvFirst(row, header, "PAN Number", "PANNumber")),
			IsActive:      true,
			Notes:         csvVal(row, header, "Notes"),
		}
		if err := utils.DB.Create(&staff).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): %v", rowNum, name, err))
			continue
		}
		imported++
	}

	return map[string]interface{}{"imported": imported}, errs, nil
}

// -----------------------------------------------------------------------------
// Stock Summary Report  —  POST /api/v1/migration/stock-summary/import/csv
//
// Parses a myBillBook-style "Stock Summary Report" CSV (with a preamble before
// the header row) and:
//
//  1. Creates product categories from the "Item Category Name" column (skips
//     duplicates by name).
//  2. Creates products from the "Name" column. A row reuses an existing
//     product only when ALL of these match: name, item code, purchase price,
//     selling price and category name — otherwise a new product is created.
//     PLU is auto-assigned ascending from 1; SKU is generated from the name.
//     MRP and unit are populated from the first row seen for each product.
//  3. Creates/updates InventoryStock rows per batch. Each unique (product,
//     batch_no) pair becomes one stock row in the default warehouse. Rows
//     that resolve to the same product and batch are duplicates and update
//     the existing row. Stock quantity is set from the "Stock Quantity"
//     column (which includes the unit, e.g. "33.0 PCS").
//
// Returns:
//   {
//     "imported": <int>,            // rows processed
//     "categories_created": <int>,
//     "products_created": <int>,
//     "stock_updated": <int>,
//     "errors": [string, ...]
//   }
// -----------------------------------------------------------------------------

func ImportStockSummaryCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	options := map[string]string{
		"default_category": strings.TrimSpace(c.PostForm("default_category")),
	}
	result, errs, perr := importStockSummaryRows(userID, content, options, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"imported":           result["imported"],
		"categories_created": result["categories_created"],
		"products_created":   result["products_created"],
		"stock_updated":      result["stock_updated"],
		"errors":             errs,
	})
}

func importStockSummaryRows(userID uuid.UUID, content []byte, options map[string]string, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	// The stock summary report has a preamble (company name, phone, report
	// title, date, total stock value) before the CSV header. We need to find
	// the header row (the one starting with "Name").
	header, rows, err := parseStockSummaryCSV(content)
	if err != nil {
		return nil, nil, err
	}

	defaultWH := resolveDefaultWarehouseID(userID)

	// Optional default category applied when the CSV cell is blank.
	defaultCategory := options["default_category"]

	categoriesCreated := 0
	productsCreated := 0
	stockUpdated := 0
	imported := 0
	var errs []string

	// Caches to avoid repeated DB lookups within this import.
	categoryCache := map[string]uuid.UUID{}      // lower(name) -> ID
	productCache := map[string]*models.Product{} // lower(name) -> product

	// Resolve the default category up front so it can be reused for every
	// row that has no category in the CSV.
	if defaultCategory != "" {
		var cat models.Category
		if err := utils.DB.Where("user_id = ? AND name = ?", userID, defaultCategory).First(&cat).Error; err == nil {
			categoryCache[strings.ToLower(defaultCategory)] = cat.ID
		} else {
			newCat := models.Category{
				ID:       uuid.New(),
				UserID:   userID,
				Name:     defaultCategory,
				IsActive: true,
			}
			if err := utils.DB.Create(&newCat).Error; err != nil {
				errs = append(errs, fmt.Sprintf("failed to create default category %q: %v", defaultCategory, err))
			} else {
				categoryCache[strings.ToLower(defaultCategory)] = newCat.ID
				categoriesCreated++
			}
		}
	}

	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		name := strings.TrimSpace(csvFirst(row, header, "Name", "Product Name", "Item Name"))
		if name == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Name is required", rowNum))
			continue
		}

		// --- 1. Resolve / create category ---
		categoryName := strings.TrimSpace(csvFirst(row, header, "Item Category Name", "Category Name", "Category"))
		if categoryName == "" {
			categoryName = defaultCategory
		}
		if categoryName != "" {
			if _, ok := categoryCache[strings.ToLower(categoryName)]; !ok {
				var cat models.Category
				if err := utils.DB.Where("user_id = ? AND name = ?", userID, categoryName).First(&cat).Error; err == nil {
					categoryCache[strings.ToLower(categoryName)] = cat.ID
				} else {
					newCat := models.Category{
						ID:       uuid.New(),
						UserID:   userID,
						Name:     categoryName,
						IsActive: true,
					}
					if err := utils.DB.Create(&newCat).Error; err != nil {
						errs = append(errs, fmt.Sprintf("Row %d: failed to create category %q: %v", rowNum, categoryName, err))
					} else {
						categoryCache[strings.ToLower(categoryName)] = newCat.ID
						categoriesCreated++
					}
				}
			}
		}

		// --- 2. Resolve / create product ---
		// Read the batch number early so we can enable batching on the product.
		batchNo := strings.TrimSpace(csvFirst(row, header, "Batch No.", "Batch No", "Batch"))
		hasBatch := batchNo != ""

		// A product is a duplicate only when name, item code, purchase price,
		// selling price and category name all match — otherwise it is treated
		// as a unique product.
		itemCode := strings.TrimSpace(csvFirst(row, header, "Item Code", "ItemCode"))
		purchasePrice := parseFloat(csvFirst(row, header, "Purchase Price", "PurchasePrice"))
		sellingPrice := parseFloat(csvFirst(row, header, "Selling Price", "Sale Price", "SalePrice"))
		productKey := strings.Join([]string{
			strings.ToLower(name),
			itemCode,
			strconv.FormatFloat(purchasePrice, 'g', -1, 64),
			strconv.FormatFloat(sellingPrice, 'g', -1, 64),
			strings.ToLower(categoryName),
		}, "\x00")

		product, ok := productCache[productKey]
		if !ok {
			var existing models.Product
			if err := utils.DB.Where(
				"user_id = ? AND name = ? AND item_code = ? AND purchase_price = ? AND sale_price = ? AND category = ?",
				userID, name, itemCode, purchasePrice, sellingPrice, categoryName,
			).First(&existing).Error; err == nil {
				product = &existing
				productCache[productKey] = product
			} else {
				// Parse values from the first row we see for this product.
				mrp := parseFloat(csvFirst(row, header, "MRP"))
				if mrp == 0 {
					mrp = sellingPrice
				}
				unit := parseStockUnit(csvFirst(row, header, "Stock Quantity", "StockQuantity"))
				if unit == "" {
					unit = "PCS"
				}

				// Auto-generate PLU and SKU.
				plu, pluErr := utils.NextProductPLU(userID)
				if pluErr != nil {
					errs = append(errs, fmt.Sprintf("Row %d (%s): failed to generate PLU: %v", rowNum, name, pluErr))
					continue
				}
				sku := utils.GenerateUniqueProductSKU(name)

				newProduct := models.Product{
					ID:             uuid.New(),
					UserID:         userID,
					Name:           name,
					SKU:            sku,
					PLU:            plu,
					ItemCode:       itemCode,
					Category:       categoryName,
					PurchasePrice:  purchasePrice,
					SalePrice:      sellingPrice,
					MRP:            mrp,
					Unit:           unit,
					ItemType:       "product",
					EnableBatching: hasBatch,
					IsActive:       true,
				}
				if err := utils.DB.Create(&newProduct).Error; err != nil {
					errs = append(errs, fmt.Sprintf("Row %d (%s): failed to create product: %v", rowNum, name, err))
					continue
				}
				product = &newProduct
				productCache[productKey] = product
				productsCreated++
			}
		}

		// Enable batching on existing products that now have a batch number
		// but were created without it (e.g. from a previous non-batch import).
		if hasBatch && product != nil && !product.EnableBatching {
			product.EnableBatching = true
			if err := utils.DB.Model(product).Update("enable_batching", true).Error; err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): failed to enable batching: %v", rowNum, name, err))
			}
		}

		// Detect the unit from the stock quantity suffix (e.g. "33.0 PCS" →
		// "PCS") and sync it onto the product. This ensures the product's unit
		// matches the actual stock quantity unit from the report, even for
		// products that already existed with a default or different unit.
		detectedUnit := parseStockUnit(csvFirst(row, header, "Stock Quantity", "StockQuantity"))
		if detectedUnit != "" && product != nil && !strings.EqualFold(product.Unit, detectedUnit) {
			product.Unit = detectedUnit
			if err := utils.DB.Model(product).Update("unit", detectedUnit).Error; err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): failed to update unit: %v", rowNum, name, err))
			}
		}

		// --- 3. Update / create stock for this batch ---
		qty := parseStockQty(csvFirst(row, header, "Stock Quantity", "StockQuantity"))
		cost := parseFloat(csvFirst(row, header, "Purchase Price", "PurchasePrice"))

		// Parse optional mfg/exp dates.
		var mfgDate, expDate *time.Time
		if v := csvFirst(row, header, "mfg date", "Mfg Date", "MfgDate"); v != "" {
			if t, e := parseImportDate(v); e == nil {
				mfgDate = &t
			}
		}
		if v := csvFirst(row, header, "exp. date", "Exp Date", "ExpDate"); v != "" {
			if t, e := parseImportDate(v); e == nil {
				expDate = &t
			}
		}

		if defaultWH == uuid.Nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): no warehouse available", rowNum, name))
			continue
		}

		// Upsert inventory stock for this product + batch + warehouse.
		var stock models.InventoryStock
		queryErr := utils.DB.Where(
			"user_id = ? AND product_id = ? AND outlet_id = ? AND batch_no = ?",
			userID, product.ID, defaultWH, batchNo,
		).First(&stock).Error

		if queryErr == nil {
			// Same product + batch + quantity is a true duplicate and simply
			// refreshes the row. A differing quantity would be a distinct
			// entry, but the (product, outlet, batch) unique index allows
			// only one row — flag it and keep the latest quantity.
			if stock.Quantity != qty {
				errs = append(errs, fmt.Sprintf(
					"Row %d (%s): duplicate product+batch %q with different quantity (existing %.2f, new %.2f) — keeping latest",
					rowNum, name, batchNo, stock.Quantity, qty))
			}
			// Update existing stock row.
			stock.Quantity = qty
			stock.AvailableQty = qty - stock.ReservedQty
			if cost > 0 {
				stock.AverageCost = cost
			}
			if mfgDate != nil {
				stock.MfgDate = mfgDate
			}
			if expDate != nil {
				stock.ExpDate = expDate
			}
			stock.LastUpdated = time.Now()
			if err := utils.DB.Save(&stock).Error; err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): failed to update stock: %v", rowNum, name, err))
				continue
			}
		} else {
			// Create new stock row.
			stock = models.InventoryStock{
				ID:              uuid.New(),
				UserID:          userID,
				ProductID:       product.ID,
				OutletID:        defaultWH,
				BatchNo:         batchNo,
				MfgDate:         mfgDate,
				ExpDate:         expDate,
				Quantity:        qty,
				InitialQuantity: qty,
				AvailableQty:    qty,
				AverageCost:     cost,
				LastUpdated:     time.Now(),
			}
			if err := utils.DB.Create(&stock).Error; err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): failed to create stock: %v", rowNum, name, err))
				continue
			}
		}
		stockUpdated++
		imported++
	}

	return map[string]interface{}{
		"imported":           imported,
		"categories_created": categoriesCreated,
		"products_created":   productsCreated,
		"stock_updated":      stockUpdated,
	}, errs, nil
}

// parseStockSummaryCSV finds the header row in a stock summary report CSV
// (skipping the preamble) and returns (header, dataRows).
func parseStockSummaryCSV(content []byte) ([]string, [][]string, error) {
	content = stripBOM(content)
	content = normalizeCRLF(content)

	reader := csv.NewReader(strings.NewReader(string(content)))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	all, err := reader.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse CSV: %w", err)
	}
	if len(all) == 0 {
		return nil, nil, errors.New("CSV file is empty")
	}

	// Find the header row — the first row whose first cell is "Name"
	// (case-insensitive). Everything before it is preamble.
	headerIdx := -1
	for i, row := range all {
		if len(row) > 0 && strings.EqualFold(strings.TrimSpace(row[0]), "Name") {
			headerIdx = i
			break
		}
	}
	if headerIdx == -1 {
		return nil, nil, errors.New("could not find header row (expected first column \"Name\")")
	}

	header := all[headerIdx]
	var rows [][]string
	for _, row := range all[headerIdx+1:] {
		if len(row) == 0 || strings.TrimSpace(strings.Join(row, "")) == "" {
			continue
		}
		rows = append(rows, row)
	}
	return header, rows, nil
}

// parseStockQty extracts the numeric quantity from a "Stock Quantity" cell
// like "33.0 PCS" or "-1.0 BOX". Returns 0 if parsing fails.
func parseStockQty(value string) float64 {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	// Split on the first space to separate number from unit.
	parts := strings.Fields(value)
	if len(parts) == 0 {
		return 0
	}
	return parseFloat(parts[0])
}

// parseStockUnit extracts the unit from a "Stock Quantity" cell like
// "33.0 PCS" or "0.0 BOX". Returns "" if no unit is present.
func parseStockUnit(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	parts := strings.Fields(value)
	if len(parts) < 2 {
		return ""
	}
	return strings.ToUpper(parts[1])
}

// -----------------------------------------------------------------------------
// Item Batched Report  —  POST /api/v1/migration/batched-items/import/csv
//
// Parses a myBillBook-style "Item Batched Report" CSV and reconciles it
// against existing batch stock rows. It is an audit tool: it never creates
// products or stock rows — unmatched items/batches are reported as errors.
//
// Expected header:
//   Item Name,Batch Number,Expiry Date,MFG Date,MRP,Purchase Price,Selling Price,Current Stock
//
// Per row:
//  1. The product is resolved by item name (trimmed, exact then
//     case-insensitive). When several products share the name, the row's
//     purchase/selling prices disambiguate.
//  2. The InventoryStock row for (product, batch) is matched — exact batch
//     number first, then a case/whitespace-insensitive match — preferring
//     the default warehouse. MfgDate and ExpDate are updated when present.
//  3. The "Current Stock" column (e.g. "1.0 PCS") is compared against the
//     inventory quantity; differences are reported in "mismatches" and the
//     quantity is left unchanged.
//
// Returns:
//   {
//     "imported": <int>,        // rows matched to an existing batch
//     "stock_updated": <int>,   // batch stock rows updated (dates/cost)
//     "mismatches": [{row, item_name, batch_no, unit, csv_stock, inventory_stock}, ...],
//     "errors": [string, ...]
//   }
// -----------------------------------------------------------------------------

// batchStockMismatch is one row whose CSV "Current Stock" differs from the
// matched inventory batch quantity.
type batchStockMismatch struct {
	Row            int     `json:"row"`
	ItemName       string  `json:"item_name"`
	BatchNo        string  `json:"batch_no"`
	Unit           string  `json:"unit,omitempty"`
	CSVStock       float64 `json:"csv_stock"`
	InventoryStock float64 `json:"inventory_stock"`
}

func ImportBatchedItemsCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	result, errs, perr := importBatchedItemsRows(userID, content, nil, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"imported":      result["imported"],
		"stock_updated": result["stock_updated"],
		"mismatches":    result["mismatches"],
		"errors":        errs,
	})
}

func importBatchedItemsRows(userID uuid.UUID, content []byte, _ map[string]string, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	content = stripBOM(content)
	content = normalizeCRLF(content)

	reader := csv.NewReader(strings.NewReader(string(content)))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	all, err := reader.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse CSV: %w", err)
	}
	if len(all) == 0 {
		return nil, nil, errors.New("CSV file is empty")
	}

	// The header is normally the first row, but tolerate a report preamble by
	// scanning for the row whose first cell is "Item Name".
	headerIdx := -1
	for i, row := range all {
		if len(row) > 0 && strings.EqualFold(strings.TrimSpace(row[0]), "Item Name") {
			headerIdx = i
			break
		}
	}
	if headerIdx == -1 {
		return nil, nil, errors.New("could not find header row (expected first column \"Item Name\")")
	}
	header := all[headerIdx]
	var rows [][]string
	for _, row := range all[headerIdx+1:] {
		if len(row) == 0 || strings.TrimSpace(strings.Join(row, "")) == "" {
			continue
		}
		rows = append(rows, row)
	}

	defaultWH := resolveDefaultWarehouseID(userID)
	if defaultWH == uuid.Nil {
		return nil, nil, errors.New("no warehouse available")
	}

	stockUpdated := 0
	imported := 0
	var errs []string
	mismatches := []batchStockMismatch{}

	// Cache product candidates by lower(name) to avoid repeated lookups.
	candidateCache := map[string][]models.Product{}
	// Track (productID, batch) pairs already seen in this file so duplicate
	// rows can be flagged — the last one wins.
	seen := map[string]int{}

	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		name := strings.TrimSpace(csvFirst(row, header, "Item Name", "Product Name", "Name"))
		if name == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Item Name is required", rowNum))
			continue
		}
		batchNo := strings.TrimSpace(csvFirst(row, header, "Batch Number", "Batch No.", "Batch No", "Batch"))
		purchasePrice := parseFloat(csvFirst(row, header, "Purchase Price", "PurchasePrice"))
		sellingPrice := parseFloat(csvFirst(row, header, "Selling Price", "Sale Price", "SalePrice"))

		// --- 1. Resolve the existing product ---
		nameKey := strings.ToLower(name)
		candidates, ok := candidateCache[nameKey]
		if !ok {
			utils.DB.Where("user_id = ? AND name = ?", userID, name).Find(&candidates)
			if len(candidates) == 0 {
				utils.DB.Where("user_id = ? AND LOWER(name) = LOWER(?)", userID, name).Find(&candidates)
			}
			candidateCache[nameKey] = candidates
		}
		if len(candidates) == 0 {
			errs = append(errs, fmt.Sprintf("Row %d (%s): product not found", rowNum, name))
			continue
		}
		product := candidates[0]
		if len(candidates) > 1 {
			// Several products share the name (e.g. price variants created by
			// the stock summary import). Prefer the one whose prices match the
			// row; fall back to a single-price match, then the first.
			matched := false
			for _, p := range candidates {
				if p.PurchasePrice == purchasePrice && p.SalePrice == sellingPrice {
					product = p
					matched = true
					break
				}
			}
			if !matched {
				for _, p := range candidates {
					if p.PurchasePrice == purchasePrice || p.SalePrice == sellingPrice {
						product = p
						matched = true
						break
					}
				}
			}
			if !matched {
				errs = append(errs, fmt.Sprintf(
					"Row %d (%s): multiple products share this name and none match purchase %.2f / sale %.2f — using the first",
					rowNum, name, purchasePrice, sellingPrice))
			}
		}

		dupKey := product.ID.String() + "\x00" + batchNo
		if prevRow, dup := seen[dupKey]; dup {
			errs = append(errs, fmt.Sprintf(
				"Row %d (%s): duplicate product+batch %q (first seen on row %d) — keeping latest",
				rowNum, name, batchNo, prevRow))
		}
		seen[dupKey] = rowNum

		// Enable batching on products that now carry a batch number.
		if batchNo != "" && !product.EnableBatching {
			product.EnableBatching = true
			if err := utils.DB.Model(&product).Update("enable_batching", true).Error; err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): failed to enable batching: %v", rowNum, name, err))
			}
		}

		// Sync the unit parsed from the "Current Stock" suffix (e.g. "1.0 PCS").
		stockRaw := csvFirst(row, header, "Current Stock", "Stock Quantity", "StockQuantity")
		if unit := parseStockUnit(stockRaw); unit != "" && !strings.EqualFold(product.Unit, unit) {
			product.Unit = unit
			if err := utils.DB.Model(&product).Update("unit", unit).Error; err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): failed to update unit: %v", rowNum, name, err))
			}
		}

		// --- 2. Parse correction values ---
		var mfgDate, expDate *time.Time
		if v := csvFirst(row, header, "MFG Date", "Mfg Date", "mfg date", "Manufacturing Date"); v != "" {
			if t, e := parseImportDate(v); e == nil {
				mfgDate = &t
			} else {
				errs = append(errs, fmt.Sprintf("Row %d (%s): invalid MFG date %q", rowNum, name, v))
			}
		}
		if v := csvFirst(row, header, "Expiry Date", "Exp Date", "exp. date", "ExpDate"); v != "" {
			if t, e := parseImportDate(v); e == nil {
				expDate = &t
			} else {
				errs = append(errs, fmt.Sprintf("Row %d (%s): invalid expiry date %q", rowNum, name, v))
			}
		}
		// A blank Current Stock cell means "leave quantity unchanged".
		updateQty := strings.TrimSpace(stockRaw) != ""
		qty := parseStockQty(stockRaw)

		// --- 3. Match the batch stock row; update dates, report stock diffs ---
		stock, found := findBatchStock(userID, product.ID, defaultWH, batchNo)
		if !found {
			errs = append(errs, fmt.Sprintf("Row %d (%s): batch %q not found in inventory", rowNum, name, batchNo))
			continue
		}

		if mfgDate != nil {
			stock.MfgDate = mfgDate
		}
		if expDate != nil {
			stock.ExpDate = expDate
		}
		if purchasePrice > 0 {
			stock.AverageCost = purchasePrice
		}
		stock.LastUpdated = time.Now()
		if err := utils.DB.Save(&stock).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): failed to update batch: %v", rowNum, name, err))
			continue
		}
		stockUpdated++

		if updateQty && math.Abs(stock.Quantity-qty) > 1e-9 {
			mismatches = append(mismatches, batchStockMismatch{
				Row:            rowNum,
				ItemName:       name,
				BatchNo:        stock.BatchNo,
				Unit:           parseStockUnit(stockRaw),
				CSVStock:       qty,
				InventoryStock: stock.Quantity,
			})
		}
		imported++
	}

	return map[string]interface{}{
		"imported":      imported,
		"stock_updated": stockUpdated,
		"mismatches":    mismatches,
	}, errs, nil
}

// normalizeBatchNo canonicalizes a batch number for matching: lowercased with
// all whitespace and '#' removed, so "Batch #1", "BATCH #1" and "batch#1"
// compare equal.
func normalizeBatchNo(s string) string {
	s = strings.Join(strings.Fields(s), "")
	s = strings.ReplaceAll(s, "#", "")
	return strings.ToLower(s)
}

// findBatchStock locates the InventoryStock row for a product batch. It tries
// an exact batch_no match in the default warehouse first, then falls back to
// a normalized (case/whitespace-insensitive) match across the product's stock
// rows, preferring the default warehouse.
func findBatchStock(userID, productID, defaultWH uuid.UUID, batchNo string) (models.InventoryStock, bool) {
	var stock models.InventoryStock
	err := utils.DB.Where(
		"user_id = ? AND product_id = ? AND outlet_id = ? AND batch_no = ?",
		userID, productID, defaultWH, batchNo,
	).First(&stock).Error
	if err == nil {
		return stock, true
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return stock, false
	}

	var stocks []models.InventoryStock
	if err := utils.DB.Where(
		"user_id = ? AND product_id = ?", userID, productID,
	).Find(&stocks).Error; err != nil {
		return stock, false
	}
	target := normalizeBatchNo(batchNo)
	fallback := -1
	for i := range stocks {
		if normalizeBatchNo(stocks[i].BatchNo) != target {
			continue
		}
		if stocks[i].OutletID == defaultWH {
			return stocks[i], true
		}
		if fallback == -1 {
			fallback = i
		}
	}
	if fallback >= 0 {
		return stocks[fallback], true
	}
	return stock, false
}

// -----------------------------------------------------------------------------
// Purchase Payment Status CSV  —  POST /api/v1/migration/purchase-payments/import/csv
//
// Expected header:
//   purchase number, total amount, paid amount, balance, payment status
//
// Matches existing purchase bills by purchase number (raw "128" or "P-0128")
// and updates TotalAmount, PaidAmount, BalanceDue, and Status.
//
// Returns:
//   { "imported": <int>, "errors": [string, ...] }
// -----------------------------------------------------------------------------

func ImportPurchasePaymentStatusCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	result, errs, perr := importPurchasePaymentStatusRows(userID, content, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importPurchasePaymentStatusRows(userID uuid.UUID, content []byte, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	content = stripBOM(content)
	content = normalizeCRLF(content)

	reader := csv.NewReader(strings.NewReader(string(content)))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	all, err := reader.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse CSV: %v", err)
	}
	if len(all) < 2 {
		return nil, nil, errors.New("CSV file has no data rows")
	}

	header := all[0]
	rows := all[1:]

	imported := 0
	var errs []string

	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		if len(row) == 0 || strings.TrimSpace(strings.Join(row, "")) == "" {
			continue
		}

		purchaseNo := strings.TrimSpace(csvFirst(row, header, "purchase number", "Purchase No", "Purchase No.", "Bill No", "Bill Number"))
		if purchaseNo == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Purchase number is required", rowNum))
			continue
		}

		// Build the bill number format used in the DB ("P-0128").
		billNumber := purchaseNo
		if !strings.HasPrefix(purchaseNo, "P-") {
			billNumber = fmt.Sprintf("P-%04s", purchaseNo)
		}

		// Look up the existing bill.
		var bill models.PurchaseBill
		if err := utils.DB.Where("user_id = ? AND bill_number = ?", userID, billNumber).First(&bill).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): purchase bill not found", rowNum, purchaseNo))
			continue
		}

		// Parse the payment fields.
		totalAmount := parseFloat(csvFirst(row, header, "total amount", "Total Amount", "Purchase Amount"))
		paidAmount := parseFloat(csvFirst(row, header, "paid amount", "Paid Amount", "Paid"))
		balance := parseFloat(csvFirst(row, header, "balance", "Balance", "Balance Due"))
		status := strings.TrimSpace(csvFirst(row, header, "payment status", "Payment Status", "Status"))
		// Normalize status to lowercase to match existing values (unpaid, paid, partial).
		status = strings.ToLower(status)

		// If balance is not provided, compute it.
		if balance == 0 && totalAmount > 0 {
			balance = totalAmount - paidAmount
		}

		// If status is not provided, derive it from the amounts.
		if status == "" {
			if paidAmount >= totalAmount && totalAmount > 0 {
				status = "paid"
			} else if paidAmount > 0 {
				status = "partial"
			} else {
				status = "unpaid"
			}
		}

		if err := utils.DB.Model(&bill).Updates(map[string]interface{}{
			"total_amount": totalAmount,
			"paid_amount":  paidAmount,
			"balance_due":  balance,
			"status":       status,
		}).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): failed to update: %v", rowNum, purchaseNo, err))
			continue
		}

		// Create a PaymentOut record for the paid amount, linked to this bill.
		// Skip if paidAmount is zero or a payment already exists for this bill
		// (idempotent on re-import).
		if paidAmount > 0 {
			var existingCount int64
			utils.DB.Model(&models.PaymentOut{}).
				Where("user_id = ? AND purchase_bill_id = ?", userID, bill.ID).
				Count(&existingCount)
			if existingCount == 0 {
				po := models.PaymentOut{
					ID:             uuid.New(),
					UserID:         userID,
					PurchaseBillID: &bill.ID,
					PartyID:        bill.PartyID,
					AmountPaid:     paidAmount,
					Mode:           "cash",
					Date:           time.Now(),
					Notes:          fmt.Sprintf("Imported from payment status CSV (purchase %s)", purchaseNo),
				}
				if err := utils.DB.Create(&po).Error; err != nil {
					errs = append(errs, fmt.Sprintf("Row %d (%s): bill updated but failed to create payment out: %v", rowNum, purchaseNo, err))
				}
			}
		}

		imported++
	}

	return map[string]interface{}{"imported": imported}, errs, nil
}

// -----------------------------------------------------------------------------
// Purchase Bill Items CSV  —  POST /api/v1/migration/purchase-items/import/csv
//
// Expected header:
//   purchase number, item name, quantity, rate, amount
//
// Matches existing purchase bills by purchase number and creates PurchaseBillItem
// rows for each line. Products are matched by item name (case-insensitive);
// if no product is found, the item is still created with a nil product_id and
// the description set to the item name.
//
// Returns:
//   { "imported": <int>, "errors": [string, ...] }
// -----------------------------------------------------------------------------

func ImportPurchaseItemsCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	result, errs, perr := importPurchaseItemsRows(userID, content, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importPurchaseItemsRows(userID uuid.UUID, content []byte, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	content = stripBOM(content)
	content = normalizeCRLF(content)

	reader := csv.NewReader(strings.NewReader(string(content)))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	all, err := reader.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse CSV: %v", err)
	}
	if len(all) < 2 {
		return nil, nil, errors.New("CSV file has no data rows")
	}

	header := all[0]
	rows := all[1:]

	// Fail fast when the file lacks the columns this importer needs. The
	// common mistake is uploading the myBillBook purchase summary export
	// (one row per bill) here instead of to "Purchases (bills)", which
	// otherwise produces one "purchase bill not found" error per row.
	if !csvHeaderHas(header, "item name", "Product Name", "Name") {
		if csvHeaderHas(header, "Party Name", "Purchase Amount", "Purchase Date", "Purchase link") {
			return nil, nil, errors.New(`this file looks like the myBillBook purchase summary export (one row per bill, no line items) — upload it to the "Purchases (bills)" importer instead`)
		}
		return nil, nil, errors.New(`missing required "item name" column — expected header: purchase number, item name, quantity, rate, amount`)
	}
	if !csvHeaderHas(header, "purchase number", "Purchase No", "Purchase No.", "Bill No", "Bill Number") {
		return nil, nil, errors.New(`missing required "purchase number" column — expected header: purchase number, item name, quantity, rate, amount`)
	}

	imported := 0
	var errs []string

	// Cache bills and products to avoid repeated DB lookups.
	billCache := map[string]*models.PurchaseBill{}
	productCache := map[string]*models.Product{}

	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		if len(row) == 0 || strings.TrimSpace(strings.Join(row, "")) == "" {
			continue
		}

		purchaseNo := strings.TrimSpace(csvFirst(row, header, "purchase number", "Purchase No", "Purchase No.", "Bill No", "Bill Number"))
		if purchaseNo == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Purchase number is required", rowNum))
			continue
		}

		billNumber := purchaseNo
		if !strings.HasPrefix(purchaseNo, "P-") {
			billNumber = fmt.Sprintf("P-%04s", purchaseNo)
		}

		bill, ok := billCache[billNumber]
		if !ok {
			var b models.PurchaseBill
			if err := utils.DB.Where("user_id = ? AND bill_number = ?", userID, billNumber).First(&b).Error; err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): purchase bill not found — import \"Purchases (bills)\" first", rowNum, purchaseNo))
				continue
			}
			bill = &b
			billCache[billNumber] = bill
		}

		itemName := strings.TrimSpace(csvFirst(row, header, "item name", "Item Name", "Product Name", "Name"))
		if itemName == "" {
			errs = append(errs, fmt.Sprintf("Row %d (%s): item name is required", rowNum, purchaseNo))
			continue
		}

		quantity := parseFloat(csvFirst(row, header, "quantity", "Quantity", "Qty"))
		rate := parseFloat(csvFirst(row, header, "rate", "Rate", "Unit Price", "UnitPrice"))
		amount := parseFloat(csvFirst(row, header, "amount", "Amount", "Total"))

		if amount == 0 && quantity > 0 && rate > 0 {
			amount = quantity * rate
		}

		var productID *uuid.UUID
		var unit string
		product, pOK := productCache[strings.ToLower(itemName)]
		if !pOK {
			var p models.Product
			if err := utils.DB.Where("user_id = ? AND name = ?", userID, itemName).First(&p).Error; err == nil {
				product = &p
				productCache[strings.ToLower(itemName)] = product
			}
		}
		if product != nil {
			productID = &product.ID
			unit = product.Unit
		}

		item := models.PurchaseBillItem{
			ID:          uuid.New(),
			BillID:      bill.ID,
			ProductID:   productID,
			Description: itemName,
			Quantity:    quantity,
			Unit:        unit,
			UnitPrice:   rate,
			Total:       amount,
		}

		if err := utils.DB.Create(&item).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): failed to create item: %v", rowNum, purchaseNo, err))
			continue
		}
		imported++
	}

	return map[string]interface{}{"imported": imported}, errs, nil
}

// -----------------------------------------------------------------------------
// Sales Bill Items CSV  —  POST /api/v1/migration/sales-items/import/csv
//
// Expected header:
//   invoice number, item name, quantity, rate, amount
//
// Matches existing invoices by invoice number and creates InvoiceItem rows for
// each line. Products are matched by item name (case-insensitive); if no
// product is found, the item is still created with a nil product_id and the
// description set to the item name.
//
// Returns:
//   { "imported": <int>, "errors": [string, ...] }
// -----------------------------------------------------------------------------

func ImportSalesItemsCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	content, err := importFile(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	result, errs, perr := importSalesItemsRows(userID, content, nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importSalesItemsRows(userID uuid.UUID, content []byte, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	content = stripBOM(content)
	content = normalizeCRLF(content)

	reader := csv.NewReader(strings.NewReader(string(content)))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	all, err := reader.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse CSV: %v", err)
	}
	if len(all) < 2 {
		return nil, nil, errors.New("CSV file has no data rows")
	}

	header := all[0]
	rows := all[1:]

	// Fail fast when the file lacks the columns this importer needs. The
	// common mistake is uploading the myBillBook "Sales" summary export
	// (one row per invoice) here instead of to "Sales (invoices)", which
	// otherwise produces one "invoice not found" error per row.
	if !csvHeaderHas(header, "item name", "Product Name", "Name") {
		if csvHeaderHas(header, "Contact Name", "Invoice Status", "Invoice Link", "Invoice Date") {
			return nil, nil, errors.New(`this file looks like the myBillBook "Sales" summary export (one row per invoice, no line items) — upload it to the "Sales (invoices)" importer instead`)
		}
		return nil, nil, errors.New(`missing required "item name" column — expected header: invoice number, item name, quantity, rate, amount`)
	}
	if !csvHeaderHas(header, "invoice number", "Invoice No", "Invoice No.", "Invoice Number", "InvoiceNumber") {
		return nil, nil, errors.New(`missing required "invoice number" column — expected header: invoice number, item name, quantity, rate, amount`)
	}

	imported := 0
	var errs []string

	// Cache invoices and products to avoid repeated DB lookups.
	invoiceCache := map[string]*models.Invoice{}
	productCache := map[string]*models.Product{}

	for i, row := range rows {
		if progress != nil {
			progress(i+1, len(rows), imported)
		}
		rowNum := i + 1
		if len(row) == 0 || strings.TrimSpace(strings.Join(row, "")) == "" {
			continue
		}

		invoiceNo := strings.TrimSpace(csvFirst(row, header, "invoice number", "Invoice No", "Invoice No.", "Invoice Number", "InvoiceNumber"))
		if invoiceNo == "" {
			errs = append(errs, fmt.Sprintf("Row %d: Invoice number is required", rowNum))
			continue
		}

		invoice, ok := invoiceCache[invoiceNo]
		if !ok {
			var inv models.Invoice
			if err := utils.DB.Where("user_id = ? AND invoice_number = ?", userID, invoiceNo).First(&inv).Error; err != nil {
				errs = append(errs, fmt.Sprintf("Row %d (%s): invoice not found — import \"Sales (invoices)\" first", rowNum, invoiceNo))
				continue
			}
			invoice = &inv
			invoiceCache[invoiceNo] = invoice
		}

		itemName := strings.TrimSpace(csvFirst(row, header, "item name", "Item Name", "Product Name", "Name"))
		if itemName == "" {
			errs = append(errs, fmt.Sprintf("Row %d (%s): item name is required", rowNum, invoiceNo))
			continue
		}

		quantity := parseFloat(csvFirst(row, header, "quantity", "Quantity", "Qty"))
		rate := parseFloat(csvFirst(row, header, "rate", "Rate", "Unit Price", "UnitPrice"))
		amount := parseFloat(csvFirst(row, header, "amount", "Amount", "Total"))

		if amount == 0 && quantity > 0 && rate > 0 {
			amount = quantity * rate
		}

		var productID *uuid.UUID
		var unit string
		var hsnCode string
		product, pOK := productCache[strings.ToLower(itemName)]
		if !pOK {
			var p models.Product
			if err := utils.DB.Where("user_id = ? AND name = ?", userID, itemName).First(&p).Error; err == nil {
				product = &p
				productCache[strings.ToLower(itemName)] = product
			}
		}
		if product != nil {
			productID = &product.ID
			unit = product.Unit
			hsnCode = product.HSNCode
		}

		item := models.InvoiceItem{
			ID:          uuid.New(),
			InvoiceID:   invoice.ID,
			ProductID:   productID,
			Description: itemName,
			Quantity:    quantity,
			Unit:        unit,
			UnitPrice:   rate,
			Total:       amount,
			HSNCode:     hsnCode,
		}

		if err := utils.DB.Create(&item).Error; err != nil {
			errs = append(errs, fmt.Sprintf("Row %d (%s): failed to create item: %v", rowNum, invoiceNo, err))
			continue
		}
		imported++
	}

	return map[string]interface{}{"imported": imported}, errs, nil
}
