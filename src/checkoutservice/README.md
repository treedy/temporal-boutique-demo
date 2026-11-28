# checkoutservice

Run the following command to restore dependencies to `vendor/` directory:

    dep ensure --vendor-only

## Order workflow

`PlaceOrder` runs as a Temporal workflow executed by the checkout worker
(`temporal.worker.Dockerfile`, deployed as `checkoutworker`). Both the
checkout service and the worker call the [inventoryservice](../inventoryservice)
to reserve stock, so each needs `INVENTORY_SERVICE_ADDR` (default deployment
value: `inventoryservice:50051`) in addition to the other `*_SERVICE_ADDR`
variables.
