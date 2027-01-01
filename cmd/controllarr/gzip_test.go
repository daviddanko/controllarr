package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGzipPages(t *testing.T) {
	body := strings.Repeat("<p>line</p>", 1000)
	h := gzipPages(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/img":
			w.Header().Set("Content-Type", "image/png")
		case "/go":
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
		io.WriteString(w, body)
	}))
	get := func(path, enc string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Accept-Encoding", enc)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	rec := get("/", "gzip, br")
	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Body.Len() > len(body)/5 {
		t.Fatalf("page not compressed: %v, %d bytes", rec.Header(), rec.Body.Len())
	}
	z, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(z); err != nil || string(got) != body {
		t.Fatalf("page came back different (%v)", err)
	}
	for _, c := range [][2]string{{"/", ""}, {"/img", "gzip"}} {
		if rec := get(c[0], c[1]); rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != body {
			t.Errorf("%v: should go out as it is", c)
		}
	}
	if rec := get("/go", "gzip"); rec.Code != http.StatusSeeOther || rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("redirect changed: %d %v", rec.Code, rec.Header())
	}
}

func TestChoicesKept(t *testing.T) {
	n := 0
	settingChoices["test"] = func() ([]settingChoice, error) { n++; return []settingChoice{{Value: "a"}}, nil }
	defer delete(settingChoices, "test")
	get := func() {
		rec := httptest.NewRecorder()
		handleSettingsChoices(rec, httptest.NewRequest("GET", "/settings/choices/test", nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"a"`) {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	get()
	get()
	if n != 1 {
		t.Errorf("asked %d times, want once", n)
	}
	bumpSettings() // saved settings may point somewhere else
	if get(); n != 2 {
		t.Errorf("asked %d times after a save, want 2", n)
	}
}
