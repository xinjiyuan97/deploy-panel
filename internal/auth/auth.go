// Package auth handles password hashing, session cookies and the middleware
// that guards every API route except /api/auth/*.
//
// Threat model: the panel can restart nginx, run arbitrary shell commands and
// deploy binaries. A stolen session is game over, so the cookie is HttpOnly +
// SameSite=Strict and state-changing requests additionally require a CSRF token
// echoed in a header — SameSite alone has too many historical bypasses to be
// the only defence for this class of tool.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/bcrypt"

	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/store"
)

var (
	ErrInvalidCredentials = errors.New("用户名或密码不正确")
	ErrAccountDisabled    = errors.New("账号已被禁用")
	ErrWeakPassword       = errors.New("密码至少 10 位，且需包含字母和数字")
)

const csrfHeader = "X-CSRF-Token"

type ctxKey int

const (
	ctxUser ctxKey = iota
	ctxSession
)

type Service struct {
	store *store.Store
	cfg   config.SessionConfig

	limiter *rateLimiter

	challengeMu sync.Mutex
	challenges  map[string]loginChallenge
}

func New(s *store.Store, cfg config.SessionConfig) *Service {
	return &Service{
		store:      s,
		cfg:        cfg,
		limiter:    newRateLimiter(8, 5*time.Minute),
		challenges: make(map[string]loginChallenge),
	}
}

// hashCost is the bcrypt work factor. 12 is roughly 250ms on a modern server
// core: login is rare, brute force is not.
//
// It is a variable rather than a constant so tests can drop it. The full suite
// hashes and compares dozens of passwords, and at production cost under the race
// detector that alone took over a minute — slow tests get skipped, and skipped
// tests protect nothing.
const defaultHashCost = 12

var hashCost = defaultHashCost

// HashPassword is exported because the bootstrap path in main.go needs it
// before any Service exists.
func HashPassword(password string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(password), hashCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(b), nil
}

// ValidatePassword enforces a floor, not a policy. Length plus two character
// classes stops the "admin/admin123" installs without pushing people towards
// P@ssw0rd!-style passwords that are no stronger.
func ValidatePassword(password string) error {
	if len([]rune(password)) < 10 {
		return ErrWeakPassword
	}
	var hasLetter, hasDigit bool
	for _, r := range password {
		switch {
		case unicode.IsLetter(r):
			hasLetter = true
		case unicode.IsDigit(r):
			hasDigit = true
		}
	}
	if !hasLetter || !hasDigit {
		return ErrWeakPassword
	}
	return nil
}

// GeneratePassword produces the initial admin password printed at first start.
func GeneratePassword() (string, error) {
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	// base64 always yields both letters and digits at this length in practice,
	// but append a digit so ValidatePassword can never reject our own output.
	return base64.RawURLEncoding.EncodeToString(b) + "7", nil
}

// Login verifies credentials and mints a session.
func (s *Service) AuthenticatePassword(ctx context.Context, username, password, ip string) (*store.User, error) {
	if !s.limiter.allow(ip + "|" + strings.ToLower(username)) {
		return nil, errors.New("尝试次数过多，请稍后再试")
	}

	user, err := s.store.UserByName(ctx, username)
	if errors.Is(err, store.ErrNotFound) {
		// Spend the same time as a real comparison so the response time does not
		// reveal whether the username exists.
		_ = bcrypt.CompareHashAndPassword([]byte("$2a$12$"+strings.Repeat("x", 53)), []byte(password))
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if user.Disabled {
		return nil, ErrAccountDisabled
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}

	s.limiter.reset(ip + "|" + strings.ToLower(username))
	return user, nil
}

func (s *Service) CreateLoginSession(ctx context.Context, user *store.User, ip, userAgent string) (*store.Session, error) {
	sess, err := s.store.CreateSession(ctx, user.ID, time.Duration(s.cfg.TTL), ip, userAgent)
	if err != nil {
		return nil, err
	}
	_ = s.store.TouchLogin(ctx, user.ID)
	return sess, nil
}

// Login is retained for callers and tests that do not need a 2FA challenge.
func (s *Service) Login(ctx context.Context, username, password, ip, userAgent string) (*store.User, *store.Session, error) {
	user, err := s.AuthenticatePassword(ctx, username, password, ip)
	if err != nil {
		return nil, nil, err
	}
	sess, err := s.CreateLoginSession(ctx, user, ip, userAgent)
	if err != nil {
		return nil, nil, err
	}
	return user, sess, nil
}

func VerifyUserPassword(user *store.User, password string) error {
	if user == nil || bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)) != nil {
		return ErrInvalidCredentials
	}
	return nil
}

func (s *Service) Logout(ctx context.Context, sessionID string) error {
	return s.store.DeleteSession(ctx, sessionID)
}

// ChangePassword rotates the hash and invalidates every other session for the
// user — a password change is usually a response to suspicion.
func (s *Service) ChangePassword(ctx context.Context, user *store.User, oldPassword, newPassword, keepSessionID string) error {
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(oldPassword)); err != nil {
		return ErrInvalidCredentials
	}
	if err := ValidatePassword(newPassword); err != nil {
		return err
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	if err := s.store.UpdatePassword(ctx, user.ID, hash); err != nil {
		return err
	}
	if err := s.store.DeleteUserSessions(ctx, user.ID); err != nil {
		return err
	}
	return nil
}

// ---------------------------------------------------------------- cookies

func (s *Service) SetSessionCookie(w http.ResponseWriter, sess *store.Session) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.CookieName,
		Value:    sess.ID,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteStrictMode,
		Expires:  sess.ExpiresAt,
	})
}

func (s *Service) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

// ---------------------------------------------------------------- middleware

// Require rejects unauthenticated requests and, for anything other than GET or
// HEAD, requires a matching CSRF token.
func (s *Service) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, sess, err := s.authenticate(r)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "未登录或会话已过期")
			return
		}

		if !isSafeMethod(r.Method) && !s.checkCSRF(r, sess) {
			writeError(w, http.StatusForbidden, "CSRF 校验失败，请刷新页面重试")
			return
		}

		ctx := context.WithValue(r.Context(), ctxUser, user)
		ctx = context.WithValue(ctx, ctxSession, sess)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireWS authenticates a WebSocket upgrade. Browsers do not let JS set
// headers on a WebSocket handshake, so the CSRF token travels as a query
// parameter instead; Origin is checked separately by the upgrader.
func (s *Service) RequireWS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, sess, err := s.authenticate(r)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "未登录或会话已过期")
			return
		}
		token := r.URL.Query().Get("csrf")
		if subtle.ConstantTimeCompare([]byte(token), []byte(sess.CSRFToken)) != 1 {
			writeError(w, http.StatusForbidden, "CSRF 校验失败")
			return
		}
		ctx := context.WithValue(r.Context(), ctxUser, user)
		ctx = context.WithValue(ctx, ctxSession, sess)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Service) authenticate(r *http.Request) (*store.User, *store.Session, error) {
	cookie, err := r.Cookie(s.cfg.CookieName)
	if err != nil || cookie.Value == "" {
		return nil, nil, errors.New("no session cookie")
	}
	sess, err := s.store.SessionByID(r.Context(), cookie.Value)
	if err != nil {
		return nil, nil, err
	}
	user, err := s.store.UserByID(r.Context(), sess.UserID)
	if err != nil {
		return nil, nil, err
	}
	if user.Disabled {
		return nil, nil, ErrAccountDisabled
	}
	return user, sess, nil
}

func (s *Service) checkCSRF(r *http.Request, sess *store.Session) bool {
	token := r.Header.Get(csrfHeader)
	if token == "" {
		token = r.FormValue("csrf_token")
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(sess.CSRFToken)) == 1
}

func isSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// UserFrom returns the authenticated user, or nil outside a guarded route.
func UserFrom(ctx context.Context) *store.User {
	u, _ := ctx.Value(ctxUser).(*store.User)
	return u
}

func SessionFrom(ctx context.Context) *store.Session {
	s, _ := ctx.Value(ctxSession).(*store.Session)
	return s
}

// Actor is the username to record in audit entries.
func Actor(ctx context.Context) string {
	if u := UserFrom(ctx); u != nil {
		return u.Username
	}
	return "system"
}

// ClientIP prefers X-Forwarded-For's first hop, since the panel is expected to
// sit behind the very nginx it manages.
func ClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if i := strings.IndexByte(xff, ','); i > 0 {
			return strings.TrimSpace(xff[:i])
		}
		return strings.TrimSpace(xff)
	}
	if xr := r.Header.Get("X-Real-IP"); xr != "" {
		return strings.TrimSpace(xr)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	fmt.Fprintf(w, `{"error":%q}`, msg)
}
