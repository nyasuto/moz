package api

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

const TokenExpiration = 24 * time.Hour

// AuthConfig holds the credentials that the server accepts. A username with a
// password, an API key, or both must be set.
type AuthConfig struct {
	Username  string
	Password  string
	APIKey    string
	JWTSecret string // Random for each start if empty
}

type AuthManager struct {
	jwtSecret []byte
	username  string
	password  string
	apiKeys   map[[sha256.Size]byte]bool // Hashed, so that lookup time reveals nothing about a key
}

type Claims struct {
	Username string `json:"username"`
	jwt.RegisteredClaims
}

type LoginRequest struct {
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required"`
}

type LoginResponse struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
}

// NewAuthManager checks the credentials and prepares them for use.
func NewAuthManager(config AuthConfig) (*AuthManager, error) {
	if (config.Username == "") != (config.Password == "") {
		return nil, errors.New("username and password must be set together")
	}
	if config.Username == "" && config.APIKey == "" {
		return nil, errors.New("no credentials configured")
	}

	secret := []byte(config.JWTSecret)
	if len(secret) == 0 {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return nil, fmt.Errorf("failed to generate JWT secret: %w", err)
		}
	}

	am := &AuthManager{
		jwtSecret: secret,
		username:  config.Username,
		password:  config.Password,
		apiKeys:   make(map[[sha256.Size]byte]bool),
	}
	if config.APIKey != "" {
		am.AddAPIKey(config.APIKey)
	}
	return am, nil
}

func (am *AuthManager) GenerateAPIKey() string {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		// Fallback to timestamp-based key if crypto/rand fails
		return hex.EncodeToString([]byte(fmt.Sprintf("fallback-%d", time.Now().UnixNano())))
	}
	return hex.EncodeToString(bytes)
}

func (am *AuthManager) AddAPIKey(key string) {
	am.apiKeys[sha256.Sum256([]byte(key))] = true
}

func (am *AuthManager) validAPIKey(key string) bool {
	return am.apiKeys[sha256.Sum256([]byte(key))]
}

func (am *AuthManager) validPassword(username, password string) bool {
	if am.username == "" {
		return false // Only API keys are configured
	}
	sameUsername := constantTimeEqual(username, am.username)
	samePassword := constantTimeEqual(password, am.password)
	return sameUsername && samePassword
}

// constantTimeEqual compares hashes, so that not even the length leaks.
func constantTimeEqual(a, b string) bool {
	hashA, hashB := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(hashA[:], hashB[:]) == 1
}

func (am *AuthManager) GenerateJWT(username string) (string, time.Time, error) {
	expirationTime := time.Now().Add(TokenExpiration)
	claims := &Claims{
		Username: username,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expirationTime),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Issuer:    "moz-server",
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenString, err := token.SignedString(am.jwtSecret)
	return tokenString, expirationTime, err
}

func (am *AuthManager) ValidateJWT(tokenString string) (*Claims, error) {
	claims := &Claims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return am.jwtSecret, nil
	})

	if err != nil {
		return nil, err
	}

	if !token.Valid {
		return nil, fmt.Errorf("invalid token")
	}

	return claims, nil
}

func (s *Server) AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Skip auth for health check
		if c.Request.URL.Path == "/api/v1/health" {
			c.Next()
			return
		}

		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			s.errorResponse(c, http.StatusUnauthorized, "MISSING_AUTH", "Authorization header required")
			c.Abort()
			return
		}

		// Check for Bearer token
		if strings.HasPrefix(authHeader, "Bearer ") {
			tokenString := strings.TrimPrefix(authHeader, "Bearer ")
			claims, err := s.auth.ValidateJWT(tokenString)
			if err != nil {
				s.errorResponse(c, http.StatusUnauthorized, "INVALID_TOKEN", err.Error())
				c.Abort()
				return
			}
			c.Set("username", claims.Username)
			c.Next()
			return
		}

		// Check for API Key
		if strings.HasPrefix(authHeader, "ApiKey ") {
			apiKey := strings.TrimPrefix(authHeader, "ApiKey ")
			if !s.auth.validAPIKey(apiKey) {
				s.errorResponse(c, http.StatusUnauthorized, "INVALID_API_KEY", "Invalid API key")
				c.Abort()
				return
			}
			c.Set("auth_type", "api_key")
			c.Next()
			return
		}

		s.errorResponse(c, http.StatusUnauthorized, "INVALID_AUTH_FORMAT", "Authorization header must be 'Bearer <token>' or 'ApiKey <key>'")
		c.Abort()
	}
}

func (s *Server) login(c *gin.Context) {
	var req LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		s.errorResponse(c, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}

	if req.Username == "" || req.Password == "" {
		s.errorResponse(c, http.StatusBadRequest, "INVALID_CREDENTIALS", "Username and password required")
		return
	}

	if !s.auth.validPassword(req.Username, req.Password) {
		s.errorResponse(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Invalid username or password")
		return
	}

	token, expiresAt, err := s.auth.GenerateJWT(req.Username)
	if err != nil {
		s.errorResponse(c, http.StatusInternalServerError, "TOKEN_GENERATION_FAILED", err.Error())
		return
	}

	s.successResponse(c, http.StatusOK, LoginResponse{
		Token:     token,
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339),
	}, 0)
}
