// Package testcert выпускает временные CA и leaf-сертификаты для проверок
// внутреннего mTLS. Пакет не используется производственным кодом.
package testcert

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// CA — временный удостоверяющий центр.
type CA struct {
	Certificate *x509.Certificate
	Key         ed25519.PrivateKey
	PEM         []byte
}

// NewCA создаёт самоподписанный CA.
func NewCA(name string) (*CA, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		return nil, err
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &CA{
		Certificate: certificate,
		Key:         private,
		PEM:         pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
	}, nil
}

// LeafOptions задаёт содержимое leaf-сертификата.
type LeafOptions struct {
	CommonName     string
	Service        string
	DNSNames       []string
	NotBefore      time.Time
	NotAfter       time.Time
	Client         bool
	OmitServiceURI bool
	AdditionalURIs []*url.URL
}

// Issue выпускает leaf-сертификат и его PKCS#8 ключ в PEM.
func (ca *CA) Issue(options LeafOptions) ([]byte, []byte, error) {
	if options.Service == "" {
		return nil, nil, fmt.Errorf("testcert: service is required")
	}
	if options.NotBefore.IsZero() {
		options.NotBefore = time.Now().Add(-time.Hour)
	}
	if options.NotAfter.IsZero() {
		options.NotAfter = time.Now().Add(24 * time.Hour)
	}

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}

	usage := []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	if options.Client {
		usage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: options.CommonName},
		NotBefore:    options.NotBefore,
		NotAfter:     options.NotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  usage,
		DNSNames:     options.DNSNames,
	}
	if !options.OmitServiceURI {
		template.URIs = append(template.URIs, serviceURI(options.Service))
	}
	template.URIs = append(template.URIs, options.AdditionalURIs...)

	der, err := x509.CreateCertificate(rand.Reader, template, ca.Certificate, public, ca.Key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

// WritePair сохраняет сертификат и ключ в каталоге и возвращает их пути.
func WritePair(directory, prefix string, certificatePEM, keyPEM []byte) (string, string, error) {
	certPath := filepath.Join(directory, prefix+".pem")
	keyPath := filepath.Join(directory, prefix+".key")
	if err := os.WriteFile(certPath, certificatePEM, 0o600); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return "", "", err
	}
	return certPath, keyPath, nil
}

// Bundle объединяет PEM-сертификаты в один trust bundle.
func Bundle(certificates ...[]byte) []byte {
	var bundle []byte
	for _, certificate := range certificates {
		bundle = append(bundle, certificate...)
	}
	return bundle
}

func serviceURI(service string) *url.URL {
	return &url.URL{Scheme: "urn", Opaque: "molotalk:service:" + service}
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, err
	}
	return serial, nil
}
