package webserver

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/averios-gmbh/magma/internal/log"
	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var commitHash = os.Getenv("COMMIT_HASH")

// Server is the gin shell: the router, the http server behind it and the
// endpoints the configuration names. The builder methods (With...) set the
// pieces; ListenAndServe runs what they assembled.
type Server struct {
	Router    *gin.Engine
	server    *http.Server
	tls       *tls.Config
	metrics   string
	health    string
	certPath  string
	keyPath   string
	handlers  []Handler
	apiPrefix string
	apiGroup  *gin.RouterGroup
	cors      *cors.Config
	ctx       context.Context
}

func New() *Server {

	return &Server{
		server: &http.Server{
			Addr: "localhost:8080",
		},
	}
}

// Default server configuration
func Default() *Server {
	srv := New()
	srv.WithAPIPath("/api/v1")
	srv.health = "/health"
	srv.metrics = "/metrics"
	return srv
}

func (srv *Server) WithAddress(address string, port int) *Server {
	srv.server.Addr = fmt.Sprintf("%s:%d", address, port)

	return srv
}

func (srv *Server) GetRouter() *gin.Engine {
	return srv.Router
}

func (srv *Server) GetAPIGroup() *gin.RouterGroup {
	return srv.apiGroup
}

func (srv *Server) HandleAPI(httpMethod string, RelativePath string, handler gin.HandlerFunc) {
	srv.apiGroup.Handle(httpMethod, RelativePath, handler)
}

// SetGinServer builds the router, the api group and the middleware the
// configuration names: the metrics middleware on the api group, the metrics
// endpoint on the router, cors and the recovery.
func (srv *Server) SetGinServer() {
	if srv.Router == nil {
		srv.Router = gin.New()
		srv.server.Handler = srv.Router
	}
	if srv.apiPrefix != "" {
		srv.apiGroup = srv.GetRouter().Group(srv.apiPrefix)

	}
	if srv.metrics != "" {
		srv.GetAPIGroup().Use(PrometheusMiddleware())
		srv.GetRouter().Handle("GET", fmt.Sprintf("/%s", strings.TrimPrefix(srv.metrics, "/")), gin.WrapH(promhttp.Handler()))
	}

	if srv.cors != nil {
		srv.GetRouter().Use(cors.New(*srv.cors))
		if srv.GetAPIGroup() != nil {
			srv.GetAPIGroup().Use(cors.New(*srv.cors))
		}
	}
	srv.GetRouter().Use(gin.Recovery())
}

// ListenAndServe registers the handlers and the health endpoint, then runs
// the server — TLS when the configuration named a certificate.
func (srv *Server) ListenAndServe() error {
	if srv.GetRouter() == nil {
		srv.SetGinServer()
	}
	if srv.GetAPIGroup() == nil {
		for _, handler := range srv.handlers {
			srv.GetRouter().Handle(handler.Method, handler.RelativePath, handler.Handler)
		}
	} else {
		for _, handler := range srv.handlers {
			srv.apiGroup.Handle(handler.Method, handler.RelativePath, handler.Handler)
		}
	}
	if srv.health != "" {
		srv.GetRouter().Handle("GET", fmt.Sprintf("/%s", strings.TrimPrefix(srv.health, "/")), func(c *gin.Context) {
			c.JSON(200, gin.H{"status": "ok", "commit_hash": commitHash})
		})
	}

	log.Infof("Starting server on %s", srv.server.Addr)
	if srv.tls != nil {
		log.Info("Starting TLS")
		srv.server.TLSConfig = srv.tls
		return srv.server.ListenAndServeTLS(srv.certPath, srv.keyPath)
	}
	return srv.server.ListenAndServe()
}
func (srv *Server) GetHandlers() []Handler {
	return srv.handlers
}

func (srv *Server) WithContext(ctx context.Context) *Server {
	srv.ctx = ctx
	return srv
}

// WithConfig assembles the server from the configuration: the address, the
// gin mode, cors, the TLS files, the api prefix and the health and metrics
// endpoints.
func (srv *Server) WithConfig(cfg WebserverConfig) *Server {
	if cfg.ReleaseMode {
		gin.SetMode(gin.ReleaseMode)
	}
	srv.WithAddress(cfg.Address, cfg.Port)
	if cfg.Cors != nil {
		log.Infof("adding cors to web server config")
		srv.cors = cfg.Cors
	}

	if cfg.TlsCert != "" && cfg.TlsKey != "" {
		srv.WithServerTls(cfg.TlsCert, cfg.TlsKey)
	}
	if cfg.ClientCa != "" {
		srv.WithClientTls(cfg.ClientCa)
	}
	if cfg.ApiPrefix == "" {
		cfg.ApiPrefix = "/api/v1"
	}

	srv.health = cfg.HealthEndpoint
	srv.metrics = cfg.MetricsEndpoint

	srv.WithAPIPath(cfg.ApiPrefix)
	return srv
}
func (srv *Server) GetApiPrefix() string {
	return srv.apiPrefix
}

func (srv *Server) WithCors(config cors.Config) {
	srv.Router.Use(cors.New(config))
}

// WithServerTls loads the certificate and the key of the server's TLS
// certificate.
func (srv *Server) WithServerTls(certPath, keyPath string) *Server {
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		log.Fatal(err, "Error loading tls certificate")
	}
	if tlsConfig := srv.tls; tlsConfig != nil {
		tlsConfig.Certificates = append(tlsConfig.Certificates, cert)
	} else {
		srv.tls = &tls.Config{
			Certificates: []tls.Certificate{cert},
		}
	}
	srv.certPath = certPath
	srv.keyPath = keyPath
	log.Infof("server cert path = %s", certPath)
	log.Infof("server key path = %s", keyPath)
	return srv
}

// WithClientTls sets the CA client certificates are verified against; the
// server then requires and verifies a client certificate on every
// connection.
func (srv *Server) WithClientTls(clientCAPath string) *Server {
	certPool := x509.NewCertPool()
	clientCaCert, err := os.ReadFile(clientCAPath)
	if err != nil {
		log.Fatal(err, "error reading client CA")
	}
	if ok := certPool.AppendCertsFromPEM(clientCaCert); !ok {
		log.Fatalln("failed to append client CA certs")
	}
	log.Info("Setting up ca for client certification")
	if srv.tls == nil {
		srv.tls = &tls.Config{}
	}
	log.Infof("ca cert path = %s", clientCAPath)
	srv.tls.ClientCAs = certPool
	srv.tls.ClientAuth = tls.RequireAndVerifyClientCert
	return srv
}

func (srv *Server) WithAPIPath(relativePath string) *Server {
	srv.apiPrefix = relativePath
	return srv
}

func (srv *Server) WithHandlers(handlers ...Handler) *Server {
	srv.handlers = append(srv.handlers, handlers...)
	return srv
}

func (srv *Server) WithHealthEndpoint(s string) *Server {
	srv.health = s
	return srv
}

func (srv *Server) WithMetricsEndpoint(s string) *Server {
	srv.metrics = s
	return srv
}

func (srv *Server) Close() error {
	if srv.server == nil {
		return nil
	}
	return srv.server.Close()
}
