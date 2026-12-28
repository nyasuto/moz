package api

import (
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nyasuto/moz/internal/kvstore"
)

// maxBodySize limits what a client can make the server hold in memory, even
// before it has logged in. It leaves room for the largest entry that the store
// accepts with every byte escaped, which takes up to six times the space.
const maxBodySize = 16 * kvstore.MaxEntrySize

// Config holds the server settings.
type Config struct {
	Addr       string // Address to listen on, as host:port
	DataPath   string // Data file
	SyncWrites bool   // Flush each write to disk before reporting success
	Auth       AuthConfig
}

type Server struct {
	store  *kvstore.KVStore
	addr   string
	router *gin.Engine
	auth   *AuthManager
}

// NewServer opens the data file and prepares the routes. It fails if the
// credentials are incomplete or the data file cannot be used.
func NewServer(config Config) (*Server, error) {
	auth, err := NewAuthManager(config.Auth)
	if err != nil {
		return nil, err
	}
	store, err := kvstore.Open(config.DataPath, kvstore.DefaultCompactionConfig(),
		kvstore.StorageConfig{SyncWrites: config.SyncWrites})
	if err != nil {
		return nil, err
	}

	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Logger(), gin.Recovery(), limitBody)

	s := &Server{
		store:  store,
		addr:   config.Addr,
		router: router,
		auth:   auth,
	}

	s.setupRoutes()
	return s, nil
}

// limitBody makes reading a larger request body fail, which the handlers report
// as an invalid request.
func limitBody(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBodySize)
}

func (s *Server) setupRoutes() {
	api := s.router.Group("/api/v1")
	{
		api.GET("/health", s.healthCheck)
		api.POST("/login", s.login)

		// Protected routes
		protected := api.Group("/")
		protected.Use(s.AuthMiddleware())
		{
			protected.GET("/stats", s.getStats)

			kv := protected.Group("/kv")
			{
				kv.PUT("/:key", s.putKey)
				kv.GET("/:key", s.getKey)
				kv.DELETE("/:key", s.deleteKey)
				kv.GET("", s.listKeys)
			}
		}
	}
}

// Start listens on the configured address and serves requests until it fails.
func (s *Server) Start() error {
	listener, err := net.Listen("tcp", s.addr)
	if err != nil {
		return err
	}
	fmt.Printf("moz-server listening on %s\n", listener.Addr())
	server := &http.Server{
		Handler:           s.router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second, // Also for a body that never ends
		IdleTimeout:       2 * time.Minute,
	}
	return server.Serve(listener)
}

func (s *Server) healthCheck(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":  "ok",
		"service": "moz-server",
	})
}

func (s *Server) getStats(c *gin.Context) {
	stats, err := s.store.GetStats()
	if err != nil {
		c.JSON(http.StatusInternalServerError, APIResponse{
			Status: "error",
			Error: &APIError{
				Code:    "STATS_ERROR",
				Message: err.Error(),
			},
		})
		return
	}

	c.JSON(http.StatusOK, APIResponse{
		Status: "success",
		Data:   stats,
	})
}
