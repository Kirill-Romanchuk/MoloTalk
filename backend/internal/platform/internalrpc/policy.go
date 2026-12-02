package internalrpc

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect/v2"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/logging"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/requestid"
)

// Policy задаёт точное имя процедуры и разрешённые ей сервисы. Пустое
// множество вызывает permission_denied.
type Policy map[string]map[Service]struct{}

func knownProcedures() map[string]struct{} {
	procedures := make(map[string]struct{})
	services := internalv1.File_molotalk_internal_v1_internal_proto.Services()
	for i := 0; i < services.Len(); i++ {
		service := services.Get(i)
		methods := service.Methods()
		for j := 0; j < methods.Len(); j++ {
			procedure := "/" + string(service.FullName()) + "/" + string(methods.Get(j).Name())
			procedures[procedure] = struct{}{}
		}
	}
	return procedures
}

// ProposedPolicy — согласованные в design базовые связи. Карточки
// обработчиков подтверждают и при необходимости сужают эти права.
func ProposedPolicy() Policy {
	return Policy{
		internalconnect.AuthInternalServiceIntrospectSessionProcedure: {
			ServiceGateway: {},
		},
		internalconnect.ChatInternalServiceGetUserChatIdsProcedure: {
			ServiceGateway:  {},
			ServicePresence: {},
		},
		internalconnect.ChatInternalServiceCheckChatAccessProcedure: {
			ServiceGateway: {},
			ServiceMedia:   {},
		},
		internalconnect.PresenceInternalServiceHeartbeatProcedure: {
			ServiceGateway: {},
		},
		internalconnect.PresenceInternalServiceDisconnectProcedure: {
			ServiceGateway: {},
		},
		internalconnect.MediaInternalServiceReserveAttachmentsProcedure: {
			ServiceChat: {},
		},
		internalconnect.MediaInternalServiceResolveAttachmentReservationProcedure: {
			ServiceChat: {},
		},
	}
}

// Validate проверяет имена процедур и сервисов. Полнота политики
// проверяется по реестру обработчиков при сборке HTTP-сервера.
func (p Policy) Validate() error {
	if len(p) == 0 {
		return errors.New("internalrpc: caller policy is required")
	}
	known := knownProcedures()
	for procedure, callers := range p {
		if _, ok := known[procedure]; !ok {
			return fmt.Errorf("internalrpc: caller policy contains unknown procedure %s", procedure)
		}
		for service := range callers {
			if !service.Known() {
				return fmt.Errorf("internalrpc: caller policy contains unknown service %q", service)
			}
		}
	}
	return nil
}

// Allows сообщает, разрешена ли процедура подтверждённой идентичности.
func (p Policy) Allows(procedure string, service Service) bool {
	callers, ok := p[procedure]
	if !ok {
		return false
	}
	_, allowed := callers[service]
	return allowed
}

// authorize проверяет сервисную идентичность из контекста до вызова handler.
// Заголовки и тело запроса на решение не влияют.
func authorize(policy Policy, logger *logging.Logger) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			service, ok := ServiceFromContext(ctx)
			if !ok {
				logDenial(logger, ctx, "missing_service_identity")
				return connect.NewError(connect.CodeUnauthenticated, "service identity is not verified")
			}
			if !policy.Allows(spec.Procedure, service) {
				logDenial(logger, ctx, "procedure_not_allowed")
				return connect.NewError(connect.CodePermissionDenied, "service is not allowed to call this procedure")
			}
			return next(ctx, spec, stream)
		}
	}
}

func logDenial(logger *logging.Logger, ctx context.Context, category string) {
	if logger == nil {
		return
	}
	id, _ := requestid.FromContext(ctx)
	logger.Write(logging.Record{
		RequestID: id,
		Operation: "internal_rpc:" + category,
		Result:    logging.ResultError,
	})
}
