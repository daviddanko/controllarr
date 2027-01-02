package taste

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

const mlPage = `{"status":"success","data":{"searchResults":[
{"movie":{"imdbMovieId":"0000002"},"movieUserData":{"prediction":4.9}},
{"movie":{"imdbMovieId":"0000001"},"movieUserData":{"prediction":3.62}},
{"movie":{"imdbMovieId":"tt0000003"},"movieUserData":{"prediction":null}}]}}`

func TestParseStars(t *testing.T) {
	if s, err := parseStars(mlPage, "tt0000001"); err != nil || *s != 3.62 {
		t.Error("score:", s, err)
	}
	for _, id := range []string{"tt0000003", "tt0000004"} {
		if s, err := parseStars(mlPage, id); s != nil || err != errNoData {
			t.Error(id, s, err)
		}
	}
	if _, err := parseStars("<html>", "tt0000001"); err == nil || err == errNoData {
		t.Error("bad answer:", err)
	}
}

type fakeML struct {
	engine string
	out    bool
}

func (f *fakeML) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body, h := 401, `{"status":"error"}`, http.Header{}
	c, _ := r.Cookie("s")
	in := c != nil && c.Value == "1" && !f.out
	switch {
	case r.Method == "POST" && r.URL.Path == "/api/sessions":
		if b, _ := io.ReadAll(r.Body); string(b) == `{"password":"p","userName":"u"}` {
			code, body = 200, `{}`
			h.Set("Set-Cookie", "s=1; Path=/")
		}
	case in && r.URL.Path == "/api/users/me":
		code, body = 200, `{"data":{"preferences":{"recommender":{"engineId":"`+f.engine+`"}}}}`
	case in && r.URL.Path == "/api/movies/explore" && r.URL.Query().Get("q") == "A & B":
		code, body = 200, mlPage
	}
	return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestMovieLensSession(t *testing.T) {
	file := filepath.Join(t.TempDir(), "s.json")
	f := &fakeML{engine: "peasant"}
	m := newMovieLens(file, t.Logf)
	m.next = f
	if m.signIn("u", "wrong") == nil || m.SignedIn() {
		t.Error("wrong password accepted")
	}
	if err := m.signIn("u", "p"); err == nil || !strings.Contains(err.Error(), "peasant") || m.SignedIn() {
		t.Error("impersonal recommender accepted:", err)
	}
	f.engine = "warrior"
	if err := m.signIn("u", "p"); err != nil {
		t.Fatal(err)
	}
	m = newMovieLens(file, t.Logf) // after a restart
	m.next = f
	if s, err := m.lookup("tt0000001", "A & B"); err != nil || *s != 3.62 {
		t.Error("lookup:", s, err)
	}
	f.out = true
	if _, err := m.lookup("tt0000001", "A & B"); err != errSignedOut || m.SignedIn() {
		t.Error("ended session:", err)
	}
}
