package main

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"testing"
)

func TestEnsureCertCreatesAndReusesSAN(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, err := ensureCert(dir, "192.0.2.50")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatal("certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := cert.VerifyHostname("192.0.2.50"); err != nil {
		t.Fatalf("certificate lacks requested SAN: %v", err)
	}
	if err := cert.VerifyHostname("localhost"); err != nil {
		t.Fatalf("certificate lacks localhost SAN: %v", err)
	}

	before, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ensureCert(dir, "192.0.2.50"); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("valid certificate was regenerated")
	}
}
