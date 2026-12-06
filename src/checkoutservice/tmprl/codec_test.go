package tmprl

import (
	"bytes"
	"encoding/base64"
	"testing"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/genproto"
	"github.com/stretchr/testify/require"
	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/converter"
)

func testKey(seed byte) []byte {
	k := make([]byte, aes256KeySize)
	for i := range k {
		k[i] = seed + byte(i)
	}
	return k
}

func testKeyB64(seed byte) string {
	return base64.StdEncoding.EncodeToString(testKey(seed))
}

func TestEncryptionCodecRoundTripHidesPlaintext(t *testing.T) {
	codec, err := NewEncryptionCodec("v1", map[string][]byte{"v1": testKey(1)})
	require.NoError(t, err)

	dc := NewEncryptionDataConverter(codec)
	input := PlaceOrderInput{
		OrderID:      "order-123",
		UserID:       "user-456",
		UserCurrency: "USD",
		Email:        "alice@example.com",
		Address: &pb.Address{
			StreetAddress: "742 Evergreen Terrace",
			City:          "Springfield",
		},
		CreditCardKey: "credit_card:order-123",
	}

	payload, err := dc.ToPayload(input)
	require.NoError(t, err)
	require.Equal(t, MetadataEncodingEncrypted, string(payload.Metadata[converter.MetadataEncoding]))
	require.Equal(t, "v1", string(payload.Metadata[MetadataEncryptionKeyID]))
	require.False(t, bytes.Contains(payload.Data, []byte("alice@example.com")))
	require.False(t, bytes.Contains(payload.Data, []byte("Evergreen")))

	// Nonce must be random so encrypting identical input produces distinct ciphertext.
	payload2, err := dc.ToPayload(input)
	require.NoError(t, err)
	require.NotEqual(t, payload.Data, payload2.Data)

	var decoded PlaceOrderInput
	require.NoError(t, dc.FromPayload(payload, &decoded))
	require.Equal(t, input.OrderID, decoded.OrderID)
	require.Equal(t, input.Email, decoded.Email)
	require.Equal(t, input.Address.StreetAddress, decoded.Address.StreetAddress)
}

func TestEncryptionCodecKeyRotation(t *testing.T) {
	v1Codec, err := NewEncryptionCodec("v1", map[string][]byte{"v1": testKey(1)})
	require.NoError(t, err)

	v2Codec, err := NewEncryptionCodec("v2", map[string][]byte{
		"v1": testKey(1),
		"v2": testKey(2),
	})
	require.NoError(t, err)

	v1DC := NewEncryptionDataConverter(v1Codec)
	v2DC := NewEncryptionDataConverter(v2Codec)

	// Encrypt with v1, decrypt with v2 (which retains v1 for reads).
	oldPayload, err := v1DC.ToPayload("secret-email@example.com")
	require.NoError(t, err)
	require.Equal(t, "v1", string(oldPayload.Metadata[MetadataEncryptionKeyID]))

	var gotOld string
	require.NoError(t, v2DC.FromPayload(oldPayload, &gotOld))
	require.Equal(t, "secret-email@example.com", gotOld)

	// New payloads encrypted by v2 carry v2 metadata.
	newPayload, err := v2DC.ToPayload("new-secret@example.com")
	require.NoError(t, err)
	require.Equal(t, "v2", string(newPayload.Metadata[MetadataEncryptionKeyID]))

	var gotNew string
	require.NoError(t, v2DC.FromPayload(newPayload, &gotNew))
	require.Equal(t, "new-secret@example.com", gotNew)
}

func TestEncryptionCodecPassesThroughUnencryptedPayloads(t *testing.T) {
	codec, err := NewEncryptionCodec("v1", map[string][]byte{"v1": testKey(1)})
	require.NoError(t, err)

	plainPayload, err := converter.GetDefaultDataConverter().ToPayload("legacy-order")
	require.NoError(t, err)

	dc := NewEncryptionDataConverter(codec)
	var got string
	require.NoError(t, dc.FromPayload(plainPayload, &got))
	require.Equal(t, "legacy-order", got)
}

func TestEncryptionCodecDecodeErrors(t *testing.T) {
	codec, err := NewEncryptionCodec("v1", map[string][]byte{"v1": testKey(1)})
	require.NoError(t, err)

	// Missing key ID metadata.
	_, err = codec.Decode([]*commonpb.Payload{{
		Metadata: map[string][]byte{converter.MetadataEncoding: []byte(MetadataEncodingEncrypted)},
		Data:     []byte("0123456789abcdef"),
	}})
	require.Error(t, err)

	// Unknown key ID.
	_, err = codec.Decode([]*commonpb.Payload{{
		Metadata: map[string][]byte{
			converter.MetadataEncoding: []byte(MetadataEncodingEncrypted),
			MetadataEncryptionKeyID:    []byte("v99"),
		},
		Data: []byte("0123456789abcdef"),
	}})
	require.Error(t, err)

	// Tampered ciphertext.
	plain, err := converter.GetDefaultDataConverter().ToPayload("hello")
	require.NoError(t, err)
	encoded, err := codec.Encode([]*commonpb.Payload{plain})
	require.NoError(t, err)
	encoded[0].Data[len(encoded[0].Data)-1] ^= 0xff

	_, err = codec.Decode(encoded)
	require.Error(t, err)
}

func TestNewEncryptionCodecFromEnv(t *testing.T) {
	t.Run("valid single and multi key", func(t *testing.T) {
		t.Setenv(EnvEncryptionKeyID, "v2")
		t.Setenv(EnvEncryptionKeys, "v1:"+testKeyB64(1)+", v2:"+testKeyB64(2))

		codec, err := NewEncryptionCodecFromEnv()
		require.NoError(t, err)

		plain, err := converter.GetDefaultDataConverter().ToPayload("check")
		require.NoError(t, err)
		enc, err := codec.Encode([]*commonpb.Payload{plain})
		require.NoError(t, err)
		require.Equal(t, "v2", string(enc[0].Metadata[MetadataEncryptionKeyID]))
	})

	t.Run("missing env vars", func(t *testing.T) {
		t.Setenv(EnvEncryptionKeyID, "")
		t.Setenv(EnvEncryptionKeys, "")
		_, err := NewEncryptionCodecFromEnv()
		require.Error(t, err)
	})

	t.Run("active key missing from map", func(t *testing.T) {
		t.Setenv(EnvEncryptionKeyID, "v2")
		t.Setenv(EnvEncryptionKeys, "v1:"+testKeyB64(1))
		_, err := NewEncryptionCodecFromEnv()
		require.Error(t, err)
	})

	t.Run("wrong key length", func(t *testing.T) {
		t.Setenv(EnvEncryptionKeyID, "v1")
		t.Setenv(EnvEncryptionKeys, "v1:"+base64.StdEncoding.EncodeToString([]byte("too-short")))
		_, err := NewEncryptionCodecFromEnv()
		require.Error(t, err)
	})

	t.Run("invalid base64", func(t *testing.T) {
		t.Setenv(EnvEncryptionKeyID, "v1")
		t.Setenv(EnvEncryptionKeys, "v1:%%%not-base64%%%")
		_, err := NewEncryptionCodecFromEnv()
		require.Error(t, err)
	})

	t.Run("duplicate key ID", func(t *testing.T) {
		t.Setenv(EnvEncryptionKeyID, "v1")
		t.Setenv(EnvEncryptionKeys, "v1:"+testKeyB64(1)+",v1:"+testKeyB64(2))
		_, err := NewEncryptionCodecFromEnv()
		require.Error(t, err)
	})
}
