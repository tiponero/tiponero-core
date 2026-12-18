package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/tiponero/tiponero-core/internal/auth"
	"github.com/tiponero/tiponero-core/internal/database"
	"github.com/tiponero/tiponero-core/internal/monero"
	"github.com/tiponero/tiponero-core/internal/services"
)

func newAuthTestRouter(t *testing.T, totpSecret string) http.Handler {
	t.Helper()

	db, err := database.NewDB(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("NewDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	hash, err := auth.HashPassword("correct horse")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	now := time.Now().Unix()
	if err := db.CreateUser(&database.User{
		Username:     "admin",
		PasswordHash: hash,
		TOTPSecret:   totpSecret,
		CreatedAt:    now,
		UpdatedAt:    now,
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	return NewRouter(Deps{
		DB:                    db,
		Auth:                  auth.NewService(strings.Repeat("k", 32), false),
		Wallet:                monero.NewClientHolder(monero.NewClient("", "", "")),
		Price:                 fakePrice{},
		Dispatcher:            services.NewDispatcher(db, "http://example.test", zerolog.Nop()),
		HostURL:               "http://example.test",
		RequiredConfirmations: 10,
		TransactionExpiry:     time.Hour,
		Log:                   zerolog.Nop(),
	})
}

func csrfCookieFrom(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == csrfCookieName {
			return c
		}
	}
	t.Fatalf("no %s cookie in response (cookies: %v)", csrfCookieName, rec.Result().Cookies())
	return nil
}

func getLogin(t *testing.T, h http.Handler) (*http.Cookie, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/login = %d, want 200", rec.Code)
	}
	return csrfCookieFrom(t, rec), rec.Body.String()
}

func TestLoginFormRendersCSRFToken(t *testing.T) {
	h := newAuthTestRouter(t, "")
	cookie, body := getLogin(t, h)
	if !strings.Contains(body, `name="csrf_token" value="`+cookie.Value+`"`) {
		t.Fatalf("login form does not contain the CSRF token")
	}
}

func TestLoginRejectsMissingCSRFToken(t *testing.T) {
	h := newAuthTestRouter(t, "")
	cookie, _ := getLogin(t, h)

	form := url.Values{"username": {"admin"}, "password": {"correct horse"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /admin/login without token = %d, want 403", rec.Code)
	}
}

func TestLoginAcceptsCSRFTokenAndChecksCredentials(t *testing.T) {
	h := newAuthTestRouter(t, "")
	cookie, _ := getLogin(t, h)

	form := url.Values{
		"username":   {"admin"},
		"password":   {"wrong password"},
		"csrf_token": {cookie.Value},
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /admin/login with valid token = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Invalid username or password") {
		t.Fatalf("login did not reach the credential check")
	}
}

func TestTOTPFormRendersCSRFToken(t *testing.T) {
	h := newAuthTestRouter(t, "JBSWY3DPEHPK3PXP")
	cookie, _ := getLogin(t, h)

	form := url.Values{
		"username":   {"admin"},
		"password":   {"correct horse"},
		"csrf_token": {cookie.Value},
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /admin/login = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `name="csrf_token" value="`+cookie.Value+`"`) {
		t.Fatalf("TOTP form does not contain the CSRF token")
	}
}
