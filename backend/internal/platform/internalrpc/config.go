// Package internalrpc защищает внутренние Connect RPC взаимной проверкой TLS,
// сервисной идентичностью и политикой разрешённых процедур.
package internalrpc

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Переменные окружения внутреннего контура.
const (
	EnabledVariable         = "INTERNAL_RPC_ENABLED"
	AddrVariable            = "INTERNAL_RPC_ADDR"
	ServerCertVariable      = "INTERNAL_RPC_SERVER_CERT_FILE"
	ServerKeyVariable       = "INTERNAL_RPC_SERVER_KEY_FILE"
	ClientCAVariable        = "INTERNAL_RPC_CLIENT_CA_FILE"
	ClientCertVariable      = "INTERNAL_RPC_CLIENT_CERT_FILE"
	ClientKeyVariable       = "INTERNAL_RPC_CLIENT_KEY_FILE"
	ServerCAVariable        = "INTERNAL_RPC_SERVER_CA_FILE"
	ServerNameVariable      = "INTERNAL_RPC_SERVER_NAME"
	ExpectedServiceVariable = "INTERNAL_RPC_EXPECTED_SERVICE"
	TimeoutVariable         = "INTERNAL_RPC_TIMEOUT"
)

const (
	// DefaultTimeout — бюджет внутреннего клиентского вызова.
	DefaultTimeout = 5 * time.Second
	// MinTimeout — нижняя граница клиентского бюджета.
	MinTimeout = 100 * time.Millisecond
	// MaxTimeout — верхняя граница клиентского бюджета.
	MaxTimeout = 30 * time.Second
)

var (
	// ErrDisabled сообщает, что внутренний контур выключен.
	ErrDisabled = errors.New("internalrpc: disabled")
	// ErrIncompleteConfig сообщает о неполной конфигурации активного режима.
	ErrIncompleteConfig = errors.New("internalrpc: incomplete configuration")
)

// Settings — проверенная конфигурация внутреннего контура.
type Settings struct {
	Enabled bool

	Addr           string
	ServerCertFile string
	ServerKeyFile  string
	ClientCAFile   string

	ClientCertFile  string
	ClientKeyFile   string
	ServerCAFile    string
	ServerName      string
	ExpectedService Service

	Timeout time.Duration
}

// Load читает настройки внутреннего контура. Пустой Enabled означает
// выключенный режим; в нём остальные переменные не требуются.
// Ошибки называют переменную и не содержат её значения.
func Load(getenv func(string) string) (Settings, error) {
	enabled, err := parseEnabled(strings.TrimSpace(getenv(EnabledVariable)))
	if err != nil {
		return Settings{}, err
	}
	if !enabled {
		return Settings{}, nil
	}

	settings := Settings{Enabled: true, Timeout: DefaultTimeout}
	settings.Addr = strings.TrimSpace(getenv(AddrVariable))
	if settings.Addr != "" {
		if err := validateAddr(settings.Addr); err != nil {
			return Settings{}, fmt.Errorf("%w: %s %s", ErrIncompleteConfig, AddrVariable, err)
		}
	}

	settings.ServerCertFile = strings.TrimSpace(getenv(ServerCertVariable))
	settings.ServerKeyFile = strings.TrimSpace(getenv(ServerKeyVariable))
	settings.ClientCAFile = strings.TrimSpace(getenv(ClientCAVariable))

	settings.ClientCertFile = strings.TrimSpace(getenv(ClientCertVariable))
	settings.ClientKeyFile = strings.TrimSpace(getenv(ClientKeyVariable))
	settings.ServerCAFile = strings.TrimSpace(getenv(ServerCAVariable))
	settings.ServerName = strings.TrimSpace(getenv(ServerNameVariable))

	if raw := strings.TrimSpace(getenv(ExpectedServiceVariable)); raw != "" {
		service, err := ParseService(raw)
		if err != nil {
			return Settings{}, err
		}
		settings.ExpectedService = service
	}

	if raw := strings.TrimSpace(getenv(TimeoutVariable)); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil || timeout < MinTimeout || timeout > MaxTimeout {
			return Settings{}, fmt.Errorf("%w: %s must be a duration between %s and %s",
				ErrIncompleteConfig, TimeoutVariable, MinTimeout, MaxTimeout)
		}
		settings.Timeout = timeout
	}

	return settings, nil
}

// ValidateServer проверяет полноту серверной части активного режима.
func (s Settings) ValidateServer() error {
	if err := s.validateServerAddress(); err != nil {
		return err
	}
	_, err := s.ServerTLSConfig()
	return err
}

func (s Settings) validateServerAddress() error {
	if !s.Enabled {
		return ErrDisabled
	}
	if s.Addr == "" {
		return fmt.Errorf("%w: %s is required", ErrIncompleteConfig, AddrVariable)
	}
	if err := validateAddr(s.Addr); err != nil {
		return fmt.Errorf("%w: %s %s", ErrIncompleteConfig, AddrVariable, err)
	}

	return nil
}

func parseEnabled(raw string) (bool, error) {
	if raw == "" {
		return false, nil
	}
	enabled, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%w: %s must be a boolean", ErrIncompleteConfig, EnabledVariable)
	}
	return enabled, nil
}

func validateAddr(address string) error {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("must be host:port")
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return errors.New("must contain a port between 1 and 65535")
	}
	return nil
}
