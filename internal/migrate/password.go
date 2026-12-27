package migrate

import (
	"crypto/rand"
	"fmt"
	"math/big"
)

// passwordAlphabet is the character set for generated SIP credential passwords:
// letters and digits only, so the secret needs no escaping wherever it is later
// serialized (SIP digest, config, storage).
const passwordAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

const (
	passwordUppercase = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	passwordLowercase = "abcdefghijklmnopqrstuvwxyz"
	passwordDigits    = "0123456789"
)

// generatedPasswordLen is the length of a generated SIP credential password.
const generatedPasswordLen = 20

// randomInt is crypto/rand.Int, overridable in tests to exercise failure paths.
var randomInt = rand.Int

func randomChar(alphabet string) (byte, error) {
	n, err := randomInt(rand.Reader, big.NewInt(int64(len(alphabet))))
	if err != nil {
		return 0, fmt.Errorf("generate password: %w", err)
	}
	return alphabet[n.Int64()], nil
}

// generatePassword returns a cryptographically-random password that satisfies
// VoiceML's SIP credential rule: at least 12 characters including a number, an
// uppercase letter and a lowercase letter. Its length is generatedPasswordLen.
//
// IMPORTANT: this tool never reads or copies a Twilio credential's password —
// Twilio does not expose it. Migrated credentials get a brand-new secret minted
// here on the VoiceML side; the caller is responsible for reporting it so the
// operator can redistribute it to devices. The plaintext is returned to the
// caller and is never written to disk by this package.
func generatePassword() (string, error) {
	b := make([]byte, generatedPasswordLen)
	required := []string{passwordLowercase, passwordUppercase, passwordDigits}
	for i := 0; i < generatedPasswordLen; i++ {
		alphabet := passwordAlphabet
		if i < len(required) {
			alphabet = required[i]
		}
		ch, err := randomChar(alphabet)
		if err != nil {
			return "", err
		}
		b[i] = ch
	}
	for i := len(b) - 1; i > 0; i-- {
		n, err := randomInt(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", fmt.Errorf("generate password: %w", err)
		}
		j := int(n.Int64())
		b[i], b[j] = b[j], b[i]
	}
	return string(b), nil
}
