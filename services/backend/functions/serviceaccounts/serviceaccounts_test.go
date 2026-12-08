package serviceaccounts

import (
	"strings"
	"testing"
)

func TestNewToken(t *testing.T) {
	token, hash, preview, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if !IsToken(token) || !strings.HasPrefix(token, preview) || len(preview) >= len(token) {
		t.Fatalf("unexpected token %q / preview %q", token, preview)
	}
	if hash != Hash(token) || hash == token || strings.Contains(hash, token[len(TokenPrefix):]) {
		t.Fatal("hash must be derived from, but not contain, the token")
	}
	other, _, _, _ := NewToken()
	if other == token {
		t.Fatal("tokens must be random")
	}
	if IsToken("eyJhbGciOiJIUzI1NiJ9.x.y") {
		t.Fatal("JWTs are not service account tokens")
	}
}
