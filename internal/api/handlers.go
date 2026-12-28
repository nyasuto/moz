package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nyasuto/moz/internal/kvstore"
)

func (s *Server) putKey(c *gin.Context) {
	start := time.Now()
	key := c.Param("key")

	var req PutRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		s.errorResponse(c, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}

	if key == "" {
		s.errorResponse(c, http.StatusBadRequest, "INVALID_KEY", "Key cannot be empty")
		return
	}

	created := true
	var err error
	if condition := c.Request.Header.Values("If-None-Match"); len(condition) == 0 {
		err = s.store.Put(key, req.Value)
	} else if len(condition) == 1 && strings.TrimSpace(condition[0]) == "*" {
		_, created, err = s.store.PutIfAbsent(key, req.Value)
	} else {
		// Entity tags are not supported. Overwriting here could lose data that
		// the client meant to protect.
		s.errorResponse(c, http.StatusBadRequest, "INVALID_CONDITION", "If-None-Match only supports *")
		return
	}
	if errors.Is(err, kvstore.ErrInvalidEntry) {
		s.errorResponse(c, http.StatusBadRequest, "INVALID_ENTRY", err.Error())
		return
	}
	if err != nil {
		s.errorResponse(c, http.StatusInternalServerError, "PUT_FAILED", err.Error())
		return
	}
	if !created {
		s.errorResponse(c, http.StatusPreconditionFailed, "KEY_EXISTS", "Key already exists: "+key)
		return
	}

	s.successResponse(c, http.StatusOK, KVEntry{
		Key:       key,
		Value:     req.Value,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	}, time.Since(start))
}

func (s *Server) getKey(c *gin.Context) {
	start := time.Now()
	key := c.Param("key")

	if key == "" {
		s.errorResponse(c, http.StatusBadRequest, "INVALID_KEY", "Key cannot be empty")
		return
	}

	value, err := s.store.Get(key)
	if errors.Is(err, kvstore.ErrKeyNotFound) {
		s.errorResponse(c, http.StatusNotFound, "KEY_NOT_FOUND", err.Error())
		return
	}
	if err != nil {
		s.errorResponse(c, http.StatusInternalServerError, "GET_FAILED", err.Error())
		return
	}

	s.successResponse(c, http.StatusOK, KVEntry{
		Key:   key,
		Value: value,
	}, time.Since(start))
}

func (s *Server) deleteKey(c *gin.Context) {
	start := time.Now()
	key := c.Param("key")

	if key == "" {
		s.errorResponse(c, http.StatusBadRequest, "INVALID_KEY", "Key cannot be empty")
		return
	}

	err := s.store.Delete(key)
	if errors.Is(err, kvstore.ErrKeyNotFound) {
		s.errorResponse(c, http.StatusNotFound, "KEY_NOT_FOUND", err.Error())
		return
	}
	if errors.Is(err, kvstore.ErrInvalidEntry) {
		s.errorResponse(c, http.StatusBadRequest, "INVALID_ENTRY", err.Error())
		return
	}
	if err != nil {
		s.errorResponse(c, http.StatusInternalServerError, "DELETE_FAILED", err.Error())
		return
	}

	s.successResponse(c, http.StatusOK, gin.H{
		"key":     key,
		"deleted": true,
	}, time.Since(start))
}

func (s *Server) listKeys(c *gin.Context) {
	start := time.Now()

	keys, err := s.store.List()
	if err != nil {
		s.errorResponse(c, http.StatusInternalServerError, "LIST_FAILED", err.Error())
		return
	}

	entries := make([]KVEntry, 0, len(keys))
	for _, key := range keys {
		if value, err := s.store.Get(key); err == nil {
			entries = append(entries, KVEntry{
				Key:   key,
				Value: value,
			})
		}
	}

	s.successResponse(c, http.StatusOK, gin.H{
		"keys":    keys,
		"count":   len(keys),
		"entries": entries,
	}, time.Since(start))
}

func (s *Server) successResponse(c *gin.Context, status int, data interface{}, duration time.Duration) {
	c.JSON(status, APIResponse{
		Status: "success",
		Data:   data,
		Metadata: &Metadata{
			Version:         "1.0",
			ExecutionTimeMs: float64(duration.Nanoseconds()) / 1e6,
			Timestamp:       time.Now().UTC().Format(time.RFC3339),
		},
	})
}

func (s *Server) errorResponse(c *gin.Context, status int, code, message string) {
	c.JSON(status, APIResponse{
		Status: "error",
		Error: &APIError{
			Code:    code,
			Message: message,
		},
		Metadata: &Metadata{
			Version:   "1.0",
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		},
	})
}
