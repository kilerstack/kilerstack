package backup

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/kilerstack/kilerstack/internal/names"
)

// Encryption of the meta DB copy that goes off the server. The meta DB holds
// every project's JWT secret, API keys and SMTP/OAuth secrets, so its bucket
// copy is encrypted with a key that the bucket never sees:
//
//	KILERSTACK_BACKUP_ENCRYPTION_KEY   a long random string (openssl rand -base64 32)
//
// Keep the key somewhere other than the server (a password manager). Without
// it the meta copy in the bucket cannot be read. `kilerstack backup decrypt`
// opens a file. Without the setting the meta backup stays on the local disk.
//
// File format: "KSENC1\n" | 12-byte nonce | AES-256-GCM(SHA-256(key), nonce, plaintext).
// The meta dump is small (megabytes), so the whole file is sealed at once.

const (
	encMagic   = "KSENC1\n"
	maxEncSize = 512 << 20 // refuse to load larger files into memory
)

// encryptionKey returns the configured key, or "" when none is set.
func encryptionKey() string {
	return strings.TrimSpace(names.Getenv("KILERSTACK_BACKUP_ENCRYPTION_KEY"))
}

func gcmFor(key string) (cipher.AEAD, error) {
	if len(key) < 16 {
		return nil, errors.New("KILERSTACK_BACKUP_ENCRYPTION_KEY is too short (use at least 16 characters, e.g. openssl rand -base64 32)")
	}
	k := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// encryptFile writes src sealed with key to dest (mode 0600).
func encryptFile(key, src, dest string) error {
	aead, err := gcmFor(key)
	if err != nil {
		return err
	}
	plain, err := readLimited(src)
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	out := append([]byte(encMagic), nonce...)
	out = aead.Seal(out, nonce, plain, []byte(encMagic))
	return os.WriteFile(dest, out, 0o600)
}

// DecryptFile opens a file made by encryptFile and writes the plaintext to dest (mode 0600).
func DecryptFile(key, src, dest string) error {
	aead, err := gcmFor(key)
	if err != nil {
		return err
	}
	data, err := readLimited(src)
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(data, []byte(encMagic)) || len(data) < len(encMagic)+aead.NonceSize() {
		return errors.New("not a kilerstack encrypted backup file")
	}
	rest := data[len(encMagic):]
	nonce, sealed := rest[:aead.NonceSize()], rest[aead.NonceSize():]
	plain, err := aead.Open(nil, nonce, sealed, []byte(encMagic))
	if err != nil {
		return errors.New("cannot decrypt: wrong key or damaged file")
	}
	return os.WriteFile(dest, plain, 0o600)
}

func readLimited(p string) ([]byte, error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if st.Size() > maxEncSize {
		return nil, fmt.Errorf("%s is %d bytes; the limit for an encrypted file is %d", p, st.Size(), maxEncSize)
	}
	return os.ReadFile(p)
}
