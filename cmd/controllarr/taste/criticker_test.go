package taste

import "testing"

func TestParsePSI(t *testing.T) {
	page := func(psi, pct string) string {
		return `<a href='https://www.imdb.com/title/tt0000001/'><div class='psicard_contents'> Your probable score ` + psi + pct
	}
	none := page(`<div class='psipsi criticker_tooltip' data-bs-title='Not enough data to predict score'>?</div>`, `<div class='psicard_percentile gray'>Not enough data</div>`)
	good := page(`<div class='psipsi'>60</div>`, `<div class='psicard_percentile gray'>34th percentile</div>`)
	if _, _, err := parsePSI(none, "tt0000001"); err != errNoData {
		t.Error("no data:", err)
	}
	if _, _, err := parsePSI(good, "tt0000002"); err != errNoData {
		t.Error("another title:", err)
	}
	if _, _, err := parsePSI("class='crheader_signin'"+good, "tt0000001"); err != errSignedOut {
		t.Error("signed out:", err)
	}
	if s, p, err := parsePSI(good, "tt0000001"); err != nil || *s != 60 || p == nil || *p != 34 {
		t.Error("score:", s, p, err)
	}
}
