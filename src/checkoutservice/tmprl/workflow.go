package tmprl

import (
	"time"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/genproto"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// compensations are undo steps, run in reverse order when the order fails
// before payment is captured.
type compensations []func(ctx workflow.Context)

func (c *compensations) add(f func(ctx workflow.Context)) { *c = append(*c, f) }

func (c compensations) run(ctx workflow.Context) {
	dctx, cancel := workflow.NewDisconnectedContext(ctx)
	defer cancel()
	for i := len(c) - 1; i >= 0; i-- {
		c[i](dctx)
	}
}

func PlaceOrderWorkflow(ctx workflow.Context, req *pb.PlaceOrderRequest, orderID string) (result *pb.OrderResult, err error) {
	logger := workflow.GetLogger(ctx)
	stepCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 5 * time.Second,
		RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 5},
	})
	// Compensation must keep trying: a lost void or release leaks money or stock.
	undoCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 5 * time.Second,
		RetryPolicy:         &temporal.RetryPolicy{MaximumInterval: 30 * time.Second},
	})
	// Once payment is captured the order is a success; these steps are retried
	// generously and never reverse it.
	postCaptureCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 10 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    time.Minute,
			MaximumAttempts:    10,
		},
	})

	var undo compensations
	defer func() {
		if err != nil {
			undo.run(undoCtx)
		}
	}()

	var submitted SubmitOrderResult
	if err = workflow.ExecuteActivity(stepCtx, (*CheckoutActivities).SubmitOrder, req).Get(ctx, &submitted); err != nil {
		logger.Error("Failed to submit order", "order", orderID, "err", err)
		return nil, err
	}

	var authID string
	if err = workflow.ExecuteActivity(stepCtx, (*CheckoutActivities).AuthorizePayment, submitted.Total, req.CreditCard).Get(ctx, &authID); err != nil {
		logger.Error("Failed to authorize payment", "err", err)
		return nil, err
	}
	undo.add(func(c workflow.Context) {
		if verr := workflow.ExecuteActivity(c, (*CheckoutActivities).VoidPayment, authID).Get(c, nil); verr != nil {
			logger.Error("Failed to void payment", "authorization", authID, "err", verr)
		}
	})

	if err = workflow.ExecuteActivity(stepCtx, (*CheckoutActivities).ReserveInventory, orderID, submitted.CartItems).Get(ctx, nil); err != nil {
		logger.Error("Failed to reserve inventory", "err", err)
		return nil, err
	}
	undo.add(func(c workflow.Context) {
		if rerr := workflow.ExecuteActivity(c, (*CheckoutActivities).ReleaseInventory, orderID).Get(c, nil); rerr != nil {
			logger.Error("Failed to release inventory", "order", orderID, "err", rerr)
		}
	})

	var trackingID string
	if err = workflow.ExecuteActivity(stepCtx, (*CheckoutActivities).CreateShipment, req.Address, submitted.CartItems).Get(ctx, &trackingID); err != nil {
		logger.Error("Failed to create shipment", "err", err)
		return nil, err
	}

	var txID string
	if err = workflow.ExecuteActivity(stepCtx, (*CheckoutActivities).CapturePayment, authID).Get(ctx, &txID); err != nil {
		logger.Error("Failed to capture payment", "err", err)
		return nil, err
	}
	logger.Info("payment captured", "transaction ID", txID)

	// Payment is captured: nothing below may fail the order or trigger compensation.
	undo = nil

	result = &pb.OrderResult{
		OrderId:            orderID,
		ShippingTrackingId: trackingID,
		ShippingCost:       submitted.ShippingCost,
		ShippingAddress:    req.Address,
		Items:              submitted.OrderItems,
	}

	if cerr := workflow.ExecuteActivity(postCaptureCtx, (*CheckoutActivities).ClearCart, req.UserId).Get(ctx, nil); cerr != nil {
		logger.Error("Failed to clear cart; order still succeeds", "order", orderID, "err", cerr)
	}
	if eerr := workflow.ExecuteActivity(postCaptureCtx, (*CheckoutActivities).SendConfirmationEmail, req.Email, result).Get(ctx, nil); eerr != nil {
		logger.Error("Failed to send confirmation email; order still succeeds", "order", orderID, "err", eerr)
	}

	return result, nil
}
