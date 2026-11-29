package internalrpc

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

// ServerTLSConfig собирает серверную конфигурацию с обязательным клиентским
// сертификатом внутреннего CA и проверкой сервисного URI SAN.
func (s Settings) ServerTLSConfig() (*tls.Config, error) {
	if !s.Enabled {
		return nil, ErrDisabled
	}
	if s.ServerCertFile == "" || s.ServerKeyFile == "" || s.ClientCAFile == "" {
		return nil, fmt.Errorf("%w: server certificate, key and client CA are required", ErrIncompleteConfig)
	}

	certificate, err := tls.LoadX509KeyPair(s.ServerCertFile, s.ServerKeyFile)
	if err != nil {
		return nil, errors.New("internalrpc: server certificate and key are not a valid pair")
	}
	pool, err := loadCertPool(s.ClientCAFile)
	if err != nil {
		return nil, err
	}

	return &tls.Config{
		Certificates: []tls.Certificate{certificate},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
		MinVersion:   tls.VersionTLS12,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("internalrpc: client certificate is missing")
			}
			if _, err := ServiceFromCertificate(state.PeerCertificates[0]); err != nil {
				return err
			}
			return nil
		},
	}, nil
}

// ClientTLSConfig собирает клиентскую конфигурацию: собственный сертификат,
// доверенный CA сервера, DNS-имя и ожидаемую сервисную идентичность.
func (s Settings) ClientTLSConfig(serverName string) (*tls.Config, error) {
	if !s.Enabled {
		return nil, ErrDisabled
	}
	if s.ClientCertFile == "" || s.ClientKeyFile == "" || s.ServerCAFile == "" {
		return nil, fmt.Errorf("%w: client certificate, key and server CA are required", ErrIncompleteConfig)
	}
	if !s.ExpectedService.Known() {
		return nil, fmt.Errorf("%w: %s is required", ErrIncompleteConfig, ExpectedServiceVariable)
	}

	certificate, err := tls.LoadX509KeyPair(s.ClientCertFile, s.ClientKeyFile)
	if err != nil {
		return nil, errors.New("internalrpc: client certificate and key are not a valid pair")
	}
	pool, err := loadCertPool(s.ServerCAFile)
	if err != nil {
		return nil, err
	}
	expected := s.ExpectedService

	return &tls.Config{
		Certificates: []tls.Certificate{certificate},
		RootCAs:      pool,
		ServerName:   serverName,
		MinVersion:   tls.VersionTLS12,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 {
				return errors.New("internalrpc: server certificate is not verified")
			}
			service, err := ServiceFromCertificate(state.PeerCertificates[0])
			if err != nil {
				return err
			}
			if service != expected {
				return fmt.Errorf("internalrpc: server identity %q does not match expected %q", service, expected)
			}
			return nil
		},
	}, nil
}

func loadCertPool(path string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("internalrpc: trusted CA file cannot be read")
	}
	if len(pem) == 0 {
		return nil, errors.New("internalrpc: trusted CA file is empty")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("internalrpc: trusted CA file contains no certificates")
	}
	return pool, nil
}
