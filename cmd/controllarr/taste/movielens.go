package taste

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// The live MovieLens site, with your own account. Its terms do not forbid
// this; keep it gentle: one search per checked title.
const mlHome = "https://movielens.org/"

type MovieLens struct{ *session }

func newMovieLens(file string, log logFunc) *MovieLens {
	return &MovieLens{newSession("MovieLens", "movielens.org", file, log)}
}

// signIn uses the MovieLens name or email address and password.
func (m *MovieLens) signIn(user, pass string) error {
	if m.SignedIn() { // a form sent twice must not end a working session
		return nil
	}
	if user == "" || pass == "" {
		return errors.New("fill in the MovieLens name and password")
	}
	m.forget()
	b, _ := json.Marshal(map[string]string{"userName": user, "password": pass})
	r, _ := http.NewRequest("POST", mlHome+"api/sessions", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	if _, err := m.do(r); errors.Is(err, errRefused) {
		return errors.New("MovieLens did not accept the name or password")
	} else if err != nil {
		return err
	}
	r, _ = http.NewRequest("GET", mlHome+"api/users/me", nil)
	body, err := m.do(r)
	if errors.Is(err, errRefused) {
		return errors.New("MovieLens accepted the password but did not sign in")
	} else if err != nil {
		return err
	}
	engine := mlEngine(body)
	m.log("signed in to MovieLens (the %s)", engine)
	if engine == "peasant" || engine == "bard" {
		m.forget()
		return errors.New("MovieLens is set to \"the " + engine + "\", which does not use your ratings. Pick the warrior or the wizard in the menu at the top right of movielens.org, then sign in here again")
	}
	return m.saved()
}

// mlEngine reads which recommender makes the account's predictions.
func mlEngine(body string) string {
	var u struct {
		Data struct {
			Preferences struct {
				Recommender struct{ EngineID string }
			}
		}
	}
	json.Unmarshal([]byte(body), &u)
	return u.Data.Preferences.Recommender.EngineID
}

// lookup gets the stars (0.5-5) MovieLens expects from you.
func (m *MovieLens) lookup(id, name string) (*float64, error) {
	if !m.SignedIn() {
		return nil, errSignedOut
	}
	r, _ := http.NewRequest("GET", mlHome+"api/movies/explore?q="+url.QueryEscape(name), nil)
	body, err := m.do(r)
	if errors.Is(err, errRefused) {
		m.log("MovieLens ended the session, sign in again")
		m.forget()
		return nil, errSignedOut
	} else if err != nil {
		return nil, err
	}
	m.keep() // the session may have been renewed
	return parseStars(body, id)
}

// bareID compares ids whatever their form: tt0306414, 0306414 or 306414.
func bareID(s string) string { return strings.TrimLeft(strings.TrimPrefix(s, "tt"), "0") }

func parseStars(body, id string) (*float64, error) {
	var a struct {
		Data *struct {
			SearchResults []struct {
				Movie         struct{ ImdbMovieID any }
				MovieUserData struct{ Prediction *float64 }
			}
		}
	}
	d := json.NewDecoder(strings.NewReader(body))
	d.UseNumber()
	if d.Decode(&a) != nil || a.Data == nil {
		return nil, errors.New("could not read MovieLens's answer")
	}
	for _, x := range a.Data.SearchResults {
		var got string
		switch v := x.Movie.ImdbMovieID.(type) {
		case string:
			got = v
		case json.Number:
			got = v.String()
		}
		if got == "" || bareID(got) != bareID(id) {
			continue
		}
		p := x.MovieUserData.Prediction
		if p == nil || *p <= 0 {
			return nil, errNoData
		}
		if *p > 5 {
			return nil, errors.New("could not read MovieLens's answer")
		}
		return p, nil
	}
	return nil, errNoData
}
