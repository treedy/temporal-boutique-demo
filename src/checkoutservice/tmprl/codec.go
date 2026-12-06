package tmprl

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/converter"
	"google.golang.org/protobuf/proto"
)

const (
	// MetadataEncodingEncrypted is the Temporal payload encoding metadata value
	// used to identify payloads encrypted by EncryptionCodec.
	MetadataEncodingEncrypted = "binary/encrypted"

	// MetadataEncryptionKeyID is the payload metadata key storing the ID of the
	// symmetric key used to encrypt the payload.
	MetadataEncryptionKeyID = "encryption-key-id"

	// EnvEncryptionKeyID names the active key ID used for encrypting new payloads.
	EnvEncryptionKeyID = "TEMPORAL_ENCRYPTION_KEY_ID"

	// EnvEncryptionKeys holds comma-separated "<key-id>:<base64-32-byte-key>" entries.
	EnvEncryptionKeys = "TEMPORAL_ENCRYPTION_KEYS"

	aes256KeySize = 32
)

// EncryptionCodec is a Temporal PayloadCodec that encrypts and decrypts payloads
// using AES-256-GCM with key-ID metadata to support zero-downtime key rotation.
type EncryptionCodec struct {
	keyID string
	keys  map[string][]byte
}

// NewEncryptionCodec constructs an EncryptionCodec after validating that all keys
// are 32-byte AES-256 keys and that activeKeyID exists in keys.
func NewEncryptionCodec(activeKeyID string, keys map[string][]byte) (*EncryptionCodec, error) {
	activeKeyID = strings.TrimSpace(activeKeyID)
	if activeKeyID == "" {
		return nil, errors.New("encryption active key ID must not be empty")
	}
	if len(keys) == 0 {
		return nil, errors.New("at least one encryption key must be provided")
	}

	copied := make(map[string][]byte, len(keys))
	for id, raw := range keys {
		cleanID := strings.TrimSpace(id)
		if cleanID == "" {
			return nil, errors.New("encryption key ID must not be empty")
		}
		if len(raw) != aes256KeySize {
			return nil, fmt.Errorf("encryption key %q must be %d bytes (AES-256), got %d", cleanID, aes256KeySize, len(raw))
		}
		buf := make([]byte, aes256KeySize)
		copy(buf, raw)
		copied[cleanID] = buf
	}

	if _, ok := copied[activeKeyID]; !ok {
		return nil, fmt.Errorf("active encryption key ID %q not found in configured keys", activeKeyID)
	}

	return &EncryptionCodec{
		keyID: activeKeyID,
		keys:  copied,
	}, nil
}

// NewEncryptionCodecFromEnv loads an EncryptionCodec from TEMPORAL_ENCRYPTION_KEY_ID
// and TEMPORAL_ENCRYPTION_KEYS. It fails fast if either variable is missing or malformed.
func NewEncryptionCodecFromEnv() (*EncryptionCodec, error) {
	activeKeyID := strings.TrimSpace(os.Getenv(EnvEncryptionKeyID))
	if activeKeyID == "" {
		return nil, fmt.Errorf("environment variable %q not set", EnvEncryptionKeyID)
	}

	rawKeys := strings.TrimSpace(os.Getenv(EnvEncryptionKeys))
	if rawKeys == "" {
		return nil, fmt.Errorf("environment variable %q not set", EnvEncryptionKeys)
	}

	keys, err := parseEncryptionKeys(rawKeys)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", EnvEncryptionKeys, err)
	}

	return NewEncryptionCodec(activeKeyID, keys)
}

func parseEncryptionKeys(spec string) (map[string][]byte, error) {
	entries := strings.Split(spec, ",")
	keys := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, errors.New("empty key entry in comma-separated list")
		}
		id, b64, ok := strings.Cut(entry, ":")
		if !ok {
			return nil, fmt.Errorf("entry %q must be in '<key-id>:<base64-key>' format", entry)
		}
		id = strings.TrimSpace(id)
		b64 = strings.TrimSpace(b64)
		if id == "" || b64 == "" {
			return nil, fmt.Errorf("entry %q must have non-empty key ID and key material", entry)
		}
		if _, exists := keys[id]; exists {
			return nil, fmt.Errorf("duplicate encryption key ID %q", id)
		}
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, fmt.Errorf("key %q is not valid base64: %w", id, err)
		}
		keys[id] = decoded
	}
	return keys, nil
}

// NewEncryptionDataConverter wraps Temporal's default DataConverter with the given codec.
func NewEncryptionDataConverter(codec converter.PayloadCodec) converter.DataConverter {
	return converter.NewCodecDataConverter(converter.GetDefaultDataConverter(), codec)
}

// NewEncryptionDataConverterFromEnv builds the encryption DataConverter from environment variables.
func NewEncryptionDataConverterFromEnv() (converter.DataConverter, error) {
	codec, err := NewEncryptionCodecFromEnv()
	if err != nil {
		return nil, err
	}
	return NewEncryptionDataConverter(codec), nil
}

// Encode encrypts each payload's protobuf representation using AES-256-GCM.
func (c *EncryptionCodec) Encode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	key, ok := c.keys[c.keyID]
	if !ok {
		return nil, fmt.Errorf("active encryption key %q not available", c.keyID)
	}

	result := make([]*commonpb.Payload, len(payloads))
	for i, p := range payloads {
		origBytes, err := proto.Marshal(p)
		if err != nil {
			return nil, fmt.Errorf("marshal payload %d: %w", i, err)
		}

		encrypted, err := encryptAESGCM(origBytes, key)
		if err != nil {
			return nil, fmt.Errorf("encrypt payload %d: %w", i, err)
		}

		result[i] = &commonpb.Payload{
			Metadata: map[string][]byte{
				converter.MetadataEncoding: []byte(MetadataEncodingEncrypted),
				MetadataEncryptionKeyID:    []byte(c.keyID),
			},
			Data: encrypted,
		}
	}

	return result, nil
}

// Decode decrypts payloads marked with MetadataEncodingEncrypted and passes
// unencrypted payloads through unchanged for backwards compatibility.
func (c *EncryptionCodec) Decode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	result := make([]*commonpb.Payload, len(payloads))
	for i, p := range payloads {
		if string(p.GetMetadata()[converter.MetadataEncoding]) != MetadataEncodingEncrypted {
			result[i] = p
			continue
		}

		keyID := string(p.GetMetadata()[MetadataEncryptionKeyID])
		if keyID == "" {
			return nil, fmt.Errorf("encrypted payload %d missing %q metadata", i, MetadataEncryptionKeyID)
		}

		key, ok := c.keys[keyID]
		if !ok {
			return nil, fmt.Errorf("unknown encryption key ID %q for payload %d", keyID, i)
		}

		decrypted, err := decryptAESGCM(p.GetData(), key)
		if err != nil {
			return nil, fmt.Errorf("decrypt payload %d with key %q: %w", i, keyID, err)
		}

		var decoded commonpb.Payload
		if err := proto.Unmarshal(decrypted, &decoded); err != nil {
			return nil, fmt.Errorf("unmarshal decrypted payload %d: %w", i, err)
		}

		result[i] = &decoded
	}

	return result, nil
}

func encryptAESGCM(plaintext, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}

func decryptAESGCM(ciphertext, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonceSize := gcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return nil, errors.New("ciphertext shorter than GCM nonce")
	}
	nonce, body := ciphertext[:nonceSize], ciphertext[nonceSize:]
	return gcm.Open(nil, nonce, body, nil)
}
