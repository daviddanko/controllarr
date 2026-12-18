package main

import (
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
	resp.Body.Close()
	return nil
}

func notifyError(msg string) {
	if conf().NtfyURL == "" {
		return
	}
	go func() {
		if err := sendNtfy("controllarr error", msg); err != nil {
			log.Printf(colorRed+"ntfy: ERROR sending error notification: %v"+colorReset, err)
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
		if err := sendNtfy("controllarr recovered", msg); err != nil {
			log.Printf(colorRed+"ntfy: ERROR sending recovery notification: %v"+colorReset, err)
		}
	}()
}
