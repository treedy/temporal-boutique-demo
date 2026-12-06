# Temporal Payload Encryption & Local Codec Server

## Overview

`PlaceOrderWorkflow` and its Activities exchange user PII (shipping address, email, user ID, order items) through Temporal Cloud. While raw credit card details are already kept out of Temporal via the [Redis Claim-Check pattern](credit-card-redis-claim-check.md), this setup adds **client-side AES-256-GCM encryption** for all workflow and activity payloads using a Temporal `PayloadCodec`, plus a **local Codec Server** so the Temporal Cloud Web UI and `temporal` CLI can decrypt and encode payloads on demand without exposing keys to Temporal Cloud.

### Flow

```mermaid
sequenceDiagram
    participant CS as checkoutservice (Client)
    participant T as Temporal Cloud (Ciphertext Only)
    participant CW as checkoutworker (Worker)
    participant UI as Web UI / Temporal CLI
    participant CODEC as Local Codec Server (127.0.0.1:8081)

    CS->>CS: PayloadConverter -> EncryptionCodec.Encode (AES-256-GCM)
    CS->>T: ExecuteWorkflow(PlaceOrderWorkflow, encrypted payload)
    T->>CW: Poll task (encrypted payload)
    CW->>CW: EncryptionCodec.Decode -> PayloadConverter
    CW->>T: Activity inputs/outputs (encrypted via EncryptionCodec)
    UI->>T: Fetch workflow history (ciphertext)
    UI->>CODEC: POST /decode (browser CORS or CLI)
    CODEC-->>UI: Plaintext payloads
```

## Key Design Decisions

1. **Encryption Scope**:
   - Both `checkoutservice` and `checkoutworker` configure `opts.DataConverter = tmprl.NewEncryptionDataConverterFromEnv()`, which wraps `converter.GetDefaultDataConverter()` with `tmprl.EncryptionCodec`.
   - Every workflow input/output and every activity input/output in `PlaceOrderWorkflow` is encrypted automatically.
   - `FailureConverter` remains the default (failure messages and stack traces are **not** encrypted).
   - The existing Redis credit-card claim-check remains intact as defense-in-depth.

2. **Cryptography & Payload Metadata**:
   - Each `commonpb.Payload` is protobuf-marshaled and encrypted with **AES-256-GCM** using a random 12-byte nonce prepended to the ciphertext.
   - Encrypted payloads carry metadata:
     - `encoding`: `binary/encrypted`
     - `encryption-key-id`: `<active-key-id>`
   - Because the entire serialized `commonpb.Payload` is encrypted, even original encoding metadata is hidden from Temporal Cloud.

3. **Backwards Compatibility**:
   - `Decode` checks `encoding == "binary/encrypted"`. Any payload without that metadata (e.g., older completed workflows or in-flight histories during rollout) is passed through untouched.

4. **Fail-Fast Key Configuration**:
   - `checkoutservice`, `checkoutworker`, and `codecserver` all validate encryption env vars at startup and exit immediately if keys are missing, invalid base64, not 32 bytes, or if the active key ID is missing from the key map:
     - `TEMPORAL_ENCRYPTION_KEY_ID` — active key ID used for `Encode` (e.g. `v1`).
     - `TEMPORAL_ENCRYPTION_KEYS` — comma-separated `<id>:<base64-32-byte-key>` pairs (e.g. `v1:<b64>,v0:<b64>`).

## Kubernetes Setup

Create the `temporal-encryption-key` Secret in your cluster namespace before deploying `checkoutservice` and `checkoutworker`:

```bash
KEY_B64="$(openssl rand -base64 32)"

kubectl create secret generic temporal-encryption-key \
  --from-literal=TEMPORAL_ENCRYPTION_KEY_ID="v1" \
  --from-literal=TEMPORAL_ENCRYPTION_KEYS="v1:${KEY_B64}"
```

Both `kustomize/base/checkoutservice.yaml` and `kustomize/base/checkoutworker.yaml` mount `TEMPORAL_ENCRYPTION_KEY_ID` and `TEMPORAL_ENCRYPTION_KEYS` from `temporal-encryption-key`.

## Key Rotation

To rotate to a new key (`v2`) without breaking decryption of existing histories:

1. Generate a new 32-byte key: `NEW_KEY_B64="$(openssl rand -base64 32)"`.
2. Update `temporal-encryption-key` so `TEMPORAL_ENCRYPTION_KEYS` includes **both** keys (`v1:<old>,v2:<new>`) and set `TEMPORAL_ENCRYPTION_KEY_ID=v2`.
3. Restart `checkoutservice`, `checkoutworker`, and your local Codec Server.
   - New payloads are encrypted with `v2`.
   - Existing payloads encrypted with `v1` continue to decode seamlessly.

## Running the Local Codec Server

The Codec Server is a local-only Go binary in `src/checkoutservice/tmprl/codecserver` that shares `tmprl.EncryptionCodec`. It binds to `127.0.0.1:8081` by default, serves `/encode`, `/decode`, and `/healthz`, and enables CORS for `https://cloud.temporal.io`.

### 1. Load keys from your Kubernetes Secret (or local shell) and start the server

```bash
export TEMPORAL_ENCRYPTION_KEY_ID="$(kubectl get secret temporal-encryption-key -o jsonpath='{.data.TEMPORAL_ENCRYPTION_KEY_ID}' | base64 -d)"
export TEMPORAL_ENCRYPTION_KEYS="$(kubectl get secret temporal-encryption-key -o jsonpath='{.data.TEMPORAL_ENCRYPTION_KEYS}' | base64 -d)"

cd src/checkoutservice
go run ./tmprl/codecserver
```

Optional flags / environment variables:

| Flag | Env Var | Default | Description |
| --- | --- | --- | --- |
| `--host` | `CODEC_SERVER_HOST` | `127.0.0.1` | Interface to bind to |
| `--port` | `CODEC_SERVER_PORT` | `8081` | Port to listen on |
| `--web` | `TEMPORAL_WEB_URL` | `https://cloud.temporal.io` | Comma-separated allowed CORS origins (e.g. `https://cloud.temporal.io,http://localhost:8233`) |

### 2. Configure Temporal Cloud Web UI

1. Open your namespace in [Temporal Cloud](https://cloud.temporal.io).
2. Click the **Codec Server** button in the top navigation bar (or namespace settings).
3. Set the **Codec Server Endpoint** to:
   ```
   http://127.0.0.1:8081
   ```
4. Save. Your browser will send encrypted payloads directly to your local Codec Server over loopback and render the decrypted JSON in the Web UI.

### 3. Use with the Temporal CLI

Pass `--codec-endpoint` to `temporal` CLI commands (or set `TEMPORAL_CODEC_ENDPOINT=http://127.0.0.1:8081`):

```bash
temporal workflow show \
  --workflow-id <order-id> \
  --codec-endpoint http://127.0.0.1:8081
```
