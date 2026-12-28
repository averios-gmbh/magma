// Package webserver is the gin bootstrap of the HTTP service: the router,
// the api group, cors, the metrics and health endpoints and the TLS the
// configuration names. It is the small server shell the service's endpoints
// register on.
package webserver

import (
	"github.com/gin-contrib/cors"
)

// WebserverConfig is the configuration of the HTTP server.
type WebserverConfig struct {
	// Address is the address the server binds; empty binds all interfaces
	// through the port.
	Address string `yaml:"address" mapstructure:"address"`
	// Port is the port the server listens on.
	Port int `yaml:"port" mapstructure:"port"`
	// Cors, when set, is the cors configuration the router runs with.
	Cors *cors.Config `yaml:"cors" mapstructure:"cors"`
	// MetricsEndpoint is the path the prometheus metrics are served at.
	MetricsEndpoint string `yaml:"metrics_endpoint" mapstructure:"metrics_endpoint"`
	// HealthEndpoint is the path the health check is served at.
	HealthEndpoint string `yaml:"health_endpoint" mapstructure:"health_endpoint"`
	// ReleaseMode runs gin in release mode: no debug prints, no route log.
	ReleaseMode bool `yaml:"release_mode" mapstructure:"release_mode"`
	// ApiPrefix is the path prefix of the api group. Empty means /api/v1.
	ApiPrefix string `yaml:"api_prefix" mapstructure:"api_prefix"`
	// TlsCert and TlsKey name the certificate and the key of the server's
	// TLS certificate; both set, the server answers TLS.
	TlsCert string `yaml:"tls_cert" mapstructure:"tls_cert"`
	TlsKey  string `yaml:"tls_key" mapstructure:"tls_key"`
	// ClientCa names a CA the client certificates are verified against; set,
	// the server requires and verifies a client certificate.
	ClientCa string `yaml:"client_ca" mapstructure:"client_ca"`
}
