package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGenerateSelfSignedCert(t *testing.T) {
	certPEM, keyPEM, err := generateSelfSignedCert()
	if err != nil {
		t.Fatalf("generateSelfSignedCert failed: %v", err)
	}

	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Fatalf("generated cert/key don't pair up: %v", err)
	}

	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("no PEM block found in generated cert")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("failed to parse generated cert: %v", err)
	}
	if time.Now().After(cert.NotAfter) {
		t.Fatal("generated cert is already expired")
	}
	if cert.NotAfter.Before(time.Now().AddDate(1, 0, 0)) {
		t.Error("expected a long-lived cert, got one expiring within a year")
	}
}

func TestLoadOrGenerateCert_GeneratesWhenMissing(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")

	certPEM, keyPEM, err := loadOrGenerateCert(certPath, keyPath)
	if err != nil {
		t.Fatalf("loadOrGenerateCert failed: %v", err)
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Fatalf("generated cert/key don't pair up: %v", err)
	}
	if _, err := os.Stat(certPath); err != nil {
		t.Errorf("expected cert to be persisted at %s: %v", certPath, err)
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Errorf("expected key to be persisted at %s: %v", keyPath, err)
	}
}

func TestLoadOrGenerateCert_ReusesExisting(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")

	firstCert, firstKey, err := loadOrGenerateCert(certPath, keyPath)
	if err != nil {
		t.Fatalf("first loadOrGenerateCert failed: %v", err)
	}

	secondCert, secondKey, err := loadOrGenerateCert(certPath, keyPath)
	if err != nil {
		t.Fatalf("second loadOrGenerateCert failed: %v", err)
	}

	if string(firstCert) != string(secondCert) || string(firstKey) != string(secondKey) {
		t.Error("expected existing cert/key to be reused rather than regenerated")
	}
}
