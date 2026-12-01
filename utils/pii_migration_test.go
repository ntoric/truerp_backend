package utils

import (
	"reflect"
	"sort"
	"sync"
	"testing"
	"truerp/pii"

	"gorm.io/gorm/schema"
)

// A pii.String column missing from the list would never be migrated or rotated.
func TestEncryptedColumnsCoverModels(t *testing.T) {
	found := map[string][]string{}
	for _, m := range allApplicationModels() {
		s, err := schema.Parse(m, &sync.Map{}, schema.NamingStrategy{})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range s.Fields {
			if f.FieldType == reflect.TypeOf(pii.String("")) {
				found[s.Table] = append(found[s.Table], f.DBName)
			}
		}
	}
	for _, m := range []map[string][]string{found, encryptedColumns} {
		for _, cols := range m {
			sort.Strings(cols)
		}
	}
	if !reflect.DeepEqual(found, encryptedColumns) {
		t.Errorf("models declare %v, list has %v", found, encryptedColumns)
	}
}
