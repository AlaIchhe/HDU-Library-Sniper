package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	SchemeEnv       = "aes256gcm-env"
	SchemeKeyring   = "aes256gcm-keyring"
	SchemeFile      = "aes256gcm-file"
	SchemeEphemeral = "aes256gcm-ephemeral"

	keyringMasterKeyName = "master-key"
)

// ErrKeyNotFound indicates that a Keyring does not yet hold the requested key.
var ErrKeyNotFound = errors.New("keyring key not found")

// Keyring abstracts an OS-backed secret store (such as mygo.Secrets on desktop).
type Keyring interface {
	Get(key string) ([]byte, error)
	Set(key string, value []byte) error
}

// SecretStore seals and unseals persisted credentials using AES-256-GCM.
// It never silently falls back to plaintext storage.
type SecretStore struct {
	key    []byte
	scheme string
}

// OpenSecretStore loads the encryption key from HDU_SNIPER_SECRET_KEY or dataDir/.secret.key.
// When dataDir is empty (in-memory tests), it generates an ephemeral random 256-bit key.
func OpenSecretStore(dataDir string) (*SecretStore, error) {
	return OpenSecretStoreWithKeyring(dataDir, nil)
}

// OpenSecretStoreWithKeyring prefers HDU_SNIPER_SECRET_KEY, then an OS-backed Keyring
// (seamlessly migrating any existing dataDir/.secret.key into the keyring and removing
// the legacy file on success), and gracefully falls back to dataDir/.secret.key when
// the keyring is unavailable (e.g. headless Linux without a Secret Service daemon).
func OpenSecretStoreWithKeyring(dataDir string, kr Keyring) (*SecretStore, error) {
	if env := strings.TrimSpace(os.Getenv("HDU_SNIPER_SECRET_KEY")); env != "" {
		sum := sha256.Sum256([]byte(env))
		return &SecretStore{key: sum[:], scheme: SchemeEnv}, nil
	}
	if kr != nil {
		if key, ok := loadOrMigrateKeyringKey(dataDir, kr); ok {
			return &SecretStore{key: key, scheme: SchemeKeyring}, nil
		}
	}
	if dataDir != "" {
		key, err := loadOrCreateKeyFile(filepath.Join(dataDir, ".secret.key"))
		if err != nil {
			return nil, fmt.Errorf("open secret key: %w", err)
		}
		return &SecretStore{key: key, scheme: SchemeFile}, nil
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("generate ephemeral secret key: %w", err)
	}
	return &SecretStore{key: key, scheme: SchemeEphemeral}, nil
}

func loadOrMigrateKeyringKey(dataDir string, kr Keyring) ([]byte, bool) {
	raw, err := kr.Get(keyringMasterKeyName)
	if err == nil {
		if key, ok := parseRawOrBase64Key(raw); ok {
			return key, true
		}
	} else if !errors.Is(err, ErrKeyNotFound) {
		return nil, false
	}

	var key []byte
	legacyPath := ""
	if dataDir != "" {
		legacyPath = filepath.Join(dataDir, ".secret.key")
		if legacyKey, readErr := readKeyFile(legacyPath); readErr == nil {
			key = legacyKey
		}
	}
	if key == nil {
		key = make([]byte, 32)
		if _, randErr := io.ReadFull(rand.Reader, key); randErr != nil {
			return nil, false
		}
	}

	encoded := base64.StdEncoding.EncodeToString(key)
	if setErr := kr.Set(keyringMasterKeyName, []byte(encoded)); setErr != nil {
		return nil, false
	}
	if legacyPath != "" {
		_ = os.Remove(legacyPath)
	}
	return key, true
}

func parseRawOrBase64Key(raw []byte) ([]byte, bool) {
	if len(raw) == 32 {
		out := make([]byte, 32)
		copy(out, raw)
		return out, true
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err == nil && len(decoded) == 32 {
		return decoded, true
	}
	return nil, false
}

func readKeyFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, ok := parseRawOrBase64Key(raw)
	if !ok {
		return nil, fmt.Errorf("corrupt secret key file %s", path)
	}
	return key, nil
}

func NewSecretStoreWithKey(key []byte, scheme string) *SecretStore {
	sum := sha256.Sum256(key)
	return &SecretStore{key: sum[:], scheme: scheme}
}

func loadOrCreateKeyFile(path string) ([]byte, error) {
	if key, err := readKeyFile(path); err == nil {
		return key, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	if err := os.WriteFile(path, []byte(encoded), 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

func (s *SecretStore) Scheme() string {
	return s.scheme
}

func (s *SecretStore) IsEncrypted() bool {
	return len(s.key) == 32
}

func (s *SecretStore) Seal(plain string) (cipherText, scheme string, err error) {
	if !s.IsEncrypted() {
		return "", "", errors.New("secret key unavailable")
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return base64.StdEncoding.EncodeToString(sealed), s.scheme, nil
}

func (s *SecretStore) Open(cipherText, scheme string) (string, error) {
	if cipherText == "" || scheme == "" {
		return "", nil
	}
	if !s.IsEncrypted() {
		return "", errors.New("secret key unavailable for encrypted credentials")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cipherText))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
