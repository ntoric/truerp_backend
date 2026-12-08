package utils

import (
	"fmt"
	"log"
	"truerp/pii"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// encryptedColumns lists every column declared as pii.String.
// TestEncryptedColumnsCoverModels keeps it in step with the models.
var encryptedColumns = map[string][]string{
	"staffs":       {"account_number", "ifsc_code", "aadhar_number", "pan_number"},
	"businesses":   {"pan", "bank_name", "account_number", "ifsc_code", "upi_id"},
	"stores":       {"pan", "bank_name", "account_number", "ifsc_code", "upi_id"},
	"webhook_logs": {"headers", "body"},
}

// EncryptStoredDetails encrypts bank and identity details stored before
// encryption, and those under a replaced key, with the current key. Deleted
// rows are included. It reads every value, so it fails when one can't be
// decrypted: starting with the wrong key would break every screen using them.
func EncryptStoredDetails(db *gorm.DB) error {
	if !pii.KeyConfigured() {
		log.Printf("WARNING: %s is not set; bank and identity details are encrypted with a key anyone with the source code has. "+
			"Generate one with: openssl rand -base64 32", pii.KeyEnv)
	}
	// The updates below carry the plain values, and the app logs its SQL.
	db = db.Session(&gorm.Session{Logger: logger.Discard})
	changed := 0
	err := db.Transaction(func(tx *gorm.DB) error {
		for table, columns := range encryptedColumns {
			for _, col := range columns {
				n, err := encryptColumn(tx, table, col)
				if err != nil {
					return err
				}
				changed += n
			}
		}
		return nil
	})
	if err == nil && changed > 0 {
		log.Printf("Encrypted %d bank and identity details", changed)
	}
	return err
}

func encryptColumn(tx *gorm.DB, table, col string) (changed int, err error) {
	var rows []struct{ ID, Value string }
	if err := tx.Raw("SELECT id, " + col + " AS value FROM " + table + " WHERE " + col + " <> ''").Scan(&rows).Error; err != nil {
		return 0, err
	}
	for _, row := range rows {
		text, current, err := pii.Decrypt(row.Value)
		if err != nil {
			return 0, fmt.Errorf("%s %s %s: %w", table, row.ID, col, err)
		}
		if current {
			continue
		}
		enc, err := pii.Encrypt(text)
		if err != nil {
			return 0, err
		}
		// Comparing the old value keeps an edit made meanwhile.
		res := tx.Exec("UPDATE "+table+" SET "+col+" = ? WHERE id = ? AND "+col+" = ?", enc, row.ID, row.Value)
		if res.Error != nil {
			return 0, res.Error
		}
		changed += int(res.RowsAffected)
	}
	return changed, nil
}
