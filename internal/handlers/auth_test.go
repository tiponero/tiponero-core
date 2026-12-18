package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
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

func mergeCookies(groups ...[]*http.Cookie) []*http.Cookie {
	byName := make(map[string]*http.Cookie)
	for _, group := range groups {
		for _, c := range group {
			byName[c.Name] = c
		}
	}
	out := make([]*http.Cookie, 0, len(byName))
	for _, c := range byName {
		out = append(out, c)
	}
	return out
}

func TestPasswordAndTOTPCompletesLogin(t *testing.T) {
	const secret = "JBSWY3DPEHPK3PXP"
	h := newAuthTestRouter(t, secret)
	csrf, _ := getLogin(t, h)

	loginForm := url.Values{
		"username":   {"admin"},
		"password":   {"correct horse"},
		"csrf_token": {csrf.Value},
	}
	loginReq := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(loginForm.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginReq.AddCookie(&http.Cookie{Name: csrf.Name, Value: csrf.Value})
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("POST /admin/login = %d, want 200 TOTP page", loginRec.Code)
	}
	if !strings.Contains(loginRec.Body.String(), "Two-Factor Authentication") {
		t.Fatalf("response is not the TOTP page")
	}
	cookies := mergeCookies([]*http.Cookie{{Name: csrf.Name, Value: csrf.Value}}, loginRec.Result().Cookies())

	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatalf("GenerateCode: %v", err)
	}
	totpForm := url.Values{"code": {code}, "csrf_token": {csrf.Value}}
	totpReq := httptest.NewRequest(http.MethodPost, "/admin/login/totp", strings.NewReader(totpForm.Encode()))
	totpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		totpReq.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	totpRec := httptest.NewRecorder()
	h.ServeHTTP(totpRec, totpReq)
	if totpRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /admin/login/totp = %d, want 303; body = %s", totpRec.Code, totpRec.Body.String())
	}
	if totpRec.Header().Get("Location") != "/admin" {
		t.Fatalf("TOTP redirect = %q, want /admin", totpRec.Header().Get("Location"))
	}
	cookies = mergeCookies(cookies, totpRec.Result().Cookies())

	dashReq := httptest.NewRequest(http.MethodGet, "/admin", nil)
	for _, c := range cookies {
		dashReq.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	dashRec := httptest.NewRecorder()
	h.ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("GET /admin after TOTP = %d, want 200", dashRec.Code)
	}
	if !strings.Contains(dashRec.Body.String(), "Dashboard") {
		t.Fatalf("dashboard did not render after TOTP login")
	}
}
