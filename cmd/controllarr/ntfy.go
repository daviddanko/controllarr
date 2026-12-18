package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

func sendNtfy(title, message string) error {
	req, err := http.NewRequest("POST", conf().NtfyURL, strings.NewReader(message))
	if err != nil {
		return err
	}
	req.Header.Set("Title", title)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// ntfy answers a bad topic, a missing token or a full rate limit with an
	// error status, not a failed connection: that's not sent either.
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		if msg := strings.TrimSpace(string(body)); msg != "" {
			return fmt.Errorf("ntfy returned status %d: %s", resp.StatusCode, msg)
		}
		return fmt.Errorf("ntfy returned status %d", resp.StatusCode)
	}
	return nil
}

func notifyError(msg string) {
	if conf().NtfyURL == "" {
		return
	}
	go func() {
		if err := sendNtfy("Controllarr error", msg); err != nil {
			log.Printf(colorRed+"ntfy: ERROR sending error notification — %v"+colorReset, err)
		}
	}()
}

// notifyRecovered sends the recovery counterpart to a prior notifyError, so
// an alerted-on failure doesn't leave the user wondering if it's still down.
func notifyRecovered(msg string) {
	if conf().NtfyURL == "" {
		return
	}
	go func() {
		if err := sendNtfy("Controllarr recovered", msg); err != nil {
			log.Printf(colorRed+"ntfy: ERROR sending recovery notification — %v"+colorReset, err)
		}
	}()
}
