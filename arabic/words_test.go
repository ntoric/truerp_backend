package arabic

import "testing"

func TestNumberWords(t *testing.T) {
	cases := map[int64]string{
		0:         "صفر",
		1:         "واحد",
		11:        "أحد عشر",
		12:        "اثنا عشر",
		15:        "خمسة عشر",
		21:        "واحد وعشرون",
		100:       "مائة",
		150:       "مائة وخمسون",
		200:       "مئتان",
		1000:      "ألف",
		1150:      "ألف ومائة وخمسون",
		2000:      "ألفان",
		3000:      "ثلاثة آلاف",
		10000:     "عشرة آلاف",
		11000:     "أحد عشر ألف",
		25500:     "خمسة وعشرون ألف وخمسمائة",
		101000:    "مائة وألف",
		103000:    "مائة وثلاثة آلاف",
		1000000:   "مليون",
		2000000:   "مليونان",
		5000000:   "خمسة ملايين",
		1_000_001: "مليون وواحد",
	}
	for n, want := range cases {
		if got := NumberWords(n); got != want {
			t.Errorf("NumberWords(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestAmountWords(t *testing.T) {
	cases := []struct {
		amount     float64
		per        int64
		major, min string
		want       string
	}{
		{1150, 100, "ريال سعودي", "هللة", "فقط ألف ومائة وخمسون ريال سعودي لا غير"},
		{105.25, 100, "درهم إماراتي", "فلس", "فقط مائة وخمسة درهم إماراتي وخمسة وعشرون فلس لا غير"},
		{0.5, 1000, "ريال عماني", "بيسة", "فقط خمسمائة بيسة لا غير"},
		{0, 100, "ريال سعودي", "هللة", "فقط صفر ريال سعودي لا غير"},
	}
	for _, c := range cases {
		if got := AmountWords(c.amount, c.per, c.major, c.min); got != c.want {
			t.Errorf("AmountWords(%v) = %q, want %q", c.amount, got, c.want)
		}
	}
}
