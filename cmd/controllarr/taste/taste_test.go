package taste

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testApp(t *testing.T) *App {
	dir := t.TempDir()
	var csv strings.Builder
	csv.WriteString("Const,Your Rating,Date Rated,Title,Original Title,URL,Title Type,IMDb Rating,Runtime (mins),Year,Genres,Num Votes,Release Date,Directors\n")
	for i := 0; i < 80; i++ {
		good := i%2 == 0
		mine, imdb := 4, 5.0+float64(i%10)/10
		if good {
			mine, imdb = 8, 7.5+float64(i%10)/10
		}
		fmt.Fprintf(&csv, "tt%07d,%d,2026-01-01,M%d,M%d,u,Movie,%.1f,100,2020,Drama,50000,2020-01-01,Someone\n", i+1, mine, i, i, imdb)
	}
	os.WriteFile(filepath.Join(dir, "ratings.csv"), []byte(csv.String()), 0o600)
	movies = map[string]Title{
		"tt0000900": {ID: "tt0000900", Type: "Movie", Name: "Good One", Year: 2026, Mins: 100, Genres: []string{"Drama"}, IMDb: 8.4, Votes: 50000},
		"tt0000901": {ID: "tt0000901", Type: "Movie", Name: "New One", Year: 2026, Mins: 100, Genres: []string{"Drama"}, IMDb: 8.4, Votes: 60},
	}
	return New(dir, testSource, t.Logf)
}

var movies map[string]Title

var testSource = Source{
	Find: func(id string) (Title, error) {
		if t, ok := movies[id]; ok {
			return t, nil
		}
		return Title{}, ErrUnknown
	},
	Search: func(string) ([]Title, error) { return []Title{movies["tt0000900"]}, nil },
}

func TestLook(t *testing.T) {
	a := testApp(t)
	v := View{Q: "good"}
	if err := a.look(&v); err != nil || len(v.List) != 1 {
		t.Error("by name:", v.List, err)
	}
	if err := a.look(&View{Q: "tt7777777"}); err != ErrUnknown {
		t.Error("unknown:", err)
	}
	v = View{Q: "tt0000901"}
	if err := a.look(&v); err != nil || v.Show || v.Saved == nil || !v.Saved.NoTaste {
		t.Errorf("few votes: %+v %v", v, err)
	}
	if g := genres([]string{"Biography", "Sci-Fi", "Science Fiction", "Musical"}); len(g) != 2 || g[0] != "Sci-Fi" || g[1] != "Music" {
		t.Error("genres:", g)
	}
}

func TestCalendarMovies(t *testing.T) {
	a := testApp(t)
	a.Want([]Title{movies["tt0000900"], movies["tt0000901"], {ID: "tt0000001", Name: "M0"}, {Name: "No id"}})
	c := a.Card("tt0000900")
	if c == nil || c.Verdict() != "Yes" || !c.Auto {
		t.Fatalf("calendar movie: %+v", c)
	}
	if a.Card("tt0000901").Overall().Verdict != "" || a.Card("tt0000999").Overall().Verdict != "" || a.Card("tt0000001").Mine == 0 || a.Card("") != nil {
		t.Error("nothing is known about one with few votes, and a rated one is left alone")
	}
	var v View
	if a.results(&v); len(v.Waiting) != 0 {
		t.Error("calendar movies are not on the waiting list")
	}
	// checked by hand: now it is, with the first prediction kept
	v = View{Q: "https://www.imdb.com/title/tt0000900/"}
	if err := a.look(&v); err != nil {
		t.Fatal(err)
	}
	if a.results(&v); len(v.Waiting) != 1 || v.Waiting[0].Taste != c.Taste || v.Chance != c.Taste {
		t.Errorf("waiting: %+v", v.Waiting)
	}
	a.remove("tt0000900")
	a.Want([]Title{movies["tt0000900"], movies["tt0000901"]})
	v = View{}
	if a.results(&v); len(v.Waiting) != 0 || a.Card("tt0000900") == nil {
		t.Error("a deleted one is back on the list, or gone from its calendar card")
	}
	// the other one gets its votes
	m := movies["tt0000901"]
	m.Votes = 6000
	movies["tt0000901"] = m
	a.found("tt0000901", nil, func(c *Check) { s := 4.1; c.Stars = &s })
	a.predictMissing()
	if c := a.Card("tt0000901"); c == nil || c.NoTaste || c.MLOutOf10() != "8.2" {
		t.Errorf("after the votes came: %+v", c)
	}
}

func TestScorecard(t *testing.T) {
	a := testApp(t)
	s := 3.4 // a no, wrongly
	a.write(map[string]Check{
		"tt0000001": {ID: "tt0000001", Taste: .8, Raw: .3, Auto: true, Stars: &s}, // rated 8
		"tt0000002": {ID: "tt0000002", NoTaste: true},
	})
	var v View
	a.results(&v)
	if len(v.Done) != 1 || v.TasteOK != 1 || v.RawOK != 0 || len(v.Sites) != 1 || v.Sites[0] != (Site{"MovieLens", 1, 0, 1, 0}) {
		t.Errorf("%+v", v)
	}
	movies["tt0000001"] = Title{ID: "tt0000001", Name: "M0", Votes: 9000, IMDb: 7, Poster: "https://image.tmdb.org/t/p/original/x.jpg"}
	a.predictMissing()
	if c := a.checks()["tt0000001"]; c.Art() != "https://image.tmdb.org/t/p/w342/x.jpg" || c.Taste != .8 {
		t.Errorf("a missing poster is added and nothing else: %+v", c)
	}
	a.found("tt0000001", nil, func(c *Check) { c.Stars = nil })
	if a.checks()["tt0000001"].Stars == nil {
		t.Error("a prediction is locked once the title is rated")
	}
}

func TestNotInUse(t *testing.T) {
	a := New(filepath.Join(t.TempDir(), "taste"), testSource, t.Logf)
	a.Want([]Title{{ID: "tt0000900"}})
	a.update()
	if err := a.look(&View{Q: "x"}); err == nil || a.Card("tt0000900") != nil {
		t.Error("works without ratings")
	}
	if _, err := os.Stat(a.dir); !os.IsNotExist(err) {
		t.Error("made a folder without being used")
	}
}

func TestMovieLensGoesByTheShownNumber(t *testing.T) {
	for stars, want := range map[float64]bool{3.512: true, 3.48: true, 3.474: false} { // 7.0, 7.0, 6.9
		if c := (Check{Stars: &stars}); c.MLLikes() != want {
			t.Errorf("%v shows %s, likes %v", stars, c.MLOutOf10(), c.MLLikes())
		}
	}
}

func TestNewestFirst(t *testing.T) {
	a := testApp(t)
	a.Want([]Title{movies["tt0000900"]})
	a.write(map[string]Check{
		"tt0000800": {ID: "tt0000800", Name: "Before times were kept", When: "2027-01-02", Taste: .9},
		"tt0000900": {ID: "tt0000900", Name: "From the calendar", When: "2026-12-01", Taste: .5, Auto: true},
		"tt0000801": {ID: "tt0000801", Name: "Earlier", When: "2027-01-02", Added: 5, Taste: .8},
	})
	if err := a.look(&View{Q: "tt0000900"}); err != nil {
		t.Fatal(err)
	}
	first := a.checks()["tt0000900"].Added
	if err := a.look(&View{Q: "tt0000900"}); err != nil || first == 0 || a.checks()["tt0000900"].Added != first {
		t.Error("looking again must not move it:", first, err)
	}
	var v View
	a.results(&v)
	var got []string
	for _, r := range v.Waiting {
		got = append(got, r.ID)
	}
	if strings.Join(got, " ") != "tt0000900 tt0000801 tt0000800" {
		t.Error("order:", got)
	}
}

func TestOverall(t *testing.T) {
	good, bad, hi, lo := 4.0, 2.5, 80, 50
	for _, x := range []struct {
		c    Check
		want string
	}{
		{Check{Taste: .3, Stars: &bad, Criticker: &lo}, "No: 3 of 3 say no"},
		{Check{Taste: .5, Stars: &good, Criticker: &hi}, "Yes: 2 of 3 say yes"},
		{Check{Taste: .5, Stars: &good}, "Yes: 1 of 2 says yes"},
		{Check{Taste: .5, Stars: &good, Criticker: &lo}, "Maybe: They disagree"},
		{Check{Taste: .5}, "Maybe: Could go either way"},
		{Check{Taste: .8}, "Yes: One prediction"},
		{Check{NoTaste: true}, ": Too early to say"},
	} {
		if o := x.c.Overall(); o.Verdict+": "+o.Text != x.want {
			t.Errorf("got %q, want %q", o.Verdict+": "+o.Text, x.want)
		}
	}
}

func TestOldChecksAreFilled(t *testing.T) {
	a := testApp(t)
	a.write(map[string]Check{"tt0000900": {ID: "tt0000900", Name: "Good One", Taste: .123}})
	a.predictMissing()
	if c := a.checks()["tt0000900"]; c.Votes != 50000 || len(c.Why) == 0 || c.Taste != .123 {
		t.Errorf("votes and reasons, and the same chance: %+v", c)
	}
}

func TestShows(t *testing.T) {
	a := testApp(t)
	a.Want([]Title{{ID: "tt0000700", Type: "TV Series", Name: "Show", Year: 2026, IMDb: 8, Votes: 9000, Genres: []string{"Children", "Anime", "Reality"}}})
	c := a.checks()["tt0000700"]
	if !c.Show || c.NoTaste || c.mlDue() || !c.critDue() {
		t.Errorf("a show is asked about at Criticker only: %+v", c)
	}
	if g := strings.Join(genres([]string{"Children", "Anime", "Animation", "Reality"}), " "); g != "Family Animation" {
		t.Error("genres:", g)
	}
}

func TestBeingAShowDoesNotCount(t *testing.T) {
	a := testApp(t)
	x := Title{ID: "tt0000700", Type: "Movie", Name: "X", Year: 2020, Mins: 50, IMDb: 8, Votes: 9000, Genres: []string{"Drama"}}
	movies["tt0000700"] = x
	m := a.newCheck(x)
	x.Type = "TV Series"
	s := a.newCheck(x)
	if m.Taste != s.Taste || s.byType() {
		t.Error("a show and a movie with the same facts:", s.Taste, m.Taste, s.Why)
	}
	movies["tt0000700"] = x
	a.write(map[string]Check{
		"tt0000700": {ID: "tt0000700", Show: true, Votes: 9000, Poster: "p", Taste: .111, Why: []Reason{{What: "TV Series"}}},
		"tt0000900": {ID: "tt0000900", Votes: 9000, Poster: "p", Taste: .111, Why: []Reason{{What: "Drama"}}},
	})
	a.predictMissing()
	if c := a.checks(); c["tt0000700"].Taste != s.Taste || c["tt0000700"].byType() || c["tt0000900"].Taste != .111 {
		t.Errorf("only what was held back is done again: %+v", c)
	}
}
