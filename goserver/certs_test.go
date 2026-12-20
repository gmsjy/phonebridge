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

func TestCertManagerReturnsLoadableCertificate(t *testing.T) {
	manager, err := newCertManager(t.TempDir(), "192.0.2.50")
	if err != nil {
		t.Fatal(err)
	}
	cert, err := manager.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cert == nil || len(cert.Certificate) == 0 {
		t.Fatal("certificate manager returned an empty certificate")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"192.0.2.50", "localhost", "127.0.0.1"} {
		if err := leaf.VerifyHostname(name); err != nil {
			t.Fatalf("certificate lacks %s: %v", name, err)
		}
	}
	if err := manager.refresh(); err != nil {
		t.Fatalf("refresh() error = %v", err)
	}
	refreshed, err := manager.GetCertificate(nil)
	if err != nil || refreshed == nil {
		t.Fatalf("GetCertificate() after refresh = %v, %v", refreshed, err)
	}
}
