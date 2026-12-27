package migrate

import (
	"crypto/rand"
	"errors"
	"io"
	"math/big"
	"strings"
	"testing"
)

// failingReader always errors, so it deterministically exercises
// generatePassword's rand.Int failure branch without depending on a real
// randomness failure ever occurring.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

func TestGeneratePassword_RandError(t *testing.T) {
	orig := rand.Reader
	rand.Reader = failingReader{}
	defer func() { rand.Reader = orig }()

	if _, err := generatePassword(); err == nil {
		t.Fatal("expected an error when the random source fails")
	}
}

func TestGeneratePassword(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 50; i++ {
		pw, err := generatePassword()
		if err != nil {
			t.Fatalf("generatePassword: %v", err)
		}
		if len(pw) != generatedPasswordLen {
			t.Fatalf("length = %d, want %d", len(pw), generatedPasswordLen)
		}
		if len(pw) < 12 {
			t.Fatalf("password %q is shorter than 12 characters", pw)
		}
		if !strings.ContainsAny(pw, passwordUppercase) || !strings.ContainsAny(pw, passwordLowercase) || !strings.ContainsAny(pw, passwordDigits) {
			t.Fatalf("password %q misses a required character class", pw)
		}
		for _, r := range pw {
			if !strings.ContainsRune(passwordAlphabet, r) {
				t.Fatalf("password %q contains out-of-alphabet rune %q", pw, r)
			}
		}
		if seen[pw] {
			t.Fatalf("generated a duplicate password %q — not random", pw)
		}
		seen[pw] = true
	}
}

func TestGeneratePassword_ShuffleRandError(t *testing.T) {
	orig := randomInt
	defer func() { randomInt = orig }()
	calls := 0
	randomInt = func(io.Reader, *big.Int) (*big.Int, error) {
		calls++
		if calls > generatedPasswordLen {
			return nil, errors.New("no entropy")
		}
		return big.NewInt(0), nil
	}
	if _, err := generatePassword(); err == nil {
		t.Fatal("expected an error when the random source fails during shuffling")
	}
}
