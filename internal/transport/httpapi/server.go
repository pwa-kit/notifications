package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ogen-go/ogen/ogenerrors"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/pwa-kit/notifications/internal/application"
	"github.com/pwa-kit/notifications/internal/domain"
	"github.com/pwa-kit/notifications/internal/repository"
	restapi "github.com/pwa-kit/notifications/pkg/rest-api"
)

type Server struct {
	service *application.Service
	maxBody int64
	logger  *slog.Logger
	ready   func(context.Context) error
}

var _ restapi.Handler = (*Server)(nil)

type applicationContextKey struct{}

type statusError struct {
	status  int
	message string
	err     error
}

func (e *statusError) Error() string { return e.err.Error() }
func (e *statusError) Unwrap() error { return e.err }

func New(service *application.Service, maxBody int64, logger *slog.Logger, ready func(context.Context) error) (http.Handler, error) {
	s := &Server{service: service, maxBody: maxBody, logger: logger, ready: ready}
	api, err := restapi.NewServer(s, restapi.WithErrorHandler(s.handleHTTPError))
	if err != nil {
		return nil, fmt.Errorf("build ogen API server: %w", err)
	}

	var handler http.Handler = api
	handler = s.limitBody(handler)
	handler = s.authorizeApplication(api.FindRoute, handler)
	handler = s.recover(handler)
	return otelhttp.NewHandler(handler, "http.server"), nil
}

func (s *Server) GetHealth(context.Context) (*restapi.HealthResponse, error) {
	return &restapi.HealthResponse{Status: restapi.HealthResponseStatusOk}, nil
}

func (s *Server) GetReadiness(ctx context.Context) (restapi.GetReadinessRes, error) {
	if err := s.ready(ctx); err != nil {
		return &restapi.ErrorResponse{Error: "not ready"}, nil
	}
	return &restapi.ReadinessResponse{Status: restapi.ReadinessResponseStatusReady}, nil
}

func (s *Server) GetApplicationConfig(ctx context.Context, params restapi.GetApplicationConfigParams) (restapi.GetApplicationConfigRes, error) {
	app, err := applicationFromContext(ctx)
	if err != nil {
		return nil, err
	}
	origin, hasOrigin := params.Origin.Get()
	return &restapi.ApplicationConfigResponseHeaders{
		AccessControlAllowOrigin: restapi.OptString{Value: origin, Set: hasOrigin},
		Vary:                     restapi.NewOptString("Origin"),
		Response: restapi.ApplicationConfigResponse{
			Application:    app.Key,
			Name:           app.Name,
			Scope:          app.Scope,
			VapidPublicKey: app.VAPIDPublicKey,
		},
	}, nil
}

func (s *Server) RegisterSubscription(ctx context.Context, req *restapi.RegisterSubscriptionRequest, params restapi.RegisterSubscriptionParams) (restapi.RegisterSubscriptionRes, error) {
	app, err := applicationFromContext(ctx)
	if err != nil {
		return nil, err
	}

	var expiration *time.Time
	if value, ok := req.Subscription.ExpirationTime.Get(); ok {
		if value <= 0 {
			return nil, invalidRequest(errors.New("expiration time must be positive"))
		}
		t := time.UnixMilli(int64(value)).UTC()
		expiration = &t
	}

	subscription, err := s.service.Register(ctx, app, domain.SubscriptionInput{
		Endpoint:       req.Subscription.Endpoint,
		P256dh:         req.Subscription.Keys.P256dh,
		Auth:           req.Subscription.Keys.Auth,
		ExpirationTime: expiration,
		AllTopics:      req.AllTopics,
		Topics:         []string(req.Topics),
	})
	if err != nil {
		return nil, s.applicationError(err)
	}

	return &restapi.RegisterSubscriptionResponseHeaders{
		AccessControlAllowOrigin: restapi.NewOptString(params.Origin),
		Vary:                     restapi.NewOptString("Origin"),
		Response:                 restapi.RegisterSubscriptionResponse{ID: subscription.PublicID},
	}, nil
}

func (s *Server) UpdateSubscriptionTopics(ctx context.Context, req *restapi.UpdateSubscriptionTopicsRequest, params restapi.UpdateSubscriptionTopicsParams) (restapi.UpdateSubscriptionTopicsRes, error) {
	app, err := applicationFromContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.service.UpdateTopics(ctx, app, params.ID, req.AllTopics, []string(req.Topics)); err != nil {
		return nil, s.applicationError(err)
	}
	return &restapi.UpdateSubscriptionTopicsNoContent{
		AccessControlAllowOrigin: restapi.NewOptString(params.Origin),
		Vary:                     restapi.NewOptString("Origin"),
	}, nil
}

func (s *Server) DeleteSubscription(ctx context.Context, params restapi.DeleteSubscriptionParams) (restapi.DeleteSubscriptionRes, error) {
	app, err := applicationFromContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.service.Delete(ctx, app, params.ID); err != nil {
		return nil, s.applicationError(err)
	}
	return &restapi.DeleteSubscriptionNoContent{
		AccessControlAllowOrigin: restapi.NewOptString(params.Origin),
		Vary:                     restapi.NewOptString("Origin"),
	}, nil
}

func (*Server) PreflightApplicationConfig(_ context.Context, params restapi.PreflightApplicationConfigParams) (restapi.PreflightApplicationConfigRes, error) {
	return preflight(params.Origin), nil
}

func (*Server) PreflightRegisterSubscription(_ context.Context, params restapi.PreflightRegisterSubscriptionParams) (restapi.PreflightRegisterSubscriptionRes, error) {
	return preflight(params.Origin), nil
}

func (*Server) PreflightUpdateSubscriptionTopics(_ context.Context, params restapi.PreflightUpdateSubscriptionTopicsParams) (restapi.PreflightUpdateSubscriptionTopicsRes, error) {
	return preflight(params.Origin), nil
}

func (*Server) PreflightDeleteSubscription(_ context.Context, params restapi.PreflightDeleteSubscriptionParams) (restapi.PreflightDeleteSubscriptionRes, error) {
	return preflight(params.Origin), nil
}

func preflight(origin string) *restapi.Preflight {
	return &restapi.Preflight{
		AccessControlAllowOrigin:  restapi.NewOptString(origin),
		AccessControlAllowMethods: restapi.NewOptString("GET, POST, PUT, DELETE, OPTIONS"),
		AccessControlAllowHeaders: restapi.NewOptString("Content-Type"),
		AccessControlMaxAge:       restapi.NewOptString("600"),
		Vary:                      restapi.NewOptString("Origin"),
	}
}

func (s *Server) authorizeApplication(findRoute func(string, string) (restapi.Route, bool), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, ok := findRoute(r.Method, r.URL.Path)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		key, ok := applicationKey(r.URL.Path)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}

		app, err := s.service.Application(r.Context(), key)
		if err != nil {
			s.writeApplicationError(w, err)
			return
		}
		origin := r.Header.Get("Origin")
		if origin == "" && route.Name() != restapi.GetApplicationConfigOperation {
			genericError(w, http.StatusForbidden, "origin rejected")
			return
		}
		if origin != "" && origin != app.Origin {
			genericError(w, http.StatusForbidden, "origin rejected")
			return
		}
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", app.Origin)
		}
		w.Header().Set("Vary", "Origin")
		ctx := context.WithValue(r.Context(), applicationContextKey{}, app)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func applicationKey(path string) (string, bool) {
	const prefix = "/v1/applications/"
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	key, _, ok := strings.Cut(strings.TrimPrefix(path, prefix), "/")
	return key, ok && key != ""
}

func applicationFromContext(ctx context.Context) (domain.Application, error) {
	app, ok := ctx.Value(applicationContextKey{}).(domain.Application)
	if !ok {
		return domain.Application{}, errors.New("authorized application is missing from request context")
	}
	return app, nil
}

func (s *Server) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, s.maxBody)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) applicationError(err error) error {
	switch {
	case errors.Is(err, application.ErrApplicationNotFound), errors.Is(err, repository.ErrNotFound):
		return &statusError{status: http.StatusNotFound, message: "not found", err: err}
	case errors.Is(err, application.ErrApplicationDisabled):
		return &statusError{status: http.StatusForbidden, message: "application disabled", err: err}
	case errors.Is(err, application.ErrInvalidArgument):
		return invalidRequest(err)
	default:
		return err
	}
}

func invalidRequest(err error) error {
	return &statusError{status: http.StatusBadRequest, message: "invalid request", err: err}
}

func (s *Server) writeApplicationError(w http.ResponseWriter, err error) {
	mapped := s.applicationError(err)
	var statusErr *statusError
	if errors.As(mapped, &statusErr) {
		genericError(w, statusErr.status, statusErr.message)
		return
	}
	s.logger.Error("HTTP request failed", "error_type", "internal")
	genericError(w, http.StatusInternalServerError, "internal error")
}

func (s *Server) handleHTTPError(_ context.Context, w http.ResponseWriter, _ *http.Request, err error) {
	status := ogenerrors.ErrorCode(err)
	message := "invalid request"

	var statusErr *statusError
	if errors.As(err, &statusErr) {
		status = statusErr.status
		message = statusErr.message
	} else if status == http.StatusUnsupportedMediaType {
		message = "application/json required"
	} else if status >= http.StatusInternalServerError {
		message = "internal error"
		s.logger.Error("HTTP request failed", "error_type", "internal")
	}

	genericError(w, status, message)
}

func (s *Server) recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
				s.logger.Error("HTTP handler panic")
				genericError(w, http.StatusInternalServerError, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func genericError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
