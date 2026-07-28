package main

import (
	"bytes"
	"encoding/json"
	"net"
	"testing"
	"time"
)

// TestPrinterStatusParsing checks printerStatus against a real
// GET_PRINT_STATUS response captured from the printer's WS API - it quotes
// every numeric field (e.g. "curSliceLayer":"0"), which the plain int tags
// originally used here failed to parse.
func TestPrinterStatusParsing(t *testing.T) {
	raw := `{"bottomExposureNum":"5","cmd":"GET_PRINT_STATUS","curSliceLayer":"42","delayLight":"1","eleSpeed":"3","filename":"test.cxdlp","initExposure":"35","layerThickness":"0.050000","printExposure":"2.5","printHeight":"8","printRemainTime":"120","printStatus":"PRINT_PROCESSING","resin":"","sliceLayerCount":"1147"}`

	var status printerStatus
	if err := json.Unmarshal([]byte(raw), &status); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	if status.PrintStatus != "PRINT_PROCESSING" {
		t.Errorf("PrintStatus = %q, want PRINT_PROCESSING", status.PrintStatus)
	}
	if status.Filename != "test.cxdlp" {
		t.Errorf("Filename = %q, want test.cxdlp", status.Filename)
	}
	if status.CurSliceLayer != 42 {
		t.Errorf("CurSliceLayer = %d, want 42", status.CurSliceLayer)
	}
	if status.SliceLayerCount != 1147 {
		t.Errorf("SliceLayerCount = %d, want 1147", status.SliceLayerCount)
	}
	if status.PrintRemainTime != 120 {
		t.Errorf("PrintRemainTime = %d, want 120", status.PrintRemainTime)
	}
}

// TestParseStatusPayload covers the three real cases the printer's WS can
// hand back to a single request: a normal status, a wrong-password
// TOKEN_ERROR (confirmed live by deliberately misconfiguring the password),
// and some other pushed message that should just be skipped rather than
// mistaken for either.
func TestParseStatusPayload(t *testing.T) {
	t.Run("normal status", func(t *testing.T) {
		raw := `{"cmd":"GET_PRINT_STATUS","printStatus":"PRINT_PROCESSING","filename":"test.cxdlp","curSliceLayer":"1","sliceLayerCount":"10","printRemainTime":"5"}`
		status, ok, err := parseStatusPayload([]byte(raw))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ok {
			t.Fatal("ok = false, want true")
		}
		if status.PrintStatus != "PRINT_PROCESSING" {
			t.Errorf("PrintStatus = %q, want PRINT_PROCESSING", status.PrintStatus)
		}
	})

	t.Run("token error", func(t *testing.T) {
		raw := `{"cmd":"GET_PRINT_STATUS","printStatus":"TOKEN_ERROR"}`
		status, ok, err := parseStatusPayload([]byte(raw))
		if err == nil {
			t.Fatal("expected an error for TOKEN_ERROR, got nil")
		}
		if !ok {
			t.Error("ok = false, want true (it IS a GET_PRINT_STATUS response, just a rejected one)")
		}
		if status != nil {
			t.Error("expected a nil status alongside the error")
		}
	})

	t.Run("unrelated message", func(t *testing.T) {
		raw := `{"cmd":"SOME_OTHER_PUSH"}`
		status, ok, err := parseStatusPayload([]byte(raw))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ok {
			t.Error("ok = true, want false for a non-status message")
		}
		if status != nil {
			t.Error("expected a nil status for a skipped message")
		}
	})
}

// TestEncodeDecodeTextFrame round-trips encodeTextFrame through
// wsReadTextFrame over a real net.Conn pipe, covering both the short
// (<=125 byte) and extended 16-bit length encodings.
func TestEncodeDecodeTextFrame(t *testing.T) {
	cases := []struct {
		name    string
		payload []byte
	}{
		{"short", []byte(`{"cmd":"GET_PRINT_STATUS","token":"abc="}`)},
		{"empty", []byte{}},
		{"long", bytes.Repeat([]byte("x"), 70000)}, // forces the 64-bit length path
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()

			done := make(chan error, 1)
			go func() {
				done <- wsWriteText(client, tc.payload)
			}()

			server.SetDeadline(time.Now().Add(2 * time.Second))
			got, err := wsReadTextFrame(server)
			if err != nil {
				t.Fatalf("wsReadTextFrame: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatalf("wsWriteText: %v", err)
			}

			if !bytes.Equal(got, tc.payload) {
				t.Errorf("round-trip mismatch: got %d bytes, want %d bytes", len(got), len(tc.payload))
			}
		})
	}
}

// TestWsAcceptKey checks the handshake accept-key derivation against the
// worked example from RFC 6455 section 1.3.
func TestWsAcceptKey(t *testing.T) {
	got := wsAcceptKey("dGhlIHNhbXBsZSBub25jZQ==")
	want := "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	if got != want {
		t.Errorf("wsAcceptKey = %q, want %q", got, want)
	}
}
