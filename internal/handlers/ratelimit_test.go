package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/tiponero/tiponero-core/internal/auth"
)

func TestAPIKeyRateLimitBucketsPerKey(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := apiKeyRateLimit(2, time.Minute, zerolog.Nop())(ok)

	call := func(keyID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/widgets", nil)
		req = req.WithContext(auth.ContextWithKeyID(req.Context(), keyID))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	keyA := t.Name() + "-a"
	keyB := t.Name() + "-b"
	for i := 0; i < 2; i++ {
		if rec := call(keyA); rec.Code != http.StatusOK {
			t.Fatalf("key A request %d = %d", i, rec.Code)
		}
	}
	third := call(keyA)
	if third.Code != http.StatusTooManyRequests {
		t.Fatalf("third key A request = %d, want 429", third.Code)
	}
	if third.Header().Get("Retry-After") != "60" {
		t.Fatalf("Retry-After = %q", third.Header().Get("Retry-After"))
	}
	if !strings.Contains(third.Body.String(), `"error"`) {
		t.Fatalf("429 body is not JSON: %s", third.Body.String())
	}
	if rec := call(keyB); rec.Code != http.StatusOK {
		t.Fatalf("key B request = %d, want 200", rec.Code)
	}
}

func TestAPIAuthFailureLimitBlocksAfterTooManyFailures(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	h := apiAuthFailureLimit(true, 3, time.Minute, zerolog.Nop())(inner)

	call := func(ip, authHeader string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/widgets", nil)
		req.Header.Set("X-Forwarded-For", ip)
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	ip := "203.0.113.51"
	for i := 0; i < 3; i++ {
		if rec := call(ip, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d = %d, want 401", i, rec.Code)
		}
	}
	if rec := call(ip, ""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("failure after limit = %d, want 429", rec.Code)
	}
	if rec := call(ip, "Bearer whatever"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("request from blocked ip = %d, want 429", rec.Code)
	}
	if rec := call("203.0.113.52", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("other ip = %d, want 401", rec.Code)
	}
}

func TestAPIAuthFailureLimitCountsOnlyFailures(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	h := apiAuthFailureLimit(true, 2, time.Minute, zerolog.Nop())(inner)

	call := func(ip, authHeader string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/widgets", nil)
		req.Header.Set("X-Forwarded-For", ip)
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	ip := "203.0.113.53"
	for i := 0; i < 5; i++ {
		if code := call(ip, "Bearer good"); code != http.StatusOK {
			t.Fatalf("valid request %d = %d, want 200", i, code)
		}
	}
	if code := call(ip, ""); code != http.StatusUnauthorized {
		t.Fatalf("first failure = %d", code)
	}
	if code := call(ip, ""); code != http.StatusUnauthorized {
		t.Fatalf("second failure = %d", code)
	}
	if code := call(ip, ""); code != http.StatusTooManyRequests {
		t.Fatalf("third failure = %d, want 429", code)
	}
}

func TestRequireAPIKeySetsKeyIDInContext(t *testing.T) {
	env := newAPITestEnv(t)
	keys, err := env.db.ListAPIKeys(env.user.ID)
	if err != nil || len(keys) != 1 {
		t.Fatalf("ListAPIKeys: %v, %d keys", err, len(keys))
	}

	authn := auth.NewAPIKeyAuthenticator(env.db)
	var gotKeyID, gotUserID string
	h := authn.RequireAPIKey(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKeyID = auth.KeyIDFromContext(r.Context())
		gotUserID = auth.UserIDFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/widgets", nil)
	req.Header.Set("Authorization", "Bearer "+env.rawKey)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if gotKeyID != keys[0].ID {
		t.Fatalf("key id in context = %q, want %q", gotKeyID, keys[0].ID)
	}
	if gotUserID != env.user.ID {
		t.Fatalf("user id in context = %q, want %q", gotUserID, env.user.ID)
	}
}

func TestAPIKeyRateLimitFailsClosedWithoutKeyID(t *testing.T) {
	called := false
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	h := apiKeyRateLimit(2, time.Minute, zerolog.Nop())(ok)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/widgets", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if called {
		t.Fatal("handler ran without an authenticated key ID")
	}
}
