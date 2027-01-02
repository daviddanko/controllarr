package main

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// ANSI colors
const (
	colorReset  = "\033[0m"
	colorBlue   = "\033[38;5;75m"  // general
	colorRose   = "\033[38;5;211m" // Prowlarr
	colorCoral  = "\033[38;5;209m" // Cleanup
	colorGold   = "\033[38;5;221m" // Plex
	colorRed    = "\033[38;5;196m" // errors
	colorTeal   = "\033[38;5;37m"  // qBittorrent
	colorCyan   = "\033[38;5;44m"  // Radarr / Sonarr
	colorSky    = "\033[38;5;38m"  // Calendar (its tab blue)
	colorNtfy   = "\033[38;5;42m"  // ntfy
	colorPurple = "\033[38;5;135m" // Seerr
	colorPeri   = "\033[38;5;111m" // Taste
)

func logInfo(format string, args ...interface{}) {
	log.Printf(colorBlue+format+colorReset, args...)
}

// logSeparator writes a horizontal rule to mark a new run in the log. It goes
// through the standard logger so it carries a date prefix and is subject to the
// same retention trimming as every other line.
func logSeparator() {
	log.Print(strings.Repeat("─", 50))
}

func logProwlarr(format string, args ...interface{}) {
	log.Printf(colorRose+format+colorReset, args...)
}

func logCleanup(format string, args ...interface{}) {
	log.Printf(colorCoral+format+colorReset, args...)
}

func logPlex(format string, args ...interface{}) {
	log.Printf(colorGold+format+colorReset, args...)
}

func logQbit(format string, args ...interface{}) {
	log.Printf(colorTeal+format+colorReset, args...)
}

// The *Debug helpers log only with Debug logging on (LOG_LEVEL=debug or the
// switch on /settings): every step and every "nothing to do", for working out
// what happened. Without it the log keeps to what changed, and errors.

func logDebug(color, format string, args ...interface{}) {
	if conf().Debug {
		log.Printf(color+format+colorReset, args...)
	}
}

func logInfoDebug(format string, args ...interface{})     { logDebug(colorBlue, format, args...) }
func logProwlarrDebug(format string, args ...interface{}) { logDebug(colorRose, format, args...) }
func logQbitDebug(format string, args ...interface{})     { logDebug(colorTeal, format, args...) }
func logPlexDebug(format string, args ...interface{})     { logDebug(colorGold, format, args...) }
func logCleanupDebug(format string, args ...interface{})  { logDebug(colorCoral, format, args...) }
func logArrDebug(format string, args ...interface{})      { logDebug(colorCyan, format, args...) }
func logSeerrDebug(format string, args ...interface{})    { logDebug(colorPurple, format, args...) }
func logCalendarDebug(format string, args ...interface{}) { logDebug(colorSky, format, args...) }

func logError(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	log.Print(colorRed + msg + colorReset)
	notifyError(msg)
}

func logRadarr(format string, args ...interface{}) {
	log.Printf(colorCyan+format+colorReset, args...)
}

func logSonarr(format string, args ...interface{}) {
	log.Printf(colorCyan+format+colorReset, args...)
}

// logArrStatus is for lines that name Radarr or Sonarr in their arguments.
func logArrStatus(format string, args ...interface{}) {
	log.Printf(colorCyan+format+colorReset, args...)
}

func logSeerr(format string, args ...interface{}) {
	log.Printf(colorPurple+format+colorReset, args...)
}

func logNtfy(format string, args ...interface{}) {
	log.Printf(colorNtfy+format+colorReset, args...)
}

func logCalendar(format string, args ...interface{}) {
	log.Printf(colorSky+format+colorReset, args...)
}

func logTaste(format string, args ...interface{}) {
	log.Printf(colorPeri+"Taste: "+format+colorReset, args...)
}

// ── File logging ──────────────────────────────────────────────────────────────

type plainWriter struct{ w io.Writer }

func (pw plainWriter) Write(p []byte) (int, error) {
	out := make([]byte, 0, len(p))
	i := 0
	for i < len(p) {
		if p[i] == '\033' && i+1 < len(p) && p[i+1] == '[' {
			i += 2
			for i < len(p) && p[i] != 'm' {
				i++
			}
			i++ // skip 'm'
		} else {
			out = append(out, p[i])
			i++
		}
	}
	pw.w.Write(out)
	return len(p), nil
}

// logFilePath is the file the /logs page reads back. Empty when file logging
// is disabled (nothing mounted at /config).
var logFilePath string

func setupFileLogging(dir string) {
	if _, err := os.Stat(dir); err != nil {
		return
	}
	path := dir + "/controllarr.log"
	logFilePath = path
	trimOldLogLines(path, 30)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		log.Printf("WARNING: could not open log file: %v", err)
		return
	}
	log.SetOutput(io.MultiWriter(os.Stdout, plainWriter{f}))
	go func() {
		for {
			now := time.Now()
			next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 1, 0, now.Location())
			time.Sleep(time.Until(next))
			f.Close()
			trimOldLogLines(path, 30)
			if newF, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644); err == nil {
				f = newF
				log.SetOutput(io.MultiWriter(os.Stdout, plainWriter{f}))
			}
		}
	}()
}

func trimOldLogLines(path string, days int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -days)
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	kept := lines[:0]
	for _, line := range lines {
		if len(line) < 10 {
			kept = append(kept, line)
			continue
		}
		t, err := time.Parse("2006/01/02", line[:10])
		if err != nil || !t.Before(cutoff) {
			kept = append(kept, line)
		}
	}
	if len(kept) == len(lines) {
		return
	}
	os.WriteFile(path, []byte(strings.Join(kept, "\n")+"\n"), 0644)
}

// ── Request log ───────────────────────────────────────────────────────────────

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// logRequests puts every request that does something (anything but GET and
// HEAD: webhooks, Dispatch buttons, the pages' forms) in the debug log, with
// who sent it, the answer and how long it took. Page views and posters stay
// out, or they'd bury the rest.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || !conf().Debug {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		from := r.RemoteAddr
		if host, _, err := net.SplitHostPort(from); err == nil {
			from = host
		}
		if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
			from = strings.TrimSpace(strings.Split(fwd, ",")[0])
		}
		logInfoDebug("HTTP: %s %s from %s — %d in %d ms", r.Method, r.URL.Path, from, rec.status, time.Since(start).Milliseconds())
	})
}
