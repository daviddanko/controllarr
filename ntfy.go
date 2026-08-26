package main

import (
	"log"
	"net/http"
	"strings"
)

func sendNtfy(title, message string) error {
	req, err := http.NewRequest("POST", cfg.NtfyURL, strings.NewReader(message))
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
	if cfg.NtfyURL == "" {
		return
	}
	go func() {
		if err := sendNtfy("controllarr error", msg); err != nil {
			log.Printf(colorRed+"ntfy: ERROR sending error notification: %v"+colorReset, err)
		}
	}()
}
