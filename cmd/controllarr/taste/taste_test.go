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
	var csv, idx strings.Builder
	csv.WriteString("Const,Your Rating,Date Rated,Title,Original Title,URL,Title Type,IMDb Rating,Runtime (mins),Year,Genres,Num Votes,Release Date,Directors\n")
	for i := 0; i < 80; i++ {
		good := i%2 == 0
		mine, imdb := 4, 5.0+float64(i%10)/10
		if good {
			mine, imdb = 8, 7.5+float64(i%10)/10
		}
		fmt.Fprintf(&csv, "tt%07d,%d,2026-01-01,M%d,M%d,u,Movie,%.1f,100,2020,Drama,50000,2020-01-01,Someone\n", i+1, mine, i, i, imdb)
	}
	idx.WriteString("tt0000900\tMovie\tGood One\tGood One\t2026\t100\tDrama\tSomeone\t8.4\t50000\n")
	idx.WriteString("tt0000901\tMovie\tNew One\tNew One\t2026\t100\tDrama\tSomeone\t8.4\t60\n")
	os.WriteFile(filepath.Join(dir, "ratings.csv"), []byte(csv.String()), 0o600)
	os.WriteFile(filepath.Join(dir, "titles.tsv"), []byte(idx.String()), 0o600)
	return New(dir, t.Logf)
}

func TestCalendarMovies(t *testing.T) {
	a := testApp(t)
	a.Want([]Movie{{"tt0000900", "Good One", 2026}, {"tt0000901", "New One", 2026}, {"tt0000001", "M0", 2020}, {"", "No id", 2026}})
	c := a.Saved("tt0000900")
	if c == nil || c.Verdict() != "Yes" || !c.Auto {
		t.Fatalf("calendar movie: %+v", c)
	}
	if a.Saved("tt0000901") != nil || a.Saved("tt0000001") != nil {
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
	if a.results(&v); len(v.Waiting) != 1 || v.Waiting[0].Taste != c.Taste {
		t.Errorf("waiting: %+v", v.Waiting)
	}
	a.remove("tt0000900")
	a.Want([]Movie{{"tt0000900", "Good One", 2026}})
	v = View{}
	if a.results(&v); len(v.Waiting) != 0 || a.Saved("tt0000900") == nil {
		t.Error("a deleted one is back on the list, or gone from its calendar card")
	}
	// the other one gets its votes
	b, _ := os.ReadFile(a.path("titles.tsv"))
	os.WriteFile(a.path("titles.tsv"), []byte(strings.Replace(string(b), "\t60\n", "\t6000\n", 1)), 0o600)
	a.found("tt0000901", nil, func(c *Check) { s := 4.1; c.Stars = &s })
	a.predictMissing()
	if c := a.Saved("tt0000901"); c == nil || c.NoTaste || c.MLOutOf10() != "8.2" {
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
	a.found("tt0000001", nil, func(c *Check) { c.Stars = nil })
	if a.checks()["tt0000001"].Stars == nil {
		t.Error("a prediction is locked once the title is rated")
	}
}

func TestNotInUse(t *testing.T) {
	a := New(filepath.Join(t.TempDir(), "taste"), t.Logf)
	a.Want([]Movie{{"tt0000900", "X", 2026}})
	a.update()
	if err := a.look(&View{Q: "x"}); err == nil || a.Saved("tt0000900") != nil {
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

func TestRescore(t *testing.T) {
	a := testApp(t)
	if err := rescore(a.path("titles.tsv"), map[string]string{"tt0000901": "9.1\t2000", "tt9999999": "1.0\t99"}); err != nil {
		t.Fatal(err)
	}
	got, _ := lookup(a.path("titles.tsv"), map[string]bool{"tt0000900": true, "tt0000901": true, "tt9999999": true})
	if n := got["tt0000901"]; len(got) != 2 || n.IMDb != 9.1 || n.Votes != 2000 || n.Name != "New One" || got["tt0000900"].Votes != 50000 {
		t.Errorf("%+v", got)
	}
}
