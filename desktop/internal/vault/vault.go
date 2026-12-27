// Package vault persists profiles, credentials and settings in a single
// password-encrypted file. The Android client uses the hardware-backed
// Keystore; a desktop has no equivalent non-exportable key, so the vault uses
// Argon2id to derive an AES-256-GCM key from a master password. Nothing is
// written in plaintext: profiles, credentials and settings all live inside the
// ciphertext, and the file is mode 0600 in a mode 0700 directory.
package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
)

const (
	magic          = "OVPNDESK"
	formatV1       = 1
	formatV1Byte   = byte(formatV1)
	formatV2       = 2
	formatV2Byte   = byte(formatV2)
	saltLen        = 16
	keyLen         = 32
	nonceLen       = 12
	gcmTagLen      = 16
	wrappedKeyLen  = nonceLen + keyLen + gcmTagLen
	recoveryKeyLen = 20
	argonTime      = 3
	argonMemory    = 64 * 1024
	argonThread    = 4
	minPassword    = 8
)

var (
	ErrNotInitialized      = errors.New("vault does not exist yet")
	ErrWrongPassword       = errors.New("wrong master password")
	ErrWrongRecoveryKey    = errors.New("wrong recovery key")
	ErrRecoveryUnsupported = errors.New("this vault has no recovery key; reset the vault to start over")
	ErrLocked              = errors.New("vault is locked")
	ErrExists              = errors.New("vault already exists")
)

// Data is the plaintext content of the vault.
type Data struct {
	Version         int                            `json:"version"`
	Profiles        map[string]model.StoredProfile `json:"profiles"`
	Credentials     map[string]model.Credentials   `json:"credentials"`
	Settings        settings.Settings              `json:"settings"`
	SelectedProfile string                         `json:"selectedProfile,omitempty"`
}

func newData() *Data {
	return &Data{
		Version:     1,
		Profiles:    map[string]model.StoredProfile{},
		Credentials: map[string]model.Credentials{},
		Settings:    settings.Default(),
	}
}

// Vault is safe for concurrent use.
type Vault struct {
	mu      sync.RWMutex
	path    string
	version int
	// key is the 32-byte data encryption key. In format v1 it is derived
	// directly from the master password; in v2 it is random and wrapped
	// separately by the password and recovery keys.
	key     []byte
	salt    []byte
	pwWrap  []byte
	recSalt []byte
	recWrap []byte
	data    *Data
}

// DefaultPath returns the per-user vault file. OPENVPN_DESKTOP_DATA_DIR
// overrides it for portable installs and tests.
func DefaultPath() (string, error) {
	if dir := os.Getenv("OPENVPN_DESKTOP_DATA_DIR"); dir != "" {
		return filepath.Join(dir, "vault.ovpnx"), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "openvpn-desktop", "vault.ovpnx"), nil
}

// Exists reports whether a vault file is present.
func Exists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// Create initializes a new vault with a random recovery key that is discarded
// by this helper. The desktop app uses CreateWithRecovery so it can show the
// key to the user; tests and embedders that don't need recovery can use Create.
func Create(path, password string) (*Vault, error) {
	v, _, err := CreateWithRecovery(path, password)
	return v, err
}

// CreateWithRecovery initializes a new v2 vault and returns the one-time
// recovery key. The recovery key is never stored in plaintext: only a wrapped
// copy of the data key, encrypted under a key derived from it, is written.
func CreateWithRecovery(path, password string) (*Vault, string, error) {
	if len(password) < minPassword {
		return nil, "", fmt.Errorf("the master password must be at least %d characters", minPassword)
	}
	if Exists(path) {
		return nil, "", ErrExists
	}
	salt, err := randomBytes(saltLen)
	if err != nil {
		return nil, "", err
	}
	recSalt, err := randomBytes(saltLen)
	if err != nil {
		return nil, "", err
	}
	key, err := randomBytes(keyLen)
	if err != nil {
		return nil, "", err
	}
	recoveryRaw, err := randomBytes(recoveryKeyLen)
	if err != nil {
		return nil, "", err
	}
	pwKek := deriveKey(password, salt)
	recKek := deriveRecoveryKey(recoveryRaw, recSalt)
	pwWrap, err := wrapKey(pwKek, key, v2AAD("key:password"))
	if err != nil {
		return nil, "", err
	}
	recWrap, err := wrapKey(recKek, key, v2AAD("key:recovery"))
	if err != nil {
		return nil, "", err
	}
	v := &Vault{
		path:    path,
		version: formatV2,
		key:     key,
		salt:    salt,
		pwWrap:  pwWrap,
		recSalt: recSalt,
		recWrap: recWrap,
		data:    newData(),
	}
	if err := v.saveLocked(); err != nil {
		return nil, "", err
	}
	return v, formatRecoveryKey(recoveryRaw), nil
}

// Open decrypts an existing vault using the master password.
func Open(path, password string) (*Vault, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotInitialized
		}
		return nil, err
	}
	if len(raw) < len(magic)+1 {
		return nil, fmt.Errorf("vault file is truncated or not an OpenVPN Desktop vault")
	}
	if string(raw[:len(magic)]) != magic {
		return nil, fmt.Errorf("not an OpenVPN Desktop vault")
	}
	switch raw[len(magic)] {
	case formatV1Byte:
		return openV1(path, raw, password)
	case formatV2Byte:
		return openV2(path, raw, password)
	default:
		return nil, fmt.Errorf("unsupported vault format version %d", raw[len(magic)])
	}
}

// OpenWithRecovery decrypts a v2 vault using its recovery key. The caller can
// then call SetPassword to choose a new master password.
func OpenWithRecovery(path, recoveryKey string) (*Vault, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotInitialized
		}
		return nil, err
	}
	if len(raw) < len(magic)+1 {
		return nil, fmt.Errorf("vault file is truncated or not an OpenVPN Desktop vault")
	}
	if string(raw[:len(magic)]) != magic {
		return nil, fmt.Errorf("not an OpenVPN Desktop vault")
	}
	switch raw[len(magic)] {
	case formatV1Byte:
		return nil, ErrRecoveryUnsupported
	case formatV2Byte:
	default:
		return nil, fmt.Errorf("unsupported vault format version %d", raw[len(magic)])
	}
	rawKey, err := decodeRecoveryKey(recoveryKey)
	if err != nil {
		return nil, ErrWrongRecoveryKey
	}
	parts, err := parseV2(raw)
	if err != nil {
		return nil, err
	}
	recKek := deriveRecoveryKey(rawKey, parts.recSalt)
	key, err := unwrapKey(recKek, parts.recWrap, v2AAD("key:recovery"))
	if err != nil {
		return nil, ErrWrongRecoveryKey
	}
	v := &Vault{
		path:    path,
		version: formatV2,
		key:     key,
		salt:    parts.salt,
		pwWrap:  parts.pwWrap,
		recSalt: parts.recSalt,
		recWrap: parts.recWrap,
	}
	if err := v.decryptData(parts.nonce, parts.ciphertext, v2AAD("data")); err != nil {
		return nil, err
	}
	return v, nil
}

type v2Parts struct {
	salt       []byte
	recSalt    []byte
	pwWrap     []byte
	recWrap    []byte
	nonce      []byte
	ciphertext []byte
}

func parseV2(raw []byte) (v2Parts, error) {
	const headerLen = len(magic) + 1 + saltLen + saltLen + wrappedKeyLen + wrappedKeyLen + nonceLen
	if len(raw) < headerLen+gcmTagLen {
		return v2Parts{}, fmt.Errorf("vault file is truncated")
	}
	off := len(magic) + 1
	take := func(n int) []byte {
		out := append([]byte(nil), raw[off:off+n]...)
		off += n
		return out
	}
	return v2Parts{
		salt:       take(saltLen),
		recSalt:    take(saltLen),
		pwWrap:     take(wrappedKeyLen),
		recWrap:    take(wrappedKeyLen),
		nonce:      take(nonceLen),
		ciphertext: raw[off:],
	}, nil
}

func openV1(path string, raw []byte, password string) (*Vault, error) {
	if len(raw) < len(magic)+1+saltLen+nonceLen+gcmTagLen {
		return nil, fmt.Errorf("vault file is truncated or not an OpenVPN Desktop vault")
	}
	off := len(magic) + 1
	salt := append([]byte(nil), raw[off:off+saltLen]...)
	off += saltLen
	nonce := raw[off : off+nonceLen]
	off += nonceLen
	ciphertext := raw[off:]
	key := deriveKey(password, salt)
	plain, err := openData(key, nonce, ciphertext, v1AAD())
	if err != nil {
		return nil, ErrWrongPassword
	}
	data, err := decodeData(plain)
	if err != nil {
		return nil, err
	}
	return &Vault{path: path, version: formatV1, key: key, salt: salt, data: data}, nil
}

func openV2(path string, raw []byte, password string) (*Vault, error) {
	parts, err := parseV2(raw)
	if err != nil {
		return nil, err
	}
	kek := deriveKey(password, parts.salt)
	key, err := unwrapKey(kek, parts.pwWrap, v2AAD("key:password"))
	if err != nil {
		return nil, ErrWrongPassword
	}
	v := &Vault{
		path:    path,
		version: formatV2,
		key:     key,
		salt:    parts.salt,
		pwWrap:  parts.pwWrap,
		recSalt: parts.recSalt,
		recWrap: parts.recWrap,
	}
	if err := v.decryptData(parts.nonce, parts.ciphertext, v2AAD("data")); err != nil {
		return nil, err
	}
	return v, nil
}

func (v *Vault) decryptData(nonce, ciphertext, aad []byte) error {
	plain, err := openData(v.key, nonce, ciphertext, aad)
	if err != nil {
		return fmt.Errorf("vault contents are corrupt: %w", err)
	}
	data, err := decodeData(plain)
	if err != nil {
		return err
	}
	v.data = data
	return nil
}

func openData(key, nonce, ciphertext, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ciphertext, aad)
}

func decodeData(plain []byte) (*Data, error) {
	var data Data
	if err := json.Unmarshal(plain, &data); err != nil {
		return nil, fmt.Errorf("vault contents are corrupt: %w", err)
	}
	if data.Profiles == nil {
		data.Profiles = map[string]model.StoredProfile{}
	}
	if data.Credentials == nil {
		data.Credentials = map[string]model.Credentials{}
	}
	data.Settings = data.Settings.Normalize()
	return &data, nil
}

func v1AAD() []byte {
	return []byte(fmt.Sprintf("%s:%d", magic, formatV1Byte))
}

func v2AAD(part string) []byte {
	return []byte(fmt.Sprintf("%s:%d:%s", magic, formatV2Byte, part))
}

func deriveKey(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThread, keyLen)
}

func deriveRecoveryKey(rawKey, salt []byte) []byte {
	return argon2.IDKey(rawKey, salt, argonTime, argonMemory, argonThread, keyLen)
}

func wrapKey(kek, key, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := make([]byte, 0, nonceLen+len(key)+gcmTagLen)
	out = append(out, nonce...)
	out = gcm.Seal(out, nonce, key, aad)
	return out, nil
}

func unwrapKey(kek, wrapped, aad []byte) ([]byte, error) {
	if len(wrapped) != wrappedKeyLen {
		return nil, fmt.Errorf("invalid wrapped key length")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, wrapped[:nonceLen], wrapped[nonceLen:], aad)
}

func randomBytes(n int) ([]byte, error) {
	out := make([]byte, n)
	if _, err := rand.Read(out); err != nil {
		return nil, err
	}
	return out, nil
}

func formatRecoveryKey(raw []byte) string {
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	var b strings.Builder
	for i := 0; i < len(enc); i += 4 {
		if b.Len() > 0 {
			b.WriteByte('-')
		}
		b.WriteString(enc[i : i+4])
	}
	return b.String()
}

func decodeRecoveryKey(input string) ([]byte, error) {
	cleaned := strings.ToUpper(strings.TrimSpace(input))
	cleaned = strings.NewReplacer("-", "", " ", "", "\t", "", "\r", "", "\n", "").Replace(cleaned)
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(cleaned)
	if err != nil || len(raw) != recoveryKeyLen {
		return nil, fmt.Errorf("invalid recovery key")
	}
	return raw, nil
}

func (v *Vault) saveLocked() error {
	if v.key == nil {
		return ErrLocked
	}
	plain, err := json.Marshal(v.data)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString(magic)
	switch v.version {
	case formatV1:
		buf.WriteByte(formatV1Byte)
		buf.Write(v.salt)
		block, err := aes.NewCipher(v.key)
		if err != nil {
			return err
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return err
		}
		nonce := make([]byte, gcm.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return err
		}
		buf.Write(nonce)
		buf.Write(gcm.Seal(nil, nonce, plain, v1AAD()))
	case formatV2:
		if len(v.salt) != saltLen || len(v.recSalt) != saltLen ||
			len(v.pwWrap) != wrappedKeyLen || len(v.recWrap) != wrappedKeyLen {
			return fmt.Errorf("vault is missing key material")
		}
		block, err := aes.NewCipher(v.key)
		if err != nil {
			return err
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return err
		}
		nonce := make([]byte, gcm.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return err
		}
		buf.WriteByte(formatV2Byte)
		buf.Write(v.salt)
		buf.Write(v.recSalt)
		buf.Write(v.pwWrap)
		buf.Write(v.recWrap)
		buf.Write(nonce)
		buf.Write(gcm.Seal(nil, nonce, plain, v2AAD("data")))
	default:
		return fmt.Errorf("unsupported vault format version %d", v.version)
	}
	return writeAtomic(v.path, buf.Bytes())
}

func writeAtomic(path string, body []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".vault-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// Save writes changes atomically.
func (v *Vault) Save() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.saveLocked()
}

// Lock forgets the key. Further reads return ErrLocked.
func (v *Vault) Lock() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for i := range v.key {
		v.key[i] = 0
	}
	v.key = nil
	v.data = nil
}

func (v *Vault) locked() bool { return v.key == nil || v.data == nil }

// Path returns the vault file location.
func (v *Vault) Path() string { return v.path }

// Profiles returns profile summaries sorted by name.
func (v *Vault) Profiles() ([]model.ProfileSummary, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.locked() {
		return nil, ErrLocked
	}
	out := make([]model.ProfileSummary, 0, len(v.data.Profiles))
	for _, p := range v.data.Profiles {
		out = append(out, p.Summary)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].ID < out[j].ID
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// Profile returns a stored profile.
func (v *Vault) Profile(id string) (model.StoredProfile, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.locked() {
		return model.StoredProfile{}, false
	}
	p, ok := v.data.Profiles[id]
	return p, ok
}

// FindByHash returns the id of a profile with the given content hash.
func (v *Vault) FindByHash(hash string) (string, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.locked() {
		return "", false
	}
	for id, p := range v.data.Profiles {
		if p.Summary.ContentHash == hash {
			return id, true
		}
	}
	return "", false
}

// SameNamed returns profiles with the given display name.
func (v *Vault) SameNamed(name string) []model.ProfileSummary {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.locked() {
		return nil
	}
	var out []model.ProfileSummary
	for _, p := range v.data.Profiles {
		if p.Summary.Name == name {
			out = append(out, p.Summary)
		}
	}
	return out
}

// AddProfile stores a profile and selects it.
func (v *Vault) AddProfile(p model.StoredProfile) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.locked() {
		return ErrLocked
	}
	v.data.Profiles[p.Summary.ID] = p
	v.data.SelectedProfile = p.Summary.ID
	return v.saveLocked()
}

// DeleteProfile removes a profile and its credentials.
func (v *Vault) DeleteProfile(id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.locked() {
		return ErrLocked
	}
	delete(v.data.Profiles, id)
	delete(v.data.Credentials, id)
	if v.data.SelectedProfile == id {
		v.data.SelectedProfile = ""
	}
	return v.saveLocked()
}

// Selected returns the selected profile id.
func (v *Vault) Selected() string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.locked() {
		return ""
	}
	return v.data.SelectedProfile
}

// Select sets the selected profile.
func (v *Vault) Select(id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.locked() {
		return ErrLocked
	}
	if _, ok := v.data.Profiles[id]; !ok {
		return fmt.Errorf("profile %s does not exist", id)
	}
	v.data.SelectedProfile = id
	return v.saveLocked()
}

// Credentials returns the stored credentials for a profile.
func (v *Vault) Credentials(id string) model.Credentials {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.locked() {
		return model.Credentials{}
	}
	return v.data.Credentials[id]
}

// SetCredentials stores credentials for a profile.
func (v *Vault) SetCredentials(id string, c model.Credentials) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.locked() {
		return ErrLocked
	}
	if _, ok := v.data.Profiles[id]; !ok {
		return fmt.Errorf("profile %s does not exist", id)
	}
	if c.IsEmpty() {
		delete(v.data.Credentials, id)
	} else {
		v.data.Credentials[id] = c
	}
	return v.saveLocked()
}

// Settings returns a copy of the settings.
func (v *Vault) Settings() settings.Settings {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.locked() {
		return settings.Default()
	}
	return v.data.Settings
}

// UpdateSettings applies fn and validates the result before saving.
func (v *Vault) UpdateSettings(fn func(*settings.Settings) error) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.locked() {
		return ErrLocked
	}
	next := v.data.Settings
	if err := fn(&next); err != nil {
		return err
	}
	if err := next.Validate(); err != nil {
		return err
	}
	v.data.Settings = next
	return v.saveLocked()
}

// ChangePassword re-encrypts the vault with a new master password. Existing
// v1 vaults are re-derived as before; v2 vaults keep the same data key and
// recovery key and only replace the password-wrapped copy.
func (v *Vault) ChangePassword(oldPassword, newPassword string) error {
	if len(newPassword) < minPassword {
		return fmt.Errorf("the new master password must be at least %d characters", minPassword)
	}
	opened, err := Open(v.path, oldPassword)
	if err != nil {
		return err
	}
	if opened.version == formatV1 {
		salt, err := randomBytes(saltLen)
		if err != nil {
			return err
		}
		opened.key = deriveKey(newPassword, salt)
		opened.salt = salt
		if err := opened.saveLocked(); err != nil {
			return err
		}
	} else if err := opened.SetPassword(newPassword); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.version = opened.version
	v.key = opened.key
	v.salt = opened.salt
	v.pwWrap = opened.pwWrap
	v.recSalt = opened.recSalt
	v.recWrap = opened.recWrap
	v.data = opened.data
	return nil
}

// SetPassword replaces the master password on an already-unlocked v2 vault.
// The recovery key stays valid, so a user who recovered access can keep the
// key they wrote down.
func (v *Vault) SetPassword(newPassword string) error {
	if len(newPassword) < minPassword {
		return fmt.Errorf("the new master password must be at least %d characters", minPassword)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.locked() {
		return ErrLocked
	}
	if v.version != formatV2 {
		return ErrRecoveryUnsupported
	}
	salt, err := randomBytes(saltLen)
	if err != nil {
		return err
	}
	kek := deriveKey(newPassword, salt)
	pwWrap, err := wrapKey(kek, v.key, v2AAD("key:password"))
	if err != nil {
		return err
	}
	oldSalt, oldWrap := v.salt, v.pwWrap
	v.salt, v.pwWrap = salt, pwWrap
	if err := v.saveLocked(); err != nil {
		v.salt, v.pwWrap = oldSalt, oldWrap
		return err
	}
	return nil
}

// Fingerprint returns a short non-secret identifier for the vault file, useful
// in diagnostics without revealing the key.
func (v *Vault) Fingerprint() string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.locked() {
		return ""
	}
	sum := sha256.Sum256(v.salt)
	return hex.EncodeToString(sum[:6])
}
