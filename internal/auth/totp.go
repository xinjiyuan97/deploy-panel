package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" // RFC 6238's interoperable default for authenticator apps.
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var ErrInvalidTOTP = errors.New("动态验证码不正确或已过期")

func GenerateTOTPSecret() (string, error) {
	secret := make([]byte, 20)
	if _, err := rand.Read(secret); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret), nil
}

func TOTPUri(issuer, account, secret string) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	query := url.Values{
		"secret":    {secret},
		"issuer":    {issuer},
		"algorithm": {"SHA1"},
		"digits":    {"6"},
		"period":    {"30"},
	}
	return "otpauth://totp/" + label + "?" + query.Encode()
}

func VerifyTOTP(secret, code string, at time.Time) bool {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return false
	}
	if _, err := strconv.Atoi(code); err != nil {
		return false
	}
	for offset := int64(-1); offset <= 1; offset++ {
		expected, err := totpCode(secret, at.Unix()/30+offset)
		if err == nil && subtle.ConstantTimeCompare([]byte(code), []byte(expected)) == 1 {
			return true
		}
	}
	return false
}

func totpCode(secret string, counter int64) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(secret))
	if err != nil {
		return "", err
	}
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], uint64(counter))
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(message[:])
	digest := mac.Sum(nil)
	offset := digest[len(digest)-1] & 0x0f
	value := binary.BigEndian.Uint32(digest[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1_000_000), nil
}

type loginChallenge struct {
	userID    int64
	ip        string
	userAgent string
	expiresAt time.Time
	attempts  int
}

func (s *Service) NewLoginChallenge(userID int64, ip, userAgent string) (string, error) {
	token, err := randomChallengeToken()
	if err != nil {
		return "", err
	}
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	now := time.Now()
	for key, challenge := range s.challenges {
		if now.After(challenge.expiresAt) {
			delete(s.challenges, key)
		}
	}
	s.challenges[token] = loginChallenge{
		userID: userID, ip: ip, userAgent: userAgent, expiresAt: now.Add(5 * time.Minute),
	}
	return token, nil
}

func randomChallengeToken() (string, error) {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(data), nil
}

// ConsumeLoginChallenge validates the challenge and spends one of five code
// attempts. A valid code calls CompleteLoginChallenge below; failed codes may
// be retried without forcing the operator to type the password again.
func (s *Service) ConsumeLoginChallenge(token, ip, userAgent string) (int64, error) {
	s.challengeMu.Lock()
	challenge, ok := s.challenges[token]
	if !ok || time.Now().After(challenge.expiresAt) {
		delete(s.challenges, token)
		s.challengeMu.Unlock()
		return 0, errors.New("二步验证已过期，请重新输入密码")
	}
	if challenge.ip != ip || challenge.userAgent != userAgent {
		delete(s.challenges, token)
		s.challengeMu.Unlock()
		return 0, errors.New("二步验证请求来源不一致，请重新登录")
	}
	challenge.attempts++
	if challenge.attempts >= 5 {
		delete(s.challenges, token)
	} else {
		s.challenges[token] = challenge
	}
	s.challengeMu.Unlock()
	return challenge.userID, nil
}

func (s *Service) CompleteLoginChallenge(token string) {
	s.challengeMu.Lock()
	delete(s.challenges, token)
	s.challengeMu.Unlock()
}
