package tmprl

import (
	"time"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/genproto"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// Compensations are undo steps, run in reverse order when the order fails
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

// PlaceOrderInput is the workflow input for PlaceOrderWorkflow.
// It intentionally excludes raw credit card details so they never enter Temporal history.
type PlaceOrderInput struct {
	OrderID       string
	UserID        string
	UserCurrency  string
	Address       *pb.Address
	Email         string
	CreditCardKey string
}

func PlaceOrderWorkflow(ctx workflow.Context, input PlaceOrderInput) (result *pb.OrderResult, err error) {
	logger := workflow.GetLogger(ctx)
	stepCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 5 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts: 12, // Normally lower, but need time for injected error & recovery
			MaximumInterval: 15 * time.Second,
		},
	})
	// Compensation must keep trying: a lost void or release leaks money or stock.
	undoCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 5 * time.Second,
		RetryPolicy:         &temporal.RetryPolicy{MaximumInterval: 30 * time.Second},
	})

	// Run compensations, if any,  at function exit
	var undo compensations
	defer func() {
		if err != nil {
			undo.run(undoCtx)
		}
	}()

	// Massage the request into order data
	var submitted SubmitOrderResult
	if err = workflow.ExecuteActivity(stepCtx, (*CheckoutActivities).SubmitOrder, input).Get(ctx, &submitted); err != nil {
		logger.Error("Failed to submit order", "order", input.OrderID, "err", err)
		return nil, err
	}

	// Authorize the payment (register compensation first)
	var authID string
	undo.add(func(c workflow.Context) {
		if verr := workflow.ExecuteActivity(c, (*CheckoutActivities).VoidPayment, authID).Get(c, nil); verr != nil {
			logger.Error("Failed to void payment", "authorization", authID, "err", verr)
		}
	})
	if err = workflow.ExecuteActivity(stepCtx, (*CheckoutActivities).AuthorizePayment, submitted.Total, input.CreditCardKey).Get(ctx, &authID); err != nil {
		logger.Error("Failed to authorize payment", "err", err)
		return nil, err
	}

	// Reserve inventory (register compensation first)
	undo.add(func(c workflow.Context) {
		if rerr := workflow.ExecuteActivity(c, (*CheckoutActivities).ReleaseInventory, input.OrderID).Get(c, nil); rerr != nil {
			logger.Error("Failed to release inventory", "order", input.OrderID, "err", rerr)
		}
	})
	if err = workflow.ExecuteActivity(stepCtx, (*CheckoutActivities).ReserveInventory, input.OrderID, submitted.CartItems).Get(ctx, nil); err != nil {
		logger.Error("Failed to reserve inventory", "err", err)
		return nil, err
	}

	// Create a shipment. If failed, will release inventory and rollback authorization.
	// Should be sending the order ID (or some unique identifier here)
	var trackingID string
	if err = workflow.ExecuteActivity(stepCtx, (*CheckoutActivities).CreateShipment, input.Address, submitted.CartItems).Get(ctx, &trackingID); err != nil {
		logger.Error("Failed to create shipment", "err", err)
		return nil, err
	}

	var txID string
	if err = workflow.ExecuteActivity(stepCtx, (*CheckoutActivities).CapturePayment, authID).Get(ctx, &txID); err != nil {
		logger.Error("Failed to capture payment", "err", err)
		return nil, err
	}
	logger.Info("Payment captured", "Transaction ID", txID)

	// Payment is captured. Nothing below may fail the order or trigger compensation.
	undo = nil

	result = &pb.OrderResult{
		OrderId:            input.OrderID,
		ShippingTrackingId: trackingID,
		ShippingCost:       submitted.ShippingCost,
		ShippingAddress:    input.Address,
		Items:              submitted.OrderItems,
	}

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

	// Clear the cart asynchronously
	logger.Debug("Clear cart started async")
	cwf := workflow.ExecuteActivity(postCaptureCtx, (*CheckoutActivities).ClearCart, input.UserID)

	// We *could* send the email asynchronously by using a child workflow
	// with ParentClosePolicy set to PARENT_CLOSE_POLICY_ABANDON
	// Likely to best be done in the email service itself.
	if eerr := workflow.ExecuteActivity(postCaptureCtx, (*CheckoutActivities).SendConfirmationEmail, input.Email, result).Get(ctx, nil); eerr != nil {
		logger.Error("Failed to send confirmation email; order still succeeds", "order", input.OrderID, "err", eerr)
	}

	// Wait for clear cart to finish
	if cerr := cwf.Get(ctx, nil); cerr != nil {
		logger.Error("Failed to clear cart; order still succeeds", "order", input.OrderID, "err", cerr)
	}

	return result, nil
}
