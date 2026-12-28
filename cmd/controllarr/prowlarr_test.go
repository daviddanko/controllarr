package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A restart during an enable window lost the restore timer and left every
// indexer on; finding them on at connect time turns the extras off.
func TestRestoreIfLeftOn(t *testing.T) {
	var mux sync.Mutex
	state := map[int]bool{1: true, 2: true, 3: false}
	names := map[int]string{1: "ncore", 2: "1337x", 3: "yts"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.Lock()
		defer mux.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/indexer":
			var out []map[string]any
			for id := 1; id <= 3; id++ {
				out = append(out, map[string]any{"id": id, "name": names[id], "enable": state[id]})
			}
			json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(r.URL.Path, "/api/v1/indexer/"):
			id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/v1/indexer/"))
			if r.Method == "GET" {
				json.NewEncoder(w).Encode(map[string]any{"id": id, "name": names[id], "enable": state[id]})
				return
			}
			b, _ := io.ReadAll(r.Body)
			var body map[string]any
			json.Unmarshal(b, &body)
			state[id] = body["enable"].(bool)
			w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := conf()
	defer setConf(*old)
	c := *old
	c.ProwlarrURL, c.ProwlarrAPIKey, c.DefaultIndexerNames = srv.URL, "k", []string{"ncore"}
	setConf(c)

	idx, err := getIndexers()
	if err != nil {
		t.Fatal(err)
	}
	restoreIfLeftOn(idx)
	mux.Lock()
	defer mux.Unlock()
	if !state[1] || state[2] || state[3] {
		t.Fatalf("want only ncore on, got %v", state)
	}
}

// A window whose end failed stays owed until Prowlarr is back.
func TestRestoreOwed(t *testing.T) {
	var mux sync.Mutex
	on, down := true, true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.Lock()
		defer mux.Unlock()
		x := map[string]any{"id": 1, "name": "yts", "enable": on}
		switch {
		case down:
			http.Error(w, "down", 502)
		case r.URL.Path == "/api/v1/indexer":
			json.NewEncoder(w).Encode([]any{x})
		case r.Method == "PUT":
			on = false
		default:
			json.NewEncoder(w).Encode(x)
		}
	}))
	defer srv.Close()
	old := *conf()
	c := old
	c.ProwlarrURL, c.DefaultIndexerNames = srv.URL, nil
	setConf(c)
	mu.Lock()
	active, restoreOwed = true, true
	restoreIn(0)
	first := windowNo
	mu.Unlock()
	defer func() {
		mu.Lock()
		timer.Stop()
		windowNo++
		active, restoreOwed = false, false
		mu.Unlock()
		setConf(old)
	}()
	until := func(what string, ok func() bool) {
		t.Helper()
		for range 200 {
			mu.Lock()
			done := ok()
			mu.Unlock()
			if done {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(what)
	}
	until("not tried again", func() bool { return windowNo > first && active && restoreOwed })
	mux.Lock()
	down = false
	mux.Unlock()
	mu.Lock()
	restoreIn(0)
	mu.Unlock()
	until("still owed", func() bool { return !active && !restoreOwed })
	mux.Lock()
	defer mux.Unlock()
	if on {
		t.Error("the indexer is still on")
	}
}
