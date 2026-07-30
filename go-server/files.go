package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func listCxdlpFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(strings.ToLower(e.Name()), ".cxdlp") {
			files = append(files, e.Name())
		}
	}
	if files == nil {
		files = []string{}
	}
	return files, nil
}

func handleUsbFiles(w http.ResponseWriter, r *http.Request) {
	files, err := listCxdlpFiles(usbPath)
	if err != nil {
		writeJSONError(w, 500, err.Error())
		return
	}
	writeJSON(w, files)
}

func handleUdiskFiles(w http.ResponseWriter, r *http.Request) {
	files, err := listCxdlpFiles(internalPath)
	if err != nil {
		writeJSONError(w, 500, err.Error())
		return
	}
	writeJSON(w, files)
}

// validFilename rejects anything that could escape the target directory or
// isn't a plain filename - used for every filename that comes from a client.
func validFilename(name string) bool {
	return name != "" &&
		!strings.Contains(name, "/") &&
		!strings.Contains(name, "\\") &&
		!strings.Contains(name, "..")
}

func resolveLocationDir(location string) (string, bool) {
	switch location {
	case "usb":
		return usbPath, true
	case "udisk":
		return internalPath, true
	default:
		return "", false
	}
}

type loadFileRequest struct {
	Filename string `json:"filename"`
}

func handleLoadFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, "method not allowed")
		return
	}

	var req loadFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, 400, "invalid request body")
		return
	}

	if !validFilename(req.Filename) {
		writeJSONError(w, 400, "invalid filename")
		return
	}

	srcPath := filepath.Join(usbPath, req.Filename)
	dstPath := filepath.Join(internalPath, req.Filename)

	if _, err := os.Stat(srcPath); err != nil {
		writeJSONError(w, 404, "source file not found on USB drive")
		return
	}

	existing, err := listCxdlpFiles(internalPath)
	if err != nil {
		writeJSONError(w, 500, "failed to list existing files: "+err.Error())
		return
	}

	// No-op fast path: the requested file is already the only thing loaded,
	// so there's nothing to delete/copy - and nothing worth querying print
	// status over either, since we're not about to touch any files.
	if len(existing) == 1 && existing[0] == req.Filename {
		writeJSON(w, map[string]string{"status": "ok", "filename": req.Filename})
		return
	}

	// Best-effort safety backstop: if we can confirm a print is actively
	// running, refuse to blow away the internal storage it's reading from.
	// If the printer's status can't be reached, fail open rather than
	// blocking file swaps over a transient WS hiccup - see plan notes.
	if status, err := queryPrintStatus(); err == nil && isActivePrintStatus(status.PrintStatus) {
		writeJSONError(w, 409, "cannot load a new file while a print is active ("+status.PrintStatus+")")
		return
	}

	for _, name := range existing {
		// If this file only ever lived on internal storage (e.g. it landed
		// via native upload, bypassing the USB drive entirely), back it up
		// to the USB drive before evicting it - otherwise loading a
		// different file permanently destroys it with no copy anywhere.
		if err := backupToUsbIfMissing(name); err != nil {
			log.Printf("warning: failed to back up %s to USB drive before eviction: %v", name, err)
		}
		if err := os.Remove(filepath.Join(internalPath, name)); err != nil {
			log.Printf("warning: failed to remove %s: %v", name, err)
		}
	}

	if err := copyFile(srcPath, dstPath); err != nil {
		writeJSONError(w, 500, "copy failed: "+err.Error())
		return
	}

	writeJSON(w, map[string]string{"status": "ok", "filename": req.Filename})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	if err != nil {
		return err
	}
	return out.Sync()
}

// copyFileIfMissing copies srcPath to dstPath unless dstPath already exists,
// in which case it's a no-op. The one shared primitive behind both
// backupToUsbIfMissing (handleLoadFile's eviction safety net) and
// handleCopyFile (the explicit API) - one place that knows how to copy a
// file between locations without clobbering an existing copy.
func copyFileIfMissing(srcPath, dstPath string) (copied bool, err error) {
	if _, err := os.Stat(dstPath); err == nil {
		return false, nil
	}
	if err := copyFile(srcPath, dstPath); err != nil {
		return false, err
	}
	return true, nil
}

// backupToUsbIfMissing preserves name on the USB drive before handleLoadFile
// evicts it from internal storage - expresses the specific intent ("back
// this up") at the call site, while delegating to the generic primitive.
func backupToUsbIfMissing(name string) error {
	_, err := copyFileIfMissing(filepath.Join(internalPath, name), filepath.Join(usbPath, name))
	return err
}

type copyFileRequest struct {
	Filename     string `json:"filename"`
	FromLocation string `json:"fromLocation"`
	ToLocation   string `json:"toLocation"`
}

func handleCopyFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, "method not allowed")
		return
	}

	var req copyFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, 400, "invalid request body")
		return
	}

	if !validFilename(req.Filename) {
		writeJSONError(w, 400, "invalid filename")
		return
	}

	fromDir, ok := resolveLocationDir(req.FromLocation)
	if !ok {
		writeJSONError(w, 400, `invalid fromLocation - must be "usb" or "udisk"`)
		return
	}
	toDir, ok := resolveLocationDir(req.ToLocation)
	if !ok {
		writeJSONError(w, 400, `invalid toLocation - must be "usb" or "udisk"`)
		return
	}

	srcPath := filepath.Join(fromDir, req.Filename)
	if _, err := os.Stat(srcPath); err != nil {
		writeJSONError(w, 404, "file not found")
		return
	}

	copied, err := copyFileIfMissing(srcPath, filepath.Join(toDir, req.Filename))
	if err != nil {
		writeJSONError(w, 500, "copy failed: "+err.Error())
		return
	}

	writeJSON(w, map[string]interface{}{"status": "ok", "copied": copied})
}

type deleteFileRequest struct {
	Filename string `json:"filename"`
	Location string `json:"location"`
}

func handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, "method not allowed")
		return
	}

	var req deleteFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, 400, "invalid request body")
		return
	}

	if !validFilename(req.Filename) {
		writeJSONError(w, 400, "invalid filename")
		return
	}

	dir, ok := resolveLocationDir(req.Location)
	if !ok {
		writeJSONError(w, 400, `invalid location - must be "usb" or "udisk"`)
		return
	}

	// Only the internal copy can be the one actively feeding a print - the
	// USB source drive is never read from mid-print.
	if req.Location == "udisk" && isActivePrintFile(req.Filename) {
		writeJSONError(w, 409, "cannot delete the file currently being printed")
		return
	}

	path := filepath.Join(dir, req.Filename)
	if _, err := os.Stat(path); err != nil {
		writeJSONError(w, 404, "file not found")
		return
	}

	if err := os.Remove(path); err != nil {
		writeJSONError(w, 500, "delete failed: "+err.Error())
		return
	}

	writeJSON(w, map[string]string{"status": "ok"})
}

type renameFileRequest struct {
	Filename    string `json:"filename"`
	NewFilename string `json:"newFilename"`
	Location    string `json:"location"`
}

func handleRenameFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, "method not allowed")
		return
	}

	var req renameFileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, 400, "invalid request body")
		return
	}

	if !validFilename(req.Filename) || !validFilename(req.NewFilename) {
		writeJSONError(w, 400, "invalid filename")
		return
	}

	dir, ok := resolveLocationDir(req.Location)
	if !ok {
		writeJSONError(w, 400, `invalid location - must be "usb" or "udisk"`)
		return
	}

	if req.Location == "udisk" && isActivePrintFile(req.Filename) {
		writeJSONError(w, 409, "cannot rename the file currently being printed")
		return
	}

	newName := req.NewFilename
	if !strings.HasSuffix(strings.ToLower(newName), ".cxdlp") {
		newName += ".cxdlp"
	}

	srcPath := filepath.Join(dir, req.Filename)
	dstPath := filepath.Join(dir, newName)

	if _, err := os.Stat(srcPath); err != nil {
		writeJSONError(w, 404, "file not found")
		return
	}
	if _, err := os.Stat(dstPath); err == nil {
		writeJSONError(w, 409, "a file with that name already exists")
		return
	}

	if err := os.Rename(srcPath, dstPath); err != nil {
		writeJSONError(w, 500, "rename failed: "+err.Error())
		return
	}

	writeJSON(w, map[string]string{"status": "ok", "filename": newName})
}
