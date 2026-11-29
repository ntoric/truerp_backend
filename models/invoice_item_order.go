package models

import (
	"sort"

	"gorm.io/gorm"
)

// BeforeSave stamps each item with its position in the slice, so the order
// the user entered is persisted (item IDs are random UUIDs and rows come back
// from Postgres in no guaranteed order).
func (inv *Invoice) BeforeSave(tx *gorm.DB) error {
	for i := range inv.Items {
		inv.Items[i].LineNo = i + 1
	}
	return nil
}

// AfterFind runs after preloads, so every query that loads an invoice with
// its items (preview, A4 print, thermal print, WhatsApp, portal…) gets them
// in bill order. Items saved before LineNo existed all have 0 and fall back
// to creation time.
func (inv *Invoice) AfterFind(tx *gorm.DB) error {
	SortInvoiceItems(inv.Items)
	return nil
}

// SortInvoiceItems orders items by LineNo, then CreatedAt.
func SortInvoiceItems(items []InvoiceItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].LineNo != items[j].LineNo {
			return items[i].LineNo < items[j].LineNo
		}
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})
}
