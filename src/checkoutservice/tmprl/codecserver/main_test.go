package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	tmprl "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/tmprl"
	"github.com/stretchr/testify/require"
	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/converter"
	"google.golang.org/protobuf/encoding/protojson"
)

func testCodec(t *testing.T) *tmprl.EncryptionCodec {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	c, err := tmprl.NewEncryptionCodec("v1", map[string][]byte{"v1": key})
	require.NoError(t, err)
	return c
}

func TestCodecServerHealthz(t *testing.T) {
	h := newHandler(testCodec(t), parseAllowedOrigins(defaultWebURL))
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "ok\n", rec.Body.String())
}

func TestCodecServerCORSPreflightAndOrigins(t *testing.T) {
	origins := parseAllowedOrigins("https://cloud.temporal.io/, http://localhost:8233")
	h := newHandler(testCodec(t), origins)

	t.Run("allowed origin preflight", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/decode", nil)
		req.Header.Set("Origin", "https://cloud.temporal.io")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusNoContent, rec.Code)
		require.Equal(t, "https://cloud.temporal.io", rec.Header().Get("Access-Control-Allow-Origin"))
		require.Contains(t, rec.Header().Get("Access-Control-Allow-Headers"), "X-Namespace")
		require.Contains(t, rec.Header().Get("Access-Control-Allow-Headers"), "Authorization")
	})

	t.Run("second configured origin", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/decode", nil)
		req.Header.Set("Origin", "http://localhost:8233")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusNoContent, rec.Code)
		require.Equal(t, "http://localhost:8233", rec.Header().Get("Access-Control-Allow-Origin"))
	})

	t.Run("disallowed origin gets no allow-origin header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/decode", nil)
		req.Header.Set("Origin", "https://evil.example.com")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusNoContent, rec.Code)
		require.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
	})
}

func TestCodecServerEncodeAndDecodeRoundTrip(t *testing.T) {
	codec := testCodec(t)
	h := newHandler(codec, parseAllowedOrigins(defaultWebURL))

	plainPayload, err := converter.GetDefaultDataConverter().ToPayload(map[string]string{
		"email": "alice@example.com",
	})
	require.NoError(t, err)

	reqBody, err := protojson.Marshal(&commonpb.Payloads{Payloads: []*commonpb.Payload{plainPayload}})
	require.NoError(t, err)

	// POST /encode
	encReq := httptest.NewRequest(http.MethodPost, "/encode", bytes.NewReader(reqBody))
	encReq.Header.Set("Content-Type", "application/json")
	encReq.Header.Set("Origin", "https://cloud.temporal.io")
	encRec := httptest.NewRecorder()
	h.ServeHTTP(encRec, encReq)

	require.Equal(t, http.StatusOK, encRec.Code)
	require.Equal(t, "https://cloud.temporal.io", encRec.Header().Get("Access-Control-Allow-Origin"))

	var encodedPayloads commonpb.Payloads
	require.NoError(t, protojson.Unmarshal(encRec.Body.Bytes(), &encodedPayloads))
	require.Len(t, encodedPayloads.Payloads, 1)
	require.Equal(t, tmprl.MetadataEncodingEncrypted, string(encodedPayloads.Payloads[0].Metadata[converter.MetadataEncoding]))
	require.NotContains(t, encRec.Body.String(), "alice@example.com")

	// POST /decode
	decReq := httptest.NewRequest(http.MethodPost, "/decode", bytes.NewReader(encRec.Body.Bytes()))
	decReq.Header.Set("Content-Type", "application/json")
	decReq.Header.Set("X-Namespace", "orders.idxzm")
	decRec := httptest.NewRecorder()
	h.ServeHTTP(decRec, decReq)

	require.Equal(t, http.StatusOK, decRec.Code)

	var decodedPayloads commonpb.Payloads
	require.NoError(t, protojson.Unmarshal(decRec.Body.Bytes(), &decodedPayloads))
	require.Len(t, decodedPayloads.Payloads, 1)

	var got map[string]string
	require.NoError(t, converter.GetDefaultDataConverter().FromPayload(decodedPayloads.Payloads[0], &got))
	require.Equal(t, "alice@example.com", got["email"])
}
