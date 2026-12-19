package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// lanIPs returns all active non-loopback IPv4 addresses on this machine.
func lanIPs() []net.IP {
	var out []net.IP
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() {
				continue
			}
			out = append(out, ip4)
		}
	}
	return out
}

// primaryLANIP returns the IPv4 address used for the default route.
func primaryLANIP() string {
	if conn, err := net.DialTimeout("udp4", "8.8.8.8:80", 800*time.Millisecond); err == nil {
		defer conn.Close()
		if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok && addr.IP.To4() != nil && !addr.IP.IsUnspecified() {
			return addr.IP.String()
		}
	}
	for _, ip := range lanIPs() {
		if ip.IsPrivate() {
			return ip.String()
		}
	}
	if ips := lanIPs(); len(ips) > 0 {
		return ips[0].String()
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
	return true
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
