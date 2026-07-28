package main

import (
	"net/http"
	"os/exec"
	"time"
)

func handleReboot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, "method not allowed")
		return
	}

	writeJSON(w, map[string]string{"status": "rebooting"})

	// Give the HTTP response time to actually flush to the client before
	// the reboot kills this process.
	go func() {
		time.Sleep(500 * time.Millisecond)
		exec.Command("reboot").Run()
	}()
}
