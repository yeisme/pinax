package remote

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sync/atomic"

	"github.com/yeisme/pinax/internal/profile"
	"github.com/yeisme/pinax/internal/syncwire"
	"golang.org/x/crypto/pbkdf2"
)

const (
	CryptoEnvelopeSchemaVersion   = syncwire.EnvelopeSchemaVersion
	keyDerivationSaltLegacy       = "capsa-sync-salt-v1"
	keyDerivationSaltV2Seed       = "capsa-sync-salt-v2"
	keyDerivationIterationsLegacy = 100000
	keyDerivationIterationsV2     = 600000
	keySize                       = 32
	manifestAssociatedData        = "pinax.cloud.manifest"
)

var kdfIterationsOverride atomic.Int64

func kdfIterations(prod int) int {
	if o := int(kdfIterationsOverride.Load()); o > 0 {
		return o
	}
	return prod
}

func SetKeyDerivationIterationsForTesting(iterations int) {
	if iterations <= 0 {
		kdfIterationsOverride.Store(0)
		return
	}
	kdfIterationsOverride.Store(int64(iterations))
}

type CryptoKey struct {
	KeyID string
	key   []byte
}

type EncryptedEnvelope = syncwire.Envelope

func deriveKeyFrom(resolved, salt string, iterations int) CryptoKey {
	key := pbkdf2.Key([]byte(resolved), []byte(salt), iterations, keySize, sha256.New)
	h := sha256.Sum256(append([]byte("capsa-key-id\x00"), key...))
	return CryptoKey{KeyID: "key_" + hex.EncodeToString(h[:])[:16], key: key}
}

func DeriveKeyV2(secretRef string) (CryptoKey, error) {
	resolved, err := resolveSyncSecret(secretRef)
	if err != nil {
		return CryptoKey{}, err
	}
	d := sha256.Sum256(append([]byte(keyDerivationSaltV2Seed+"\x00"), []byte(resolved)...))
	return deriveKeyFrom(resolved, hex.EncodeToString(d[:]), kdfIterations(keyDerivationIterationsV2)), nil
}

func DeriveKeyLegacy(secretRef string) (CryptoKey, error) {
	resolved, err := resolveSyncSecret(secretRef)
	if err != nil {
		return CryptoKey{}, err
	}
	return deriveKeyFrom(resolved, keyDerivationSaltLegacy, kdfIterations(keyDerivationIterationsLegacy)), nil
}

func DeriveKey(secretRef string) (CryptoKey, error) { return DeriveKeyV2(secretRef) }

func resolveSyncSecret(secretRef string) (string, error) {
	if secretRef == "" {
		return "", fmt.Errorf("secret reference is required")
	}
	resolved, err := profile.ResolveSecretRef(secretRef)
	if err != nil {
		return "", fmt.Errorf("resolve secret reference: %w", err)
	}
	if resolved == "" {
		return "", fmt.Errorf("resolved secret is empty")
	}
	return resolved, nil
}

type CryptoKeys struct {
	Active CryptoKey
	Legacy []CryptoKey
}

func DeriveKeychain(secretRef string) (CryptoKeys, error) {
	active, err := DeriveKeyV2(secretRef)
	if err != nil {
		return CryptoKeys{}, err
	}
	keys := CryptoKeys{Active: active}
	if legacy, err := DeriveKeyLegacy(secretRef); err == nil && legacy.KeyID != active.KeyID {
		keys.Legacy = append(keys.Legacy, legacy)
	}
	return keys, nil
}

func (k CryptoKeys) For(keyID string) (CryptoKey, bool) {
	if k.Active.KeyID != "" && k.Active.KeyID == keyID {
		return k.Active, true
	}
	for _, legacy := range k.Legacy {
		if legacy.KeyID == keyID {
			return legacy, true
		}
	}
	return CryptoKey{}, false
}

func KeyID(secretRef string) string {
	key, err := DeriveKey(secretRef)
	if err != nil {
		return ""
	}
	return key.KeyID
}

func EncryptBlob(key CryptoKey, plaintext, aad []byte) (EncryptedEnvelope, error) {
	return encryptBytes(key, plaintext, aad)
}

func DecryptBlob(keys CryptoKeys, envelope EncryptedEnvelope, aad []byte) ([]byte, error) {
	return decryptBytes(keys, envelope, aad)
}

func EncryptManifest(key CryptoKey, manifest Manifest) (EncryptedEnvelope, error) {
	payload, err := json.Marshal(manifest)
	if err != nil {
		return EncryptedEnvelope{}, err
	}
	return encryptBytes(key, payload, []byte(manifestAssociatedData))
}

func DecryptManifest(keys CryptoKeys, envelope EncryptedEnvelope) (Manifest, error) {
	payload, err := decryptBytes(keys, envelope, []byte(manifestAssociatedData))
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	return m, json.Unmarshal(payload, &m)
}

func encryptBytes(key CryptoKey, plaintext, aad []byte) (EncryptedEnvelope, error) {
	block, err := aes.NewCipher(key.key)
	if err != nil {
		return EncryptedEnvelope{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return EncryptedEnvelope{}, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return EncryptedEnvelope{}, err
	}
	ct := gcm.Seal(nil, nonce, plaintext, aad)
	h := sha256.Sum256(plaintext)
	return EncryptedEnvelope{
		SchemaVersion: CryptoEnvelopeSchemaVersion, Alg: "AES-256-GCM", KeyID: key.KeyID,
		Nonce: base64.StdEncoding.EncodeToString(nonce), Ciphertext: base64.StdEncoding.EncodeToString(ct),
		PlainSHA256: hex.EncodeToString(h[:]),
	}, nil
}

func decryptBytes(keys CryptoKeys, env EncryptedEnvelope, aad []byte) ([]byte, error) {
	if env.SchemaVersion != CryptoEnvelopeSchemaVersion {
		return nil, fmt.Errorf("invalid schema version: %s", env.SchemaVersion)
	}
	if env.Alg != "AES-256-GCM" {
		return nil, fmt.Errorf("unsupported algorithm: %s", env.Alg)
	}
	if env.KeyID == "" || env.Nonce == "" || env.Ciphertext == "" || env.PlainSHA256 == "" {
		return nil, fmt.Errorf("encrypted envelope is incomplete")
	}
	key, ok := keys.For(env.KeyID)
	if !ok {
		return nil, fmt.Errorf("key ID mismatch: envelope=%s, active=%s", env.KeyID, keys.Active.KeyID)
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil {
		return nil, fmt.Errorf("invalid nonce: %w", err)
	}
	ct, err := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("invalid ciphertext: %w", err)
	}
	block, err := aes.NewCipher(key.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	pt, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return nil, fmt.Errorf("decryption failed: %w", err)
	}
	if computeRev(pt) != env.PlainSHA256 {
		return nil, fmt.Errorf("plaintext hash mismatch")
	}
	return pt, nil
}
