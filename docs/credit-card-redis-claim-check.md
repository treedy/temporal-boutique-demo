# Credit Card Claim-Check via Redis (`redis-cart`)

> **Tracking issue**: [#9 — Keep Credit Card details local](https://github.com/treedy/temporal-boutique-demo/issues/9)

## Problem

Today, `checkoutservice.PlaceOrder` passes the full `PlaceOrderRequest`—including `CreditCardInfo` (card number, CVV, expiration month/year)—directly into `PlaceOrderWorkflow` as a Temporal workflow input, and `PlaceOrderWorkflow` passes `req.CreditCard` into the `AuthorizePayment` activity. As a result, raw credit card details are persisted in Temporal Cloud's workflow event history.

## Solution (Claim-Check Pattern)

Keep raw credit card data local to the cluster by storing it in `redis-cart` before starting the Temporal workflow and passing only an idempotent key through Temporal and downstream gRPC calls.

### Flow

```mermaid
sequenceDiagram
    participant FE as frontend
    participant CS as checkoutservice
    participant R as redis-cart
    participant T as Temporal / checkoutworker
    participant PS as paymentservice

    FE->>CS: PlaceOrder(PlaceOrderRequest with CreditCard)
    CS->>R: SET credit_card:<orderID> <JSON> EX 3600
    CS->>T: ExecuteWorkflow(PlaceOrderWorkflow, PlaceOrderInput{..., CreditCardKey})
    T->>PS: Authorize(amount, credit_card_key)
    PS->>R: GET credit_card:<orderID>
    R-->>PS: CreditCardInfo JSON
    PS->>PS: validateCard + authorize
    PS-->>T: authorization_id
    T-->>CS: OrderResult (or error)
    CS->>R: DEL credit_card:<orderID> (single attempt, best-effort)
    CS-->>FE: PlaceOrderResponse
```

## Key Design Decisions

1. **Write before Temporal (`checkoutservice.PlaceOrder`)**:
   - `checkoutservice` writes `req.CreditCard` to `redis-cart` *before* calling `ExecuteWorkflow`, and passes a dedicated `PlaceOrderInput` struct that has no `CreditCard` field—only `CreditCardKey`. Raw card details never enter Temporal Cloud or workflow history.
   - If the Redis write fails, `PlaceOrder` fails immediately without starting a workflow.

2. **Idempotent key**:
   - Key format: `credit_card:<orderID>`, using the UUID `orderID` generated per `PlaceOrder` call (the same ID used as the Temporal Workflow ID).
   - Retries of `AuthorizePayment` for the same order always read the same key, and concurrent orders using the same card never collide on cleanup.
   - The full Redis key (`credit_card:<orderID>`) is passed in `AuthorizeRequest.credit_card_key` so `paymentservice` performs `client.get(request.credit_card_key)` without duplicating key-prefix logic across Go and Node.js.

3. **Storage format**:
   - Plain JSON matching `CreditCardInfo` snake_case proto fields (`credit_card_number`, `credit_card_cvv`, `credit_card_expiration_year`, `credit_card_expiration_month`), consistent with how `paymentservice` already stores `authorization:<id>` in `redis-cart`.

4. **Lifecycle (TTL + single-attempt cleanup)**:
   - Every write sets a **1-hour TTL** (`EX 3600`) as a safety net.
   - When `runWorkflow` returns in `checkoutservice.PlaceOrder` (on workflow success, workflow failure, or `ExecuteWorkflow` start failure), `checkoutservice` attempts a single best-effort `DEL credit_card:<orderID>`, logging any error without failing the order.
   - If the incoming gRPC `ctx` was cancelled while the workflow may still be running in Temporal, `checkoutservice` skips the delete and lets the 1-hour TTL expire the record so an in-flight `AuthorizePayment` retry is not disrupted.
   - Because `checkoutservice` owns both write and delete, **`checkoutworker` does not need Redis access**.

5. **`PaymentService` contract**:
   - Replace `CreditCardInfo credit_card = 2;` with `string credit_card_key = 2;` on `AuthorizeRequest` in `protos/demo.proto` and `src/paymentservice/proto/demo.proto`.
   - Leave the unused legacy `Charge` / `ChargeRequest` RPC untouched.
   - In `AuthorizationStore.authorize`, return `grpc.status.NOT_FOUND` if the key is missing/expired in Redis (classified as non-retryable by `checkoutservice/tmprl/activities.go`).
   - Preserve existing `validateCard` and `TEST_BREAK=1` / `magicCCNum` demo behavior on the retrieved card.

## Deployment & Architecture Wiring

- Add `REDIS_ADDR=redis-cart:6379` to `kustomize/base/checkoutservice.yaml` (no change to `kustomize/base/checkoutworker.yaml`).
- Update `kustomize/components/network-policies/network-policy-redis.yaml` to allow ingress to `redis-cart` from `checkoutservice` and `paymentservice`.
- Update `docs/temporal-architecture-diagram.mermaid` to add the `checkout` → `cartdb` connection.

## Out of Scope

- Encrypting card payloads at rest in Redis (deferred to keep demo setup simple).
- Changing the legacy `PaymentService.Charge` RPC or `frontend` checkout contract.
- Helm chart / Terraform / legacy `kubernetes-manifests/` updates beyond Kustomize base and network policies.
