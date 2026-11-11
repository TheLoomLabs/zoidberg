package sqlexec

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
)

// scramIterations matches PostgreSQL's default scram_iterations.
const scramIterations = 4096

// ScramSHA256 returns the SCRAM-SHA-256 verifier PostgreSQL stores for
// password, for use as CREATE ROLE ... PASSWORD (quoted with Literal). The
// server stores it as given and never sees the password, so the password
// can't end up in the server log, as a cleartext PASSWORD can when the
// statement fails or DDL is logged.
//
// Only ASCII passwords without NUL bytes are accepted. PostgreSQL and its clients normalize
// non-ASCII passwords (SASLprep) before hashing, and not all clients do it
// the same way, so a verifier for a non-ASCII password might not match the
// password a client sends.
func ScramSHA256(password string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	return scramVerifier(password, salt, scramIterations)
}

func scramVerifier(password string, salt []byte, iterations int) (string, error) {
	for _, c := range []byte(password) {
		if c == 0 || c >= 0x80 {
			return "", errors.New("sqlexec: SCRAM verifiers support ASCII passwords without NUL only")
		}
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("sqlexec: SCRAM verifier: %w", err)
	}
	clientKey := hmacSHA256(salted, "Client Key")
	storedKey := sha256.Sum256(clientKey)
	serverKey := hmacSHA256(salted, "Server Key")
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations, b64(salt), b64(storedKey[:]), b64(serverKey)), nil
}

func hmacSHA256(key []byte, msg string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(msg))
	return h.Sum(nil)
}
