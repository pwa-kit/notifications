package config

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/pwa-kit/notifications/internal/domain"
)

type Config struct {
	HTTP               HTTP          `yaml:"http"`
	GRPC               GRPC          `yaml:"grpc"`
	Database           Database      `yaml:"database"`
	VAPID              VAPID         `yaml:"vapid"`
	Delivery           Delivery      `yaml:"delivery"`
	ShutdownTimeout    time.Duration `yaml:"-"`
	ShutdownTimeoutRaw string        `yaml:"shutdown_timeout"`
	Applications       []Application `yaml:"applications"`
}

type HTTP struct {
	Address      string `yaml:"address"`
	MaxBodyBytes int64  `yaml:"max_body_bytes"`
}
type GRPC struct {
	Address string `yaml:"address"`
}
type Database struct {
	Path string `yaml:"path"`
}
type VAPID struct {
	Subject string `yaml:"subject"`
}
type Delivery struct {
	Concurrency       int           `yaml:"concurrency"`
	RequestTimeout    time.Duration `yaml:"-"`
	RequestTimeoutRaw string        `yaml:"request_timeout"`
	MaxRetries        int           `yaml:"max_retries"`
	MaxPayloadBytes   int           `yaml:"max_payload_bytes"`
}
type Application struct {
	Key     string `yaml:"key"`
	Name    string `yaml:"name"`
	Origin  string `yaml:"origin"`
	Scope   string `yaml:"scope"`
	Enabled bool   `yaml:"enabled"`
}

func Load(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	c := Config{HTTP: HTTP{Address: ":8080", MaxBodyBytes: 16 << 10}, GRPC: GRPC{Address: ":9090"}, Delivery: Delivery{Concurrency: 16, MaxRetries: 2, MaxPayloadBytes: 3800}, ShutdownTimeout: 15 * time.Second}
	decoder := yaml.NewDecoder(bytes.NewReader(b))
	decoder.KnownFields(true)
	if err := decoder.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	if c.Delivery.RequestTimeoutRaw == "" {
		c.Delivery.RequestTimeout = 10 * time.Second
	} else if c.Delivery.RequestTimeout, err = time.ParseDuration(c.Delivery.RequestTimeoutRaw); err != nil {
		return Config{}, errors.New("invalid delivery.request_timeout")
	}
	if c.ShutdownTimeoutRaw != "" {
		if c.ShutdownTimeout, err = time.ParseDuration(c.ShutdownTimeoutRaw); err != nil {
			return Config{}, errors.New("invalid shutdown_timeout")
		}
	}
	if c.Database.Path == "" || c.VAPID.Subject == "" {
		return Config{}, errors.New("database.path and vapid.subject are required")
	}
	subject, err := url.Parse(c.VAPID.Subject)
	if err != nil || (subject.Scheme == "mailto" && subject.Opaque == "") || (subject.Scheme == "https" && subject.Host == "") || (subject.Scheme != "mailto" && subject.Scheme != "https") {
		return Config{}, errors.New("vapid.subject must be a mailto or HTTPS URI")
	}
	if c.Delivery.Concurrency < 1 || c.Delivery.MaxRetries < 0 || c.Delivery.MaxPayloadBytes < 1 || c.Delivery.MaxPayloadBytes > 3993 || c.HTTP.MaxBodyBytes < 1 {
		return Config{}, errors.New("invalid numeric configuration")
	}
	seen := map[string]struct{}{}
	seenOriginScope := map[string]struct{}{}
	for _, app := range c.Applications {
		if !domain.ValidApplicationKey(app.Key) || app.Name == "" || !strings.HasPrefix(app.Scope, "/") {
			return Config{}, errors.New("invalid application configuration")
		}
		u, err := url.Parse(app.Origin)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return Config{}, errors.New("application origin must be an HTTPS origin")
		}
		scope, err := url.Parse(app.Scope)
		if err != nil || scope.IsAbs() || scope.Host != "" || scope.RawQuery != "" || scope.Fragment != "" {
			return Config{}, errors.New("application scope must be an absolute path")
		}
		if _, ok := seen[app.Key]; ok {
			return Config{}, errors.New("duplicate application key")
		}
		seen[app.Key] = struct{}{}
		pair := app.Origin + "\x00" + app.Scope
		if _, ok := seenOriginScope[pair]; ok {
			return Config{}, errors.New("duplicate application origin and scope")
		}
		seenOriginScope[pair] = struct{}{}
	}
	return c, nil
}
