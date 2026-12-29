package httpseam

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed" // for node.cjs
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var quiet = log.New(io.Discard, "", 0)

// CA signs certificates for the hosts an app calls, so its HTTPS calls can be read.
// It is made fresh for each run and trusted only by the app under test, through its
// environment. The private key stays in memory, and the system's own list of trusted
// certificates is never changed.
type CA struct {
	cert *x509.Certificate
	der  []byte
	key  *ecdsa.PrivateKey

	mu    sync.Mutex
	hosts map[string]*tls.Certificate
}

// NewCA makes a CA that is valid for a day.
func NewCA() (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl, err := template("PreScale local test CA")
	if err != nil {
		return nil, err
	}
	tmpl.IsCA, tmpl.BasicConstraintsValid = true, true
	tmpl.KeyUsage = x509.KeyUsageCertSign
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	return &CA{cert: cert, der: der, key: key, hosts: map[string]*tls.Certificate{}}, err
}

func template(name string) (*x509.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
	}, nil
}

// config returns TLS settings for a tunnel to target ("host:port").
func (c *CA) config(target string) *tls.Config {
	fallback, _, err := net.SplitHostPort(target)
	if err != nil {
		fallback = target
	}
	return &tls.Config{
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if hello.ServerName != "" {
				return c.certificate(hello.ServerName)
			}
			return c.certificate(fallback) // clients leave the name out for IP addresses
		},
	}
}

func (c *CA) certificate(host string) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cert := c.hosts[host]; cert != nil {
		return cert, nil
	}
	tmpl, err := template(host)
	if err != nil {
		return nil, err
	}
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, c.key.Public(), c.key)
	if err != nil {
		return nil, err
	}
	cert := &tls.Certificate{Certificate: [][]byte{der, c.der}, PrivateKey: c.key}
	c.hosts[host] = cert
	return cert, nil
}

// PEM returns the CA's certificate, without its key.
func (c *CA) PEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.der})
}

// systemBundles are where Linux and macOS keep trusted certificates. Windows has no such
// file. Clients there ask the system themselves, and copying its list to a file made each
// HTTPS call of a Python app take 100 ms longer.
var systemBundles = []string{
	"/etc/ssl/certs/ca-certificates.crt", // Debian, Ubuntu, Arch, Alpine
	"/etc/pki/tls/certs/ca-bundle.crt",   // Fedora, RHEL
	"/etc/ssl/ca-bundle.pem",             // openSUSE
	"/etc/ssl/cert.pem",                  // macOS, Alpine
}

// WriteBundle writes a file to dir that trusts this CA and everything the system
// trusts, and returns its path. The settings that point an app at a bundle replace
// the system's list, so it has to hold both.
func (c *CA) WriteBundle(dir string) (string, error) {
	bundle := c.PEM()
	for _, path := range systemBundles {
		system, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		bundle = append(bundle, system...)
		break
	}
	path := filepath.Join(dir, "prescale-ca.pem")
	return path, os.WriteFile(path, bundle, 0o600)
}

//go:embed node.cjs
var nodeHook []byte

// Env returns the settings that send an app's outside calls through the proxy. The files
// they point to are written to dir.
//
// They cover Node, curl, Ruby, and most Python and Go clients. A client can still be told
// to ignore them, as Python's aiohttp does by default. Two more gaps are known: Go apps
// never use a proxy for localhost, and on macOS and Windows they ignore SSL_CERT_FILE.
func (p *Proxy) Env(dir string) ([]string, error) {
	bundle, err := p.ca.WriteBundle(dir)
	if err != nil {
		return nil, err
	}
	hook := filepath.Join(dir, "prescale-node.cjs")
	if err := os.WriteFile(hook, nodeHook, 0o600); err != nil {
		return nil, err
	}
	_, direct, err := net.SplitHostPort(p.direct.Addr().String())
	if err != nil {
		return nil, err
	}
	proxyURL := p.URL()
	return []string{
		"HTTP_PROXY=" + proxyURL, "http_proxy=" + proxyURL,
		"HTTPS_PROXY=" + proxyURL, "https_proxy=" + proxyURL,
		"NO_PROXY=", "no_proxy=",
		"NODE_USE_ENV_PROXY=1", // helps when a start script replaces NODE_OPTIONS
		"NODE_OPTIONS=" + strings.TrimSpace(fmt.Sprintf("--require=%q %s", hook, os.Getenv("NODE_OPTIONS"))),
		"PRESCALE_DIRECT_PORT=" + direct,
		"NODE_EXTRA_CA_CERTS=" + bundle,
		"SSL_CERT_FILE=" + bundle,
		"REQUESTS_CA_BUNDLE=" + bundle,
		"CURL_CA_BUNDLE=" + bundle,
		"AWS_CA_BUNDLE=" + bundle,
	}, nil
}
