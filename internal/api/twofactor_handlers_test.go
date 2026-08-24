package api

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/xinjiyuan97/deployment/internal/auth"
	"github.com/xinjiyuan97/deployment/internal/config"
	"github.com/xinjiyuan97/deployment/internal/store"
)

func TestTwoFactorLoginChallengeCreatesSessionOnlyAfterValidCode(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hash, err := bcrypt.GenerateFromPassword([]byte("panel-test-2026"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	user, err := db.CreateUser(t.Context(), "admin", string(hash), "admin")
	if err != nil {
		t.Fatal(err)
	}
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	if err := db.SavePendingTOTP(t.Context(), user.ID, secret); err != nil {
		t.Fatal(err)
	}
	if err := db.EnableTOTP(t.Context(), user.ID); err != nil {
		t.Fatal(err)
	}
	sessionCfg := config.SessionConfig{
		TTL: config.Duration(time.Hour), CookieName: "panel_session", CookieSecure: false,
	}
	server := &Server{store: db, auth: auth.New(db, sessionCfg), cfg: config.Config{Session: sessionCfg}}

	loginReq := request(`{"username":"admin","password":"panel-test-2026"}`)
	loginReq.Header.Set("User-Agent", "2fa-test")
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("password step failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var challenge loginResponse
	if err := json.Unmarshal(loginRec.Body.Bytes(), &challenge); err != nil {
		t.Fatal(err)
	}
	if !challenge.Requires2FA || challenge.ChallengeToken == "" || challenge.User != nil {
		t.Fatalf("unexpected challenge response: %+v", challenge)
	}
	if len(loginRec.Result().Cookies()) != 0 {
		t.Fatal("password step must not create a session cookie")
	}

	code := testTOTPCode(t, secret, time.Now().Unix()/30)
	verifyReq := request(fmt.Sprintf(`{"challenge_token":%q,"code":%q}`, challenge.ChallengeToken, code))
	verifyReq.Header.Set("User-Agent", "2fa-test")
	verifyRec := httptest.NewRecorder()
	server.handleVerifyTwoFactorLogin(verifyRec, verifyReq)
	if verifyRec.Code != 200 {
		t.Fatalf("2FA step failed: %d %s", verifyRec.Code, verifyRec.Body.String())
	}
	if len(verifyRec.Result().Cookies()) != 1 || verifyRec.Result().Cookies()[0].Name != "panel_session" {
		t.Fatal("valid 2FA code did not create the session cookie")
	}
}

func testTOTPCode(t *testing.T, secret string, counter int64) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], uint64(counter))
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(message[:])
	digest := mac.Sum(nil)
	offset := digest[len(digest)-1] & 0x0f
	value := binary.BigEndian.Uint32(digest[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1_000_000)
}
