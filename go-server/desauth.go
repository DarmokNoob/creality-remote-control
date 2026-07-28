package main

import (
	"crypto/des"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"strings"
)

// The printer's local-network password (set on the touchscreen, under
// Settings) is not something halot-server can know on its own - the WebUI's
// password field is the actual source of truth. Rather than hardcoding it
// (which would go stale the moment someone changes it on the printer) or
// requiring a recompile to update, the browser POSTs whatever's in that
// field to /api/config every time it connects, and it's persisted here so
// halot-server's own status polls/guards keep using the current value even
// across restarts, and even for callers other than the browser (e.g. a
// future Home Assistant poll of /api/status).
const accessConfigFile = "/mnt/UDISK/halot-remote-control/access.cfg"

// defaultPrinterPassword is only used before anything has ever been synced
// via /api/config (i.e. the very first run) - "0" was this project's
// original default when it was first built.
const defaultPrinterPassword = "0"

func currentPrinterPassword() string {
	data, err := os.ReadFile(accessConfigFile)
	if err != nil {
		return defaultPrinterPassword
	}
	if pw := strings.TrimSpace(string(data)); pw != "" {
		return pw
	}
	return defaultPrinterPassword
}

func handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, map[string]string{"password": currentPrinterPassword()})

	case http.MethodPost:
		var req struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, 400, "invalid request body")
			return
		}
		if req.Password == "" {
			writeJSONError(w, 400, "password cannot be empty")
			return
		}
		if err := os.WriteFile(accessConfigFile, []byte(req.Password), 0600); err != nil {
			writeJSONError(w, 500, "failed to save password: "+err.Error())
			return
		}
		writeJSON(w, map[string]string{"status": "ok"})

	default:
		writeJSONError(w, 405, "method not allowed")
	}
}

// desKeyASCII is the ASCII decode of the hex key CryptoJS.enc.Hex.parse
// hardcodes in index.html's passToToken(): 6138356539643638.
const desKeyASCII = "a85e9d68"

// desToken replicates passToToken() from index.html: PKCS7-pad the password
// to a DES block boundary, DES-ECB-encrypt it with the fixed key above, and
// base64-encode the result. Go's crypto/cipher deliberately has no ECB mode,
// so it's implemented directly by encrypting each 8-byte block independently.
func desToken(password string) (string, error) {
	block, err := des.NewCipher([]byte(desKeyASCII))
	if err != nil {
		return "", err
	}

	padded := pkcs7Pad([]byte(password), block.BlockSize())
	encrypted := make([]byte, len(padded))
	for i := 0; i < len(padded); i += block.BlockSize() {
		block.Encrypt(encrypted[i:i+block.BlockSize()], padded[i:i+block.BlockSize()])
	}

	return base64.StdEncoding.EncodeToString(encrypted), nil
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padLen := blockSize - len(data)%blockSize
	padded := make([]byte, len(data)+padLen)
	copy(padded, data)
	for i := len(data); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}
	return padded
}
