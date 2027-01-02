package taste

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	lookPause = 10 * time.Second   // between background lookups
	lookRetry = 7 * 24 * time.Hour // a title without a prediction is retried weekly
)

var (
	errSignedOut = errors.New("the session ended, sign in again in Settings")
	errNoData    = errors.New("no prediction for it yet")
	errRefused   = errors.New("not accepted") // status 401 or 403
)

// session is a login at another site: only its cookies are kept. A password is
// passed on to the site and never stored.
type session struct {
	mu         sync.Mutex
	name, host string
	file       string
	cookies    map[string]string
	signed     bool // the cookies belong to a signed-in session
	next       http.RoundTripper
	filling    sync.Mutex // one background run at a time
	log        logFunc
}

type logFunc func(format string, args ...any)

func newSession(name, host, file string, log logFunc) *session {
	c := &session{log: log, name: name, host: host, file: file, cookies: map[string]string{}, next: http.DefaultTransport}
	if b, err := os.ReadFile(file); err == nil {
		json.Unmarshal(b, &c.cookies)
	}
	if c.cookies == nil {
		c.cookies = map[string]string{}
	}
	c.signed = len(c.cookies) > 0
	return c
}

func (c *session) SignedIn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.signed
}

func (c *session) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cookies, c.signed = map[string]string{}, false
	os.Remove(c.file)
}

// RoundTrip adds the session to requests for its own site, and to no one else.
func (c *session) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		return nil, errors.New("not a secure address")
	}
	if r.URL.Host != c.host { // an emailed link may pass through a mail service
		return c.next.RoundTrip(r)
	}
	r = r.Clone(r.Context())
	// An honest name: posing as a browser gets the Criticker sign-in blocked (403).
	r.Header.Set("User-Agent", "controllarr")
	c.mu.Lock()
	for k, v := range c.cookies {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	c.mu.Unlock()
	res, err := c.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range res.Cookies() {
		if k.MaxAge < 0 || k.Value == "" || !k.Expires.IsZero() && k.Expires.Before(time.Now()) {
			delete(c.cookies, k.Name)
		} else {
			c.cookies[k.Name] = k.Value
		}
	}
	return res, nil
}

func (c *session) do(r *http.Request) (string, error) {
	res, err := (&http.Client{Transport: c, Timeout: 20 * time.Second}).Do(r)
	if err != nil {
		return "", errors.New(c.name + " did not answer")
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return "", errors.New(c.name + " did not answer")
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		return string(b), nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", fmt.Errorf("%s: %w (error %d)", c.name, errRefused, res.StatusCode)
	}
	return "", fmt.Errorf("%s answered with error %d", c.name, res.StatusCode)
}

func (c *session) keep() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, _ := json.Marshal(c.cookies)
	os.MkdirAll(filepath.Dir(c.file), 0o700)
	return os.WriteFile(c.file, b, 0o600)
}

// saved marks the session as signed in and stores it.
func (c *session) saved() error {
	c.mu.Lock()
	c.signed = true
	c.mu.Unlock()
	return c.keep()
}
