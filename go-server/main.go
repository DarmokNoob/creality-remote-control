package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
)

const (
	usbPath      = "/mnt/exUDISK"
	internalPath = "/mnt/UDISK"
	staticDir    = "/mnt/UDISK/halot-remote-control/www-ui"
	listenAddr   = ":8082"
)

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func main() {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/usb-files", handleUsbFiles)
	mux.HandleFunc("/api/udisk-files", handleUdiskFiles)
	mux.HandleFunc("/api/load-file", handleLoadFile)
	mux.HandleFunc("/api/delete-file", handleDeleteFile)
	mux.HandleFunc("/api/rename-file", handleRenameFile)
	mux.HandleFunc("/api/copy-file", handleCopyFile)
	mux.HandleFunc("/api/thumbnail", handleThumbnail)
	mux.HandleFunc("/api/reboot", handleReboot)
	mux.HandleFunc("/api/status", handleStatus)
	mux.HandleFunc("/api/config", handleConfig)

	fs := http.FileServer(http.Dir(staticDir))
	mux.Handle("/", fs)

	fmt.Printf("halot-server listening on %s, serving static from %s\n", listenAddr, staticDir)
	log.Fatal(http.ListenAndServe(listenAddr, mux))
}
