package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/pwa-kit/notifications/internal/application"
	"github.com/pwa-kit/notifications/internal/domain"
	"github.com/pwa-kit/notifications/internal/repository"
)

type Server struct {
	service *application.Service
	maxBody int64
	logger  *slog.Logger
	ready   func(*http.Request) error
}

func New(service *application.Service, maxBody int64, logger *slog.Logger, ready func(*http.Request) error) http.Handler {
	s := &Server{service: service, maxBody: maxBody, logger: logger, ready: ready}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /readyz", s.readiness)
	mux.HandleFunc("GET /v1/applications/{application}/config", s.config)
	mux.HandleFunc("OPTIONS /v1/applications/{application}/config", s.preflight)
	mux.HandleFunc("POST /v1/applications/{application}/subscriptions", s.register)
	mux.HandleFunc("OPTIONS /v1/applications/{application}/subscriptions", s.preflight)
	mux.HandleFunc("PUT /v1/applications/{application}/subscriptions/{id}/topics", s.topics)
	mux.HandleFunc("OPTIONS /v1/applications/{application}/subscriptions/{id}/topics", s.preflight)
	mux.HandleFunc("DELETE /v1/applications/{application}/subscriptions/{id}", s.delete)
	mux.HandleFunc("OPTIONS /v1/applications/{application}/subscriptions/{id}", s.preflight)
	return otelhttp.NewHandler(s.recover(mux), "http.server")
}

type pushSubscriptionJSON struct {
	Endpoint       string   `json:"endpoint"`
	ExpirationTime *float64 `json:"expirationTime"`
	Keys           struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}
type registerRequest struct {
	Subscription pushSubscriptionJSON `json:"subscription"`
	AllTopics    bool                 `json:"allTopics"`
	Topics       []string             `json:"topics"`
}
type topicsRequest struct {
	AllTopics bool     `json:"allTopics"`
	Topics    []string `json:"topics"`
}

func (s *Server) config(w http.ResponseWriter, r *http.Request) {
	app, ok := s.authorize(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"application": app.Key, "name": app.Name, "scope": app.Scope, "vapidPublicKey": app.VAPIDPublicKey})
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	app, ok := s.authorize(w, r)
	if !ok {
		return
	}
	var body registerRequest
	if !s.decode(w, r, &body) {
		return
	}
	var expiration *time.Time
	if body.Subscription.ExpirationTime != nil {
		if *body.Subscription.ExpirationTime <= 0 {
			genericError(w, http.StatusBadRequest, "invalid request")
			return
		}
		t := time.UnixMilli(int64(*body.Subscription.ExpirationTime)).UTC()
		expiration = &t
	}
	sub, err := s.service.Register(r.Context(), app, domain.SubscriptionInput{Endpoint: body.Subscription.Endpoint, P256dh: body.Subscription.Keys.P256dh, Auth: body.Subscription.Keys.Auth, ExpirationTime: expiration, AllTopics: body.AllTopics, Topics: body.Topics})
	if err != nil {
		s.handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": sub.PublicID})
}

func (s *Server) topics(w http.ResponseWriter, r *http.Request) {
	app, ok := s.authorize(w, r)
	if !ok {
		return
	}
	var body topicsRequest
	if !s.decode(w, r, &body) {
		return
	}
	if err := s.service.UpdateTopics(r.Context(), app, r.PathValue("id"), body.AllTopics, body.Topics); err != nil {
		s.handleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request) {
	app, ok := s.authorize(w, r)
	if !ok {
		return
	}
	if err := s.service.Delete(r.Context(), app, r.PathValue("id")); err != nil {
		s.handleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) (domain.Application, bool) {
	app, err := s.service.Application(r.Context(), r.PathValue("application"))
	if err != nil {
		s.handleError(w, err)
		return domain.Application{}, false
	}
	origin := r.Header.Get("Origin")
	if origin == "" || origin != app.Origin {
		genericError(w, http.StatusForbidden, "origin rejected")
		return domain.Application{}, false
	}
	w.Header().Set("Access-Control-Allow-Origin", app.Origin)
	w.Header().Set("Vary", "Origin")
	return app, true
}

func (s *Server) preflight(w http.ResponseWriter, r *http.Request) {
	_, ok := s.authorize(w, r)
	if !ok {
		return
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		genericError(w, http.StatusUnsupportedMediaType, "application/json required")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.maxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		genericError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		genericError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	return true
}

func (s *Server) handleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, application.ErrApplicationNotFound), errors.Is(err, repository.ErrNotFound):
		genericError(w, http.StatusNotFound, "not found")
	case errors.Is(err, application.ErrApplicationDisabled):
		genericError(w, http.StatusForbidden, "application disabled")
	case errors.Is(err, application.ErrInvalidArgument):
		genericError(w, http.StatusBadRequest, "invalid request")
	default:
		s.logger.Error("HTTP request failed", "error_type", "internal")
		genericError(w, http.StatusInternalServerError, "internal error")
	}
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
func (s *Server) readiness(w http.ResponseWriter, r *http.Request) {
	if err := s.ready(r); err != nil {
		genericError(w, http.StatusServiceUnavailable, "not ready")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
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
