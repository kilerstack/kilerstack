package backup

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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
// The key is SHA-256 of the setting. Files are written in the stream format below;
// DecryptFile also reads the first format "KSENC1\n" | nonce | one sealed block.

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

// Stream format (KSENC2), for every file this version writes, also dumps of many GB:
//
//	"KSENC2\n" | 8-byte random prefix | chunk... ; chunk = 4-byte big-endian length | AES-GCM(ciphertext)
//
// A chunk holds up to 1 MiB of plaintext. Its nonce is prefix || chunk number, and its
// additional data is the magic plus a byte that marks the last chunk, so chunks cannot be
// reordered, dropped or cut off at the end without the decryption failing.
const (
	encMagic2 = "KSENC2\n"
	encChunk  = 1 << 20
)

// encryptFile writes src sealed with key to dest (mode 0600), in the stream format.
func encryptFile(key, src, dest string) error {
	aead, err := gcmFor(key)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(out, 1<<20)
	err = sealStream(aead, bufio.NewReaderSize(in, encChunk), bw)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dest)
	}
	return err
}

func sealStream(aead cipher.AEAD, r io.Reader, w io.Writer) error {
	prefix := make([]byte, 8)
	if _, err := rand.Read(prefix); err != nil {
		return err
	}
	if _, err := w.Write(append([]byte(encMagic2), prefix...)); err != nil {
		return err
	}
	buf, next := make([]byte, encChunk), make([]byte, encChunk)
	n, err := io.ReadFull(r, buf)
	for counter := uint32(0); ; counter++ {
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		// Read ahead to learn whether this chunk is the last one.
		m, nerr := 0, io.EOF
		if err == nil {
			m, nerr = io.ReadFull(r, next)
		}
		last := m == 0 && (nerr == io.EOF || nerr == io.ErrUnexpectedEOF)
		sealed := aead.Seal(nil, chunkNonce(prefix, counter), buf[:n], chunkAD(last))
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(sealed)))
		if _, err := w.Write(l[:]); err != nil {
			return err
		}
		if _, err := w.Write(sealed); err != nil {
			return err
		}
		if last {
			return nil
		}
		if counter == ^uint32(0) {
			return errors.New("file too large to encrypt")
		}
		buf, next = next, buf
		n, err = m, nerr
	}
}

func chunkNonce(prefix []byte, counter uint32) []byte {
	nonce := make([]byte, 12)
	copy(nonce, prefix)
	binary.BigEndian.PutUint32(nonce[8:], counter)
	return nonce
}

func chunkAD(last bool) []byte {
	if last {
		return []byte(encMagic2 + "\x01")
	}
	return []byte(encMagic2 + "\x00")
}

func openStream(aead cipher.AEAD, r *bufio.Reader, w io.Writer) error {
	prefix := make([]byte, 8)
	if _, err := io.ReadFull(r, prefix); err != nil {
		return errors.New("damaged file: no header")
	}
	readChunk := func() ([]byte, error) {
		var l [4]byte
		if _, err := io.ReadFull(r, l[:]); err != nil {
			return nil, err
		}
		size := binary.BigEndian.Uint32(l[:])
		if size > encChunk+uint32(aead.Overhead()) {
			return nil, errors.New("damaged file: bad chunk size")
		}
		c := make([]byte, size)
		if _, err := io.ReadFull(r, c); err != nil {
			return nil, errors.New("damaged file: short chunk")
		}
		return c, nil
	}
	cur, err := readChunk()
	if err != nil {
		return errors.New("damaged file: no data")
	}
	for counter := uint32(0); ; counter++ {
		nxt, nerr := readChunk()
		last := nerr == io.EOF
		if nerr != nil && !last {
			return nerr
		}
		plain, err := aead.Open(nil, chunkNonce(prefix, counter), cur, chunkAD(last))
		if err != nil {
			return errors.New("cannot decrypt: wrong key or damaged file")
		}
		if _, err := w.Write(plain); err != nil {
			return err
		}
		if last {
			return nil
		}
		cur = nxt
	}
}

// DecryptFile opens a file made by encryptFile (or the older whole-file format) and
// writes the plaintext to dest (mode 0600). A failed decryption leaves no dest file.
func DecryptFile(key, src, dest string) error {
	aead, err := gcmFor(key)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	br := bufio.NewReaderSize(in, 1<<20)
	head, _ := br.Peek(len(encMagic2))
	switch string(head) {
	case encMagic2:
		_, _ = br.Discard(len(encMagic2))
		tmp := dest + ".part"
		out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		bw := bufio.NewWriterSize(out, 1<<20)
		err = openStream(aead, br, bw)
		if err == nil {
			err = bw.Flush()
		}
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(tmp)
			return err
		}
		return os.Rename(tmp, dest)
	case encMagic:
		return decryptWhole(aead, src, dest)
	}
	return errors.New("not a kilerstack encrypted backup file")
}

// decryptWhole opens the first format (KSENC1: one sealed block, small files only).
func decryptWhole(aead cipher.AEAD, src, dest string) error {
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
