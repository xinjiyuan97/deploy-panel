package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/store"
)

// The tests care that hashing and comparison work, not how expensive they are.
// At the production cost the suite spends over a minute in bcrypt under -race.
func TestMain(m *testing.M) {
	hashCost = bcrypt.MinCost
	os.Exit(m.Run())
}

// The production default still has to be a real work factor; a stray edit that
// lowered it would otherwise pass every test silently.
func TestProductionHashCostIsStrong(t *testing.T) {
	if defaultHashCost < 12 {
		t.Errorf("生产环境 bcrypt cost 不应低于 12，实际 %d", defaultHashCost)
	}
}

func newTestService(t *testing.T) (*Service, *store.Store) {
	t.Helper()

	db, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	return New(db, config.SessionConfig{
		TTL:          config.Duration(time.Hour),
		CookieName:   "panel_session",
		CookieSecure: false,
	}), db
}

func seedUser(t *testing.T, db *store.Store, username, password string) *store.User {
	t.Helper()
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	user, err := db.CreateUser(t.Context(), username, hash, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func TestValidatePassword(t *testing.T) {
	weak := map[string]string{
		"short":      "abc123",
		"no digits":  "passwordonly",
		"no letters": "1234567890",
		"empty":      "",
	}
	for name, password := range weak {
		if err := ValidatePassword(password); !errors.Is(err, ErrWeakPassword) {
			t.Errorf("%s (%q) 应被拒绝", name, password)
		}
	}

	for _, password := range []string{"panel-test-2026", "correct7horse", "密码密码密码密码密码a1"} {
		if err := ValidatePassword(password); err != nil {
			t.Errorf("%q 应被接受: %v", password, err)
		}
	}
}

// The generated bootstrap password has to satisfy the panel's own policy, or
// the first login is impossible without a reset.
func TestGeneratePasswordPassesValidation(t *testing.T) {
	for i := 0; i < 50; i++ {
		password, err := GeneratePassword()
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidatePassword(password); err != nil {
			t.Fatalf("生成的密码 %q 未通过校验: %v", password, err)
		}
	}
}

func TestLoginSuccessAndFailure(t *testing.T) {
	svc, db := newTestService(t)
	seedUser(t, db, "admin", "panel-test-2026")

	user, sess, err := svc.Login(t.Context(), "admin", "panel-test-2026", "1.1.1.1", "curl")
	if err != nil {
		t.Fatalf("正确凭据应登录成功: %v", err)
	}
	if user.Username != "admin" || sess.CSRFToken == "" {
		t.Fatalf("会话信息不完整: %+v", sess)
	}

	if _, _, err := svc.Login(t.Context(), "admin", "wrong-password-1", "2.2.2.2", "curl"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("错误密码应返回 ErrInvalidCredentials，实际 %v", err)
	}
	// An unknown user must produce the same message as a wrong password, or the
	// login form becomes a username oracle.
	if _, _, err := svc.Login(t.Context(), "ghost", "whatever-12", "2.2.2.2", "curl"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("不存在的用户应返回同样的错误，实际 %v", err)
	}
}

func TestLoginIsCaseInsensitiveOnUsername(t *testing.T) {
	svc, db := newTestService(t)
	seedUser(t, db, "Admin", "panel-test-2026")

	if _, _, err := svc.Login(t.Context(), "ADMIN", "panel-test-2026", "1.1.1.1", "curl"); err != nil {
		t.Errorf("用户名应大小写不敏感: %v", err)
	}
}

func TestLoginRejectsDisabledAccount(t *testing.T) {
	svc, db := newTestService(t)
	user := seedUser(t, db, "admin", "panel-test-2026")
	if err := db.SetUserDisabled(t.Context(), user.ID, true); err != nil {
		t.Fatal(err)
	}

	if _, _, err := svc.Login(t.Context(), "admin", "panel-test-2026", "1.1.1.1", "curl"); !errors.Is(err, ErrAccountDisabled) {
		t.Errorf("禁用账号应被拒绝，实际 %v", err)
	}
}

func TestLoginRateLimitPerIPAndUser(t *testing.T) {
	svc, db := newTestService(t)
	seedUser(t, db, "admin", "panel-test-2026")

	var lastErr error
	for i := 0; i < 12; i++ {
		_, _, lastErr = svc.Login(t.Context(), "admin", "wrong-password-1", "9.9.9.9", "curl")
	}
	if lastErr == nil || !contains(lastErr.Error(), "尝试次数过多") {
		t.Fatalf("连续失败后应被限流，实际 %v", lastErr)
	}

	// The limiter keys on ip|username, so another IP is unaffected — one user
	// fat-fingering a password must not lock out everyone behind the same NAT.
	if _, _, err := svc.Login(t.Context(), "admin", "panel-test-2026", "8.8.8.8", "curl"); err != nil {
		t.Errorf("其他来源地址不应受影响: %v", err)
	}
}

func TestChangePasswordInvalidatesSessions(t *testing.T) {
	svc, db := newTestService(t)
	user := seedUser(t, db, "admin", "panel-test-2026")

	_, sess, err := svc.Login(t.Context(), "admin", "panel-test-2026", "1.1.1.1", "curl")
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.ChangePassword(t.Context(), user, "wrong-password-1", "new-password-99", sess.ID); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("旧密码错误时应拒绝: %v", err)
	}
	if err := svc.ChangePassword(t.Context(), user, "panel-test-2026", "weak", sess.ID); !errors.Is(err, ErrWeakPassword) {
		t.Errorf("新密码过弱应被拒绝: %v", err)
	}

	if err := svc.ChangePassword(t.Context(), user, "panel-test-2026", "new-password-99", sess.ID); err != nil {
		t.Fatalf("修改密码失败: %v", err)
	}

	// A password change is usually a response to suspicion; every session must go.
	if _, err := db.SessionByID(t.Context(), sess.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error("修改密码后原会话应失效")
	}
	if _, _, err := svc.Login(t.Context(), "admin", "new-password-99", "1.1.1.1", "curl"); err != nil {
		t.Errorf("应能用新密码登录: %v", err)
	}
}

// ---------------------------------------------------------------- middleware

func guarded(svc *Service) http.Handler {
	return svc.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(Actor(r.Context())))
	}))
}

func TestRequireRejectsAnonymous(t *testing.T) {
	svc, _ := newTestService(t)

	rec := httptest.NewRecorder()
	guarded(svc).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/thing", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("无会话应返回 401，实际 %d", rec.Code)
	}
}

func TestRequireAllowsGetAndEnforcesCSRFOnWrites(t *testing.T) {
	svc, db := newTestService(t)
	seedUser(t, db, "admin", "panel-test-2026")
	_, sess, err := svc.Login(t.Context(), "admin", "panel-test-2026", "1.1.1.1", "curl")
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: "panel_session", Value: sess.ID}

	// Safe methods need no token.
	req := httptest.NewRequest(http.MethodGet, "/api/thing", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	guarded(svc).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "admin" {
		t.Fatalf("GET 应通过并注入用户: %d %q", rec.Code, rec.Body.String())
	}

	// SameSite alone has had too many bypasses to be the only defence for a tool
	// that can restart production services, so writes need the token too.
	req = httptest.NewRequest(http.MethodPost, "/api/thing", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	guarded(svc).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("缺少 CSRF token 的写请求应返回 403，实际 %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/thing", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", sess.CSRFToken)
	rec = httptest.NewRecorder()
	guarded(svc).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("携带正确 token 的写请求应通过，实际 %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/thing", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", "not-the-token")
	rec = httptest.NewRecorder()
	guarded(svc).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("错误的 token 应返回 403，实际 %d", rec.Code)
	}
}

// Browsers cannot set headers on a WebSocket handshake, so the token rides in
// the query string for that one route.
func TestRequireWSUsesQueryToken(t *testing.T) {
	svc, db := newTestService(t)
	seedUser(t, db, "admin", "panel-test-2026")
	_, sess, err := svc.Login(t.Context(), "admin", "panel-test-2026", "1.1.1.1", "curl")
	if err != nil {
		t.Fatal(err)
	}

	handler := svc.RequireWS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/terminal/ws?csrf="+sess.CSRFToken, nil)
	req.AddCookie(&http.Cookie{Name: "panel_session", Value: sess.ID})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("带正确 csrf 查询参数应通过，实际 %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/terminal/ws", nil)
	req.AddCookie(&http.Cookie{Name: "panel_session", Value: sess.ID})
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("缺少 csrf 参数应返回 403，实际 %d", rec.Code)
	}
}

func TestExpiredSessionIsRejected(t *testing.T) {
	svc, db := newTestService(t)
	user := seedUser(t, db, "admin", "panel-test-2026")

	sess, err := db.CreateSession(t.Context(), user.ID, -time.Minute, "1.1.1.1", "curl")
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/thing", nil)
	req.AddCookie(&http.Cookie{Name: "panel_session", Value: sess.ID})
	rec := httptest.NewRecorder()
	guarded(svc).ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("过期会话应返回 401，实际 %d", rec.Code)
	}
}

func TestSessionCookieHardening(t *testing.T) {
	svc, db := newTestService(t)
	svc.cfg.CookieSecure = true
	user := seedUser(t, db, "admin", "panel-test-2026")

	sess, err := db.CreateSession(t.Context(), user.ID, time.Hour, "1.1.1.1", "curl")
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	svc.SetSessionCookie(rec, sess)

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("应设置 1 个 cookie，实际 %d", len(cookies))
	}
	c := cookies[0]
	if !c.HttpOnly {
		t.Error("会话 cookie 必须是 HttpOnly")
	}
	if !c.Secure {
		t.Error("cookie_secure 打开时必须带 Secure")
	}
	if c.SameSite != http.SameSiteStrictMode {
		t.Error("会话 cookie 应为 SameSite=Strict")
	}
}

func TestClientIPPrefersForwardedFor(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:12345"
	if got := ClientIP(req); got != "10.0.0.1" {
		t.Errorf("无代理头时应取 RemoteAddr，实际 %q", got)
	}

	// The panel is expected to sit behind the very nginx it manages.
	req.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.1")
	if got := ClientIP(req); got != "203.0.113.7" {
		t.Errorf("应取 X-Forwarded-For 的第一跳，实际 %q", got)
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle ||
		len(needle) == 0 || indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}
