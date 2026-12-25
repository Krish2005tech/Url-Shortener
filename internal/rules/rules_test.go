package rules

import (
	"bytes"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
)

const self = "go.krish.codes"

func TestCheckCode(t *testing.T) {
	ok := []string{"a", "Z", "0", "abc", "ABC", "a-b_c", "12345678", "-", "_", "MakeIt", "apis", "admins"}
	for _, c := range ok {
		if err := CheckCode(c); err != nil {
			t.Errorf("CheckCode(%q) = %v, want nil", c, err)
		}
	}
	bad := map[string]error{
		"":          ErrCodeInvalid,
		"123456789": ErrCodeInvalid, // 9 characters
		"a b":       ErrCodeInvalid,
		"a.b":       ErrCodeInvalid,
		"a/b":       ErrCodeInvalid,
		"héllo":     ErrCodeInvalid,
		"a%20":      ErrCodeInvalid,
		"make":      ErrCodeReserved,
		"MAKE":      ErrCodeReserved,
		"Admin":     ErrCodeReserved,
		"api":       ErrCodeReserved,
		"aSSets":    ErrCodeReserved,
		"HealthZ":   ErrCodeReserved,
	}
	for c, want := range bad {
		if err := CheckCode(c); !errors.Is(err, want) {
			t.Errorf("CheckCode(%q) = %v, want %v", c, err, want)
		}
	}
}

func TestRandomCode(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		c, err := RandomCode(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if len(c) != RandomCodeLen {
			t.Fatalf("len(%q) = %d", c, len(c))
		}
		for j := 0; j < len(c); j++ {
			if !strings.Contains(Alphabet, c[j:j+1]) {
				t.Fatalf("%q has a character outside base62", c)
			}
		}
		seen[c] = true
	}
	if len(seen) < 199 {
		t.Fatalf("only %d distinct codes out of 200", len(seen))
	}
}

func TestRandomCodeRejectsBiasedBytes(t *testing.T) {
	// 248..255 must be skipped; 0 → '0', 61 → 'z', 62 → '0' again.
	src := append(bytes.Repeat([]byte{255, 250, 248}, 3), 0, 61, 62, 10, 36, 1, 2)
	src = append(src, make([]byte, 32)...)
	c, err := RandomCode(bytes.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if c != "0z0Aa12" {
		t.Fatalf("got %q", c)
	}
}

func TestCheckURL(t *testing.T) {
	ok := []string{
		"http://example.com",
		"https://example.com/path?q=1&r=2#frag",
		"HTTPS://Example.COM/",
		"https://example.com:8443/x",
		"https://xn--bcher-kva.example/",
		"http://192.0.2.1/",
		"https://[2001:db8::1]/",
		"https://sub.go.krish.codes/", // another host, not a loop
		"https://example.com/go.krish.codes",
		"  https://example.com/trimmed  ",
		"https://example.com/" + strings.Repeat("a", MaxURLLen-len("https://example.com/")),
	}
	for _, u := range ok {
		got, err := CheckURL(u, self)
		if err != nil {
			t.Errorf("CheckURL(%q) = %v, want nil", u, err)
		}
		if got != strings.TrimSpace(u) {
			t.Errorf("CheckURL(%q) changed the URL to %q", u, got)
		}
	}

	bad := map[string]error{
		"":                                     ErrURLInvalid,
		"   ":                                  ErrURLInvalid,
		"javascript:alert(1)":                  ErrURLInvalid,
		"JavaScript:alert(1)":                  ErrURLInvalid,
		"javascript://example.com/%0aalert(1)": ErrURLInvalid,
		"data:text/html,<script>alert(1)</script>":              ErrURLInvalid,
		"vbscript:msgbox(1)":                                    ErrURLInvalid,
		"file:///etc/passwd":                                    ErrURLInvalid,
		"ftp://example.com/":                                    ErrURLInvalid,
		"//example.com/":                                        ErrURLInvalid,
		"/relative":                                             ErrURLInvalid,
		"example.com":                                           ErrURLInvalid,
		"http:example.com":                                      ErrURLInvalid,
		"http:///path":                                          ErrURLInvalid,
		"https://exa mple.com/":                                 ErrURLInvalid,
		"https://example.com/\nx":                               ErrURLInvalid,
		"https://example.com\\@go.krish.codes":                  ErrURLInvalid,
		"https://user:pw@example.com/":                          ErrURLUserInfo,
		"https://example.com@evil.example/":                     ErrURLUserInfo,
		"https://bücher.example/":                               ErrURLHostASCII,
		"https://go.krish.codes/abc":                            ErrSelfLink,
		"http://go.krish.codes":                                 ErrSelfLink,
		"https://GO.Krish.Codes/abc":                            ErrSelfLink,
		"https://go.krish.codes./abc":                           ErrSelfLink,
		"https://go.krish.codes:443/abc":                        ErrSelfLink,
		"https://go.krish.codes:8443/abc":                       ErrSelfLink,
		"https://go%2Ekrish.codes/abc":                          ErrURLInvalid, // Go refuses % in a host, so this never reaches the loop check
		"https://example.com/" + strings.Repeat("a", MaxURLLen): ErrURLTooLong,
	}
	for u, want := range bad {
		if _, err := CheckURL(u, self); !errors.Is(err, want) {
			t.Errorf("CheckURL(%q) = %v, want %v", u, err, want)
		}
	}
}
