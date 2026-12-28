package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLogin(t *testing.T) {
	server := newTestServer(t)

	// Test successful login
	loginReq := LoginRequest{
		Username: "admin",
		Password: "password",
	}
	body, _ := json.Marshal(loginReq)
	req, _ := http.NewRequest("POST", "/api/v1/login", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", resp.Code)
	}

	var response APIResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &response); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if response.Status != "success" {
		t.Errorf("Expected success status, got %s", response.Status)
	}

	// Extract token from response
	loginData, ok := response.Data.(map[string]interface{})
	if !ok {
		t.Fatal("Expected login data in response")
	}

	token, ok := loginData["token"].(string)
	if !ok || token == "" {
		t.Fatal("Expected token in login response")
	}

	// Test accessing protected endpoint with token
	req, _ = http.NewRequest("GET", "/api/v1/stats", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp = httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Errorf("Protected endpoint with valid token: Expected status 200, got %d", resp.Code)
	}
}

func TestUnauthorizedAccess(t *testing.T) {
	server := newTestServer(t)

	// Test accessing protected endpoint without token
	req, _ := http.NewRequest("GET", "/api/v1/stats", nil)
	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusUnauthorized {
		t.Errorf("Expected status 401, got %d", resp.Code)
	}

	// Test accessing protected endpoint with invalid token
	req, _ = http.NewRequest("GET", "/api/v1/stats", nil)
	req.Header.Set("Authorization", "Bearer invalid-token")
	resp = httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusUnauthorized {
		t.Errorf("Expected status 401 for invalid token, got %d", resp.Code)
	}
}

func TestHealthCheckNoAuth(t *testing.T) {
	server := newTestServer(t)

	// Health check should not require authentication
	req, _ := http.NewRequest("GET", "/api/v1/health", nil)
	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Errorf("Health check should not require auth: Expected status 200, got %d", resp.Code)
	}
}

func TestInvalidCredentials(t *testing.T) {
	server := newTestServer(t)

	// Test invalid credentials
	loginReq := LoginRequest{
		Username: "admin",
		Password: "wrong-password",
	}
	body, _ := json.Marshal(loginReq)
	req, _ := http.NewRequest("POST", "/api/v1/login", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusUnauthorized {
		t.Errorf("Expected status 401 for invalid credentials, got %d", resp.Code)
	}
}

func TestNewAuthManagerRejectsIncompleteCredentials(t *testing.T) {
	tests := []struct {
		name   string
		config AuthConfig
		valid  bool
	}{
		{"nothing", AuthConfig{}, false},
		{"only a JWT secret", AuthConfig{JWTSecret: "s"}, false},
		{"username only", AuthConfig{Username: "user"}, false},
		{"password only", AuthConfig{Password: "pw"}, false},
		{"username only with API key", AuthConfig{Username: "user", APIKey: "k"}, false},
		{"username and password", AuthConfig{Username: "user", Password: "pw"}, true},
		{"API key", AuthConfig{APIKey: "k"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewAuthManager(tt.config); (err == nil) != tt.valid {
				t.Errorf("error = %v, want valid = %v", err, tt.valid)
			}
		})
	}
}

func TestAPIKey(t *testing.T) {
	auth, err := NewAuthManager(AuthConfig{APIKey: "test-key"})
	if err != nil {
		t.Fatal(err)
	}
	server := newTestServer(t)
	server.auth = auth

	for header, want := range map[string]int{
		"ApiKey test-key": http.StatusOK,
		"ApiKey wrong":    http.StatusUnauthorized,
		"ApiKey ":         http.StatusUnauthorized,
	} {
		req, _ := http.NewRequest("GET", "/api/v1/stats", nil)
		req.Header.Set("Authorization", header)
		resp := httptest.NewRecorder()
		server.router.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Errorf("%q: got status %d, want %d", header, resp.Code, want)
		}
	}
	if auth.validPassword("", "") || auth.validPassword("admin", "password") {
		t.Error("login works although only an API key is configured")
	}
}

func TestPasswordNeedsItsUsername(t *testing.T) {
	auth, err := NewAuthManager(AuthConfig{Username: "user", Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		username, password string
		want               bool
	}{
		{"user", "pw", true},
		{"other", "pw", false},
		{"", "pw", false},
		{"user", "other", false},
		{"user", "", false},
	} {
		if got := auth.validPassword(tt.username, tt.password); got != tt.want {
			t.Errorf("validPassword(%q, %q) = %v, want %v", tt.username, tt.password, got, tt.want)
		}
	}
}

func TestJWTSecret(t *testing.T) {
	tokenFrom := func(config AuthConfig) (string, *AuthManager) {
		auth, err := NewAuthManager(config)
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := auth.GenerateJWT("user")
		if err != nil {
			t.Fatal(err)
		}
		return token, auth
	}

	fixed := AuthConfig{APIKey: "k", JWTSecret: "secret"}
	token, _ := tokenFrom(fixed)
	if _, auth := tokenFrom(fixed); auth != nil {
		if _, err := auth.ValidateJWT(token); err != nil {
			t.Errorf("token is not valid after a restart with the same secret: %v", err)
		}
	}

	random := AuthConfig{APIKey: "k"}
	token, _ = tokenFrom(random)
	if _, auth := tokenFrom(random); auth != nil {
		if _, err := auth.ValidateJWT(token); err == nil {
			t.Error("two starts without JWT_SECRET share a secret")
		}
	}
}
