package utils

import "testing"

func TestValidateGSTINAcceptsRealGSTINs(t *testing.T) {
	for _, g := range []string{"27AAPFU0939F1ZV", "29AAGCB7383J1Z4", "33AAACH7409R1Z8", " 27aapfu0939f1zv "} {
		if !ValidateGSTIN(g) {
			t.Errorf("%q should be valid", g)
		}
	}
	for _, g := range []string{"", "27AAPFU0939F1ZW", "99AAPFU0939F1ZV", "27AAPFU0939F0ZV", "27AAPF0939F1ZV"} {
		if ValidateGSTIN(g) {
			t.Errorf("%q should be invalid", g)
		}
	}
}
