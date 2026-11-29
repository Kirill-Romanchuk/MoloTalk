package internalrpc

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Service — проверенная служебная идентичность вызывающего или целевого
// сервиса. Она не смешивается с пользовательскими claims.
type Service string

const (
	// ServiceAuth — сервис Auth.
	ServiceAuth Service = "auth"
	// ServiceChat — сервис Chat.
	ServiceChat Service = "chat"
	// ServiceMedia — сервис Media.
	ServiceMedia Service = "media"
	// ServicePresence — сервис Presence.
	ServicePresence Service = "presence"
	// ServiceGateway — сервис Gateway.
	ServiceGateway Service = "gateway"
)

const serviceURIPrefix = "urn:molotalk:service:"

var knownServices = map[Service]struct{}{
	ServiceAuth:     {},
	ServiceChat:     {},
	ServiceMedia:    {},
	ServicePresence: {},
	ServiceGateway:  {},
}

// KnownServices возвращает поддерживаемые имена сервисов.
func KnownServices() []Service {
	return []Service{ServiceAuth, ServiceChat, ServiceMedia, ServicePresence, ServiceGateway}
}

// Known сообщает, поддерживается ли имя сервиса.
func (s Service) Known() bool {
	_, ok := knownServices[s]
	return ok
}

// ParseService проверяет имя сервиса из конфигурации или сертификата.
func ParseService(raw string) (Service, error) {
	service := Service(strings.TrimSpace(raw))
	if !service.Known() {
		return "", fmt.Errorf("%w: unsupported service identity", ErrIncompleteConfig)
	}
	return service, nil
}

// ServiceFromCertificate извлекает единственный сервисный URI SAN
// urn:molotalk:service:<name> из проверенного leaf-сертификата.
func ServiceFromCertificate(certificate *x509.Certificate) (Service, error) {
	if certificate == nil {
		return "", errors.New("internalrpc: certificate is missing")
	}
	if len(certificate.URIs) != 1 {
		return "", errors.New("internalrpc: certificate must contain exactly one service URI SAN")
	}
	uri := certificate.URIs[0]
	if uri == nil || uri.Scheme != "urn" {
		return "", errors.New("internalrpc: certificate service identity must be a urn URI")
	}
	raw := uri.String()
	if !strings.HasPrefix(raw, serviceURIPrefix) {
		return "", errors.New("internalrpc: certificate service identity has an unsupported prefix")
	}
	service := Service(strings.TrimPrefix(raw, serviceURIPrefix))
	if !service.Known() {
		return "", errors.New("internalrpc: certificate service identity is not supported")
	}
	return service, nil
}

// ServiceURI возвращает URI SAN для сервисной идентичности.
func ServiceURI(service Service) *url.URL {
	return &url.URL{Scheme: "urn", Opaque: strings.TrimPrefix(serviceURIPrefix, "urn:") + string(service)}
}

type serviceContextKey struct{}

// WithService помещает проверенную сервисную идентичность в контекст.
func WithService(ctx context.Context, service Service) context.Context {
	return context.WithValue(ctx, serviceContextKey{}, service)
}

// ServiceFromContext возвращает сервисную идентичность, установленную
// middleware после TLS-проверки.
func ServiceFromContext(ctx context.Context) (Service, bool) {
	service, ok := ctx.Value(serviceContextKey{}).(Service)
	return service, ok && service.Known()
}
