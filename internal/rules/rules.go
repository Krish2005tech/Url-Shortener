// Package rules holds the validation rules for short codes and target URLs.
// The same rules apply to /make and to edits in /admin.
package rules

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
)

const (
	MaxCodeLen    = 8
	RandomCodeLen = 7
	MaxURLLen     = 2048
)

// Alphabet is the base62 alphabet used for random codes.
const Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// Reserved codes would hide a route of the app. They are compared ignoring case.
var Reserved = []string{"make", "admin", "api", "assets", "healthz"}

var (
	ErrCodeInvalid  = errors.New("the code must be 1-8 characters: letters, digits, - and _")
	ErrCodeReserved = errors.New("this code is reserved")
	ErrURLInvalid   = errors.New("enter an absolute http:// or https:// URL")
	ErrURLTooLong   = fmt.Errorf("the URL must be at most %d characters", MaxURLLen)
	ErrSelfLink     = errors.New("links to this shortener are not allowed, because they would loop")
	ErrURLUserInfo  = errors.New("URLs with a user name or password (user@host) are not allowed")
	ErrURLHostASCII = errors.New("write international domain names in their xn-- (punycode) form")
)

func isCodeChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

// IsReserved reports whether code is reserved, ignoring case.
func IsReserved(code string) bool {
	for _, r := range Reserved {
		if strings.EqualFold(code, r) {
			return true
		}
	}
	return false
}

// CheckCode validates a code exactly as given. It never changes it.
func CheckCode(code string) error {
	if len(code) < 1 || len(code) > MaxCodeLen {
		return ErrCodeInvalid
	}
	for i := 0; i < len(code); i++ {
		if !isCodeChar(code[i]) {
			return ErrCodeInvalid
		}
	}
	if IsReserved(code) {
		return ErrCodeReserved
	}
	return nil
}

// RandomCode returns a random base62 code of RandomCodeLen characters read from r, which should
// be crypto/rand.Reader. It uses rejection sampling so every character is equally likely.
// The result may be reserved; callers check that like any collision.
func RandomCode(r io.Reader) (string, error) {
	const limit = 256 - 256%len(Alphabet) // 248: bytes at or above this would bias the result
	out := make([]byte, 0, RandomCodeLen)
	buf := make([]byte, 16)
	for len(out) < RandomCodeLen {
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", fmt.Errorf("random: %w", err)
		}
		for _, b := range buf {
			if int(b) < limit && len(out) < RandomCodeLen {
				out = append(out, Alphabet[int(b)%len(Alphabet)])
			}
		}
	}
	return string(out), nil
}

// NormalizeHost lowercases a host name and drops trailing dots ("GO.krish.codes." → "go.krish.codes").
func NormalizeHost(h string) string {
	return strings.TrimRight(strings.ToLower(h), ".")
}

// CheckURL validates a target URL and returns it with surrounding spaces removed.
// selfHost is the shortener's own host name; links to it are refused to prevent loops.
func CheckURL(raw, selfHost string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ErrURLInvalid
	}
	if len(s) > MaxURLLen {
		return "", ErrURLTooLong
	}
	for i := 0; i < len(s); i++ {
		// Control characters and spaces never belong in a URL. Backslashes are refused because
		// browsers read them as "/", so the browser and this check could see different hosts.
		if c := s[i]; c <= ' ' || c == 0x7f || c == '\\' {
			return "", ErrURLInvalid
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", ErrURLInvalid
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return "", ErrURLInvalid // also refuses javascript:, data:, file:, ftp:, relative URLs
	}
	if u.Opaque != "" || u.Host == "" {
		return "", ErrURLInvalid // "http:example.com" or "http:///path"
	}
	if u.User != nil {
		return "", ErrURLUserInfo
	}
	host := u.Hostname()
	if host == "" {
		return "", ErrURLInvalid
	}
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			return "", ErrURLHostASCII
		}
	}
	if selfHost != "" && NormalizeHost(host) == NormalizeHost(selfHost) {
		return "", ErrSelfLink
	}
	return s, nil
}
