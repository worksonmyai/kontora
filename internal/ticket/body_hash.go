package ticket

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

var ErrBodyChanged = errors.New("ticket body changed; read the current body before retrying")

// BodyHash returns the lowercase SHA-256 digest of the stored markdown body.
func BodyHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func ValidBodyHash(hash string) bool {
	if len(hash) != 2*sha256.Size {
		return false
	}
	for _, c := range hash {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
