package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// lanIPs returns all active non-loopback IPv4 addresses on this machine.
func lanIPs() []net.IP {
	addrs := listNetworkAddresses()
	out := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if ip := net.ParseIP(addr.IP).To4(); ip != nil {
			out = append(out, ip)
		}
	}
	return out
}

// primaryLANIP returns the IPv4 address used for the default route.
func primaryLANIP() string {
	if addrs := networkAddresses(""); len(addrs) > 0 {
		return addrs[0].IP
	}
	return "127.0.0.1"
}

func certStillValid(certPath, keyPath, host string) bool {
	if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
		return false
	}
	data, err := os.ReadFile(certPath)
	if err != nil {
		return false
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false
	}
	if !time.Now().Before(cert.NotAfter) {
		return false
	}
	for _, name := range []string{host, "localhost", "127.0.0.1"} {
		if name != "" && cert.VerifyHostname(name) != nil {
			return false
		}
	}
	for _, ip := range lanIPs() {
		if cert.VerifyHostname(ip.String()) != nil {
			return false
		}
	}
	return true
}

// certManager keeps the HTTPS certificate in sync with network interfaces.
// USB tethering can appear after startup, so the SAN list must be refreshed at
// runtime rather than only when the process starts.
type certManager struct {
	mu     sync.RWMutex
	dir    string
	host   string
	cert   *tls.Certificate
	serial []byte
}

func newCertManager(dir, host string) (*certManager, error) {
	manager := &certManager{dir: dir, host: host}
	if err := manager.refresh(); err != nil {
		return nil, err
	}
	return manager, nil
}

func (m *certManager) refresh() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	certPath, keyPath, err := ensureCert(m.dir, m.host)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(certPath)
	if err != nil {
		return err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return fmt.Errorf("证书不是 PEM 格式")
	}
	parsed, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return err
	}
	serial := parsed.SerialNumber.Bytes()
	if m.cert != nil && bytes.Equal(m.serial, serial) {
		return nil
	}
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return err
	}
	m.cert = &cert
	m.serial = append([]byte(nil), serial...)
	return nil
}

func (m *certManager) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cert == nil {
		return nil, fmt.Errorf("证书尚未准备好")
	}
	return m.cert, nil
}

func (m *certManager) watch(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := m.refresh(); err != nil {
				log.Printf("刷新 HTTPS 证书失败：%v", err)
			}
		}
	}
}

// ensureCert creates or reuses a self-signed certificate with SAN entries for
// localhost, loopback, the selected host and all current LAN IPv4 addresses.
func ensureCert(certDir, host string) (string, string, error) {
	if host == "" {
		host = primaryLANIP()
	}
	if err := os.MkdirAll(certDir, 0o755); err != nil {
		return "", "", err
	}
	certPath := filepath.Join(certDir, "cert.pem")
	keyPath := filepath.Join(certDir, "key.pem")
	if certStillValid(certPath, keyPath, host) {
		return certPath, keyPath, nil
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", err
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return "", "", err
	}

	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Country:      []string{"CN"},
			Organization: []string{"PhoneAudioBridge"},
			CommonName:   host,
		},
		NotBefore:             now.Add(-24 * time.Hour),
		NotAfter:              now.Add(825 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		DNSNames:              []string{"localhost"},
	}

	seenIP := map[string]bool{"127.0.0.1": true}
	tmpl.IPAddresses = append(tmpl.IPAddresses, net.ParseIP("127.0.0.1").To4())
	addIP := func(ip net.IP) {
		ip4 := ip.To4()
		if ip4 == nil || seenIP[ip4.String()] {
			return
		}
		seenIP[ip4.String()] = true
		tmpl.IPAddresses = append(tmpl.IPAddresses, ip4)
	}
	if ip := net.ParseIP(host); ip != nil {
		addIP(ip)
	} else if strings.TrimSpace(host) != "" {
		tmpl.DNSNames = append(tmpl.DNSNames, host)
	}
	for _, ip := range lanIPs() {
		addIP(ip)
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return "", "", err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return "", "", fmt.Errorf("write cert: %w", err)
	}
	return certPath, keyPath, nil
}
