package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/zalando/go-keyring"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
)

// PlatformKeychainService is the macOS Keychain service under which the
// desktop app's platform sign-ins are stored (account = the platform URL).
const PlatformKeychainService = "com.sap.astonish.desktop.platform"

// ErrSecretNotFound is returned by PlatformSecrets.Get when no secret exists.
var ErrSecretNotFound = errors.New("secret not found")

// PlatformSecrets stores the engine's platform tokens. Values are opaque
// strings; they never leave the engine.
type PlatformSecrets interface {
	// Get returns ErrSecretNotFound when account has no secret.
	Get(account string) (string, error)
	Set(account, value string) error
	// Delete returns nil when account has no secret.
	Delete(account string) error
}

// KeychainSecrets stores secrets in the OS keychain (macOS Keychain, Secret
// Service, Windows Credential Manager) through go-keyring.
type KeychainSecrets struct {
	Service string
}

// Get implements PlatformSecrets.
func (k KeychainSecrets) Get(account string) (string, error) {
	v, err := keyring.Get(k.Service, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrSecretNotFound
	}
	return v, err
}

// Set implements PlatformSecrets.
func (k KeychainSecrets) Set(account, value string) error {
	return keyring.Set(k.Service, account, value)
}

// Delete implements PlatformSecrets.
func (k KeychainSecrets) Delete(account string) error {
	err := keyring.Delete(k.Service, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// FileSecrets stores secrets in one AES-GCM encrypted JSON file, keyed by the
// Astonish master key of the file's folder. It is meant for isolated config
// bases (tests and smokes), so they never touch the user's keychain. The file
// is removed when its last secret is deleted.
type FileSecrets struct {
	Path string
	mu   sync.Mutex
}

func (f *FileSecrets) load() (map[string]string, error) {
	data, err := os.ReadFile(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read secrets: %w", err)
	}
	key, err := credentials.LoadOrCreateMasterKey(filepath.Dir(f.Path))
	if err != nil {
		return nil, fmt.Errorf("secrets key: %w", err)
	}
	plain, err := credentials.Decrypt(data, key)
	if err != nil {
		return nil, fmt.Errorf("decrypt secrets: %w", err)
	}
	m := map[string]string{}
	if err := json.Unmarshal(plain, &m); err != nil {
		return nil, fmt.Errorf("parse secrets: %w", err)
	}
	return m, nil
}

func (f *FileSecrets) save(m map[string]string) error {
	if len(m) == 0 {
		if err := os.Remove(f.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	dir := filepath.Dir(f.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	key, err := credentials.LoadOrCreateMasterKey(dir)
	if err != nil {
		return fmt.Errorf("secrets key: %w", err)
	}
	plain, err := json.Marshal(m)
	if err != nil {
		return err
	}
	enc, err := credentials.Encrypt(plain, key)
	if err != nil {
		return fmt.Errorf("encrypt secrets: %w", err)
	}
	return config.WriteFileAtomic(f.Path, enc, 0o600)
}

// Get implements PlatformSecrets.
func (f *FileSecrets) Get(account string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return "", err
	}
	v, ok := m[account]
	if !ok {
		return "", ErrSecretNotFound
	}
	return v, nil
}

// Set implements PlatformSecrets.
func (f *FileSecrets) Set(account, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return err
	}
	m[account] = value
	return f.save(m)
}

// Delete implements PlatformSecrets.
func (f *FileSecrets) Delete(account string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return err
	}
	if _, ok := m[account]; !ok {
		return nil
	}
	delete(m, account)
	return f.save(m)
}
