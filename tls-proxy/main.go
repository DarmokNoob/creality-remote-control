// tls-proxy terminates TLS in front of halot-server, which only ever
// speaks plain HTTP. Kept as a separate binary rather than folded into
// halot-server itself - one process per concern, and this one can be
// dropped or replaced (e.g. with a real reverse proxy) without touching
// the application server at all.
package main

import (
	"crypto/tls"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
)

const (
	listenAddr = ":443"
	backendURL = "http://127.0.0.1:8082"
	tlsDir     = "/mnt/UDISK/halot-remote-control/tls"
)

func main() {
	if err := os.MkdirAll(tlsDir, 0755); err != nil {
		log.Fatalf("failed to create TLS directory %s: %v", tlsDir, err)
	}
	certPath := filepath.Join(tlsDir, "cert.pem")
	keyPath := filepath.Join(tlsDir, "key.pem")

	certPEM, keyPEM, err := loadOrGenerateCert(certPath, keyPath)
	if err != nil {
		log.Fatalf("failed to load or generate TLS certificate: %v", err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		log.Fatalf("failed to parse TLS certificate/key at %s / %s: %v", certPath, keyPath, err)
	}

	backend, err := url.Parse(backendURL)
	if err != nil {
		log.Fatalf("invalid backend URL %q: %v", backendURL, err)
	}
	proxy := httputil.NewSingleHostReverseProxy(backend)

	listener, err := tls.Listen("tcp", listenAddr, &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		log.Fatalf("failed to listen on %s: %v", listenAddr, err)
	}

	log.Printf("tls-proxy listening on %s, forwarding to %s (cert: %s)", listenAddr, backendURL, certPath)
	log.Fatal(http.Serve(listener, proxy))
}
