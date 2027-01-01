package main

import (
	"compress/gzip"
	"net/http"
	"strings"
	"sync"
)

// gzipPages compresses the pages and JSON (Logs and History are ~300 KB of
// text, and phones fetch pages ahead). Pictures and fonts are compressed
// already and go out as they are.
func gzipPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w}
		defer gw.close()
		next.ServeHTTP(gw, r)
	})
}

var gzipPool = sync.Pool{New: func() any {
	z, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return z
}}

type gzipWriter struct {
	http.ResponseWriter
	z       *gzip.Writer // nil: passed through as is
	decided bool
}

func (g *gzipWriter) WriteHeader(code int) {
	if !g.decided {
		g.decided = true
		h := g.Header()
		ct := h.Get("Content-Type")
		if code == http.StatusOK && h.Get("Content-Encoding") == "" &&
			(strings.HasPrefix(ct, "text/html") || strings.HasPrefix(ct, "application/json")) {
			h.Set("Content-Encoding", "gzip")
			h.Add("Vary", "Accept-Encoding")
			h.Del("Content-Length")
			g.z = gzipPool.Get().(*gzip.Writer)
			g.z.Reset(g.ResponseWriter)
		}
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipWriter) Write(p []byte) (int, error) {
	if !g.decided {
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(p))
		}
		g.WriteHeader(http.StatusOK)
	}
	if g.z == nil {
		return g.ResponseWriter.Write(p)
	}
	return g.z.Write(p)
}

func (g *gzipWriter) close() {
	if g.z != nil {
		g.z.Close()
		gzipPool.Put(g.z)
	}
}
