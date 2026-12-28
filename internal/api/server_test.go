package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

var testAuth = AuthConfig{Username: "admin", Password: "password"}

func newTestServer(t *testing.T) *Server {
	t.Helper()
	server, err := NewServer(Config{DataPath: filepath.Join(t.TempDir(), "test.log"), Auth: testAuth})
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	t.Cleanup(func() { _ = server.store.Close() }) // A compaction must not outlive the directory
	return server
}

func getAuthToken(t *testing.T, server *Server) string {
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
		t.Fatalf("Login failed: %d", resp.Code)
	}

	var response APIResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &response); err != nil {
		t.Fatalf("Failed to unmarshal login response: %v", err)
	}

	loginData, ok := response.Data.(map[string]interface{})
	if !ok {
		t.Fatal("Expected login data in response")
	}

	token, ok := loginData["token"].(string)
	if !ok || token == "" {
		t.Fatal("Expected token in login response")
	}

	return token
}

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

func TestHealthCheck(t *testing.T) {
	server := newTestServer(t)

	req, _ := http.NewRequest("GET", "/api/v1/health", nil)
	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", resp.Code)
	}

	var response map[string]interface{}
	if err := json.Unmarshal(resp.Body.Bytes(), &response); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if response["status"] != "ok" {
		t.Errorf("Expected status 'ok', got %v", response["status"])
	}
}

func TestPutAndGet(t *testing.T) {
	server := newTestServer(t)

	// Get auth token first
	token := getAuthToken(t, server)

	// Test PUT
	putReq := PutRequest{Value: "test-value"}
	putBody, _ := json.Marshal(putReq)
	req, _ := http.NewRequest("PUT", "/api/v1/kv/test-key", bytes.NewBuffer(putBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Errorf("PUT: Expected status 200, got %d", resp.Code)
	}

	// Test GET
	req, _ = http.NewRequest("GET", "/api/v1/kv/test-key", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp = httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Errorf("GET: Expected status 200, got %d", resp.Code)
	}

	var response APIResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &response); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if response.Status != "success" {
		t.Errorf("Expected success status, got %s", response.Status)
	}
}

func TestGetNonExistentKey(t *testing.T) {
	server := newTestServer(t)

	token := getAuthToken(t, server)

	req, _ := http.NewRequest("GET", "/api/v1/kv/nonexistent", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusNotFound {
		t.Errorf("Expected status 404, got %d", resp.Code)
	}

	var response APIResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &response); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if response.Status != "error" {
		t.Errorf("Expected error status, got %s", response.Status)
	}
}

func TestDelete(t *testing.T) {
	server := newTestServer(t)

	token := getAuthToken(t, server)

	// First PUT a key
	putReq := PutRequest{Value: "test-value"}
	putBody, _ := json.Marshal(putReq)
	req, _ := http.NewRequest("PUT", "/api/v1/kv/test-key", bytes.NewBuffer(putBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	// Then DELETE it
	req, _ = http.NewRequest("DELETE", "/api/v1/kv/test-key", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp = httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Errorf("DELETE: Expected status 200, got %d", resp.Code)
	}

	// Verify it's gone
	req, _ = http.NewRequest("GET", "/api/v1/kv/test-key", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp = httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusNotFound {
		t.Errorf("GET after DELETE: Expected status 404, got %d", resp.Code)
	}
}

func TestList(t *testing.T) {
	server := newTestServer(t)

	token := getAuthToken(t, server)

	// Add some keys
	keys := []string{"key1", "key2", "key3"}
	for _, key := range keys {
		putReq := PutRequest{Value: "value-" + key}
		putBody, _ := json.Marshal(putReq)
		req, _ := http.NewRequest("PUT", "/api/v1/kv/"+key, bytes.NewBuffer(putBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp := httptest.NewRecorder()
		server.router.ServeHTTP(resp, req)
	}

	// Test LIST
	req, _ := http.NewRequest("GET", "/api/v1/kv", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Errorf("LIST: Expected status 200, got %d", resp.Code)
	}

	var response APIResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &response); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if response.Status != "success" {
		t.Errorf("Expected success status, got %s", response.Status)
	}
}

func TestPutIfNoneMatch(t *testing.T) {
	server := newTestServer(t)
	token := getAuthToken(t, server)
	send := func(method, value string, conditions ...string) (int, string) {
		req, _ := http.NewRequest(method, "/api/v1/kv/order-1", strings.NewReader(`{"value":"`+value+`"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		for _, condition := range conditions {
			req.Header.Add("If-None-Match", condition)
		}
		resp := httptest.NewRecorder()
		server.router.ServeHTTP(resp, req)
		return resp.Code, resp.Body.String()
	}

	steps := []struct {
		name       string
		value      string
		conditions []string
		status     int
		stored     string
	}{
		{"new key", "first", []string{"*"}, http.StatusOK, "first"},
		{"existing key", "second", []string{"*"}, http.StatusPreconditionFailed, "first"},
		{"entity tag", "third", []string{`"abc"`}, http.StatusBadRequest, "first"},
		{"several conditions", "fourth", []string{"*", `"abc"`}, http.StatusBadRequest, "first"},
		{"no condition", "fifth", nil, http.StatusOK, "fifth"},
	}
	for _, step := range steps {
		if status, body := send("PUT", step.value, step.conditions...); status != step.status {
			t.Errorf("%s: got %d %s, want %d", step.name, status, body, step.status)
		}
		if _, body := send("GET", ""); !strings.Contains(body, `"value":"`+step.stored+`"`) {
			t.Errorf("%s: stored %s, want %q", step.name, body, step.stored)
		}
	}
}

func TestInvalidEntryIsABadRequest(t *testing.T) {
	server := newTestServer(t)
	token := getAuthToken(t, server)

	tests := []struct{ name, method, path, body string }{
		{"newline in value", "PUT", "/api/v1/kv/order-1", `{"value":"a\nb"}`},
		{"value too large", "PUT", "/api/v1/kv/order-1", `{"value":"` + strings.Repeat("x", 70000) + `"}`},
		{"newline in new key", "PUT", "/api/v1/kv/a%0Ab", `{"value":"a"}`},
		{"newline in deleted key", "DELETE", "/api/v1/kv/a%0Ab", ""},
	}
	for _, tt := range tests {
		req, _ := http.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp := httptest.NewRecorder()
		server.router.ServeHTTP(resp, req)
		if resp.Code != http.StatusBadRequest || !strings.Contains(resp.Body.String(), "INVALID_ENTRY") {
			t.Errorf("%s: got %d %s, want 400 INVALID_ENTRY", tt.name, resp.Code, resp.Body.String())
		}
	}
}
