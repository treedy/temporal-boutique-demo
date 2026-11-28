package tmprl

import (
	"time"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/genproto"
	"go.temporal.io/sdk/workflow"
)

func PlaceOrderWorkflow(ctx workflow.Context, req *pb.PlaceOrderRequest, orderID string) (*pb.OrderResult, error) {
	logger := workflow.GetLogger(ctx)
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: time.Second * 5,
	})

	var submitted SubmitOrderResult
	if err := workflow.ExecuteActivity(ctx, (*CheckoutActivities).SubmitOrder, req).Get(ctx, &submitted); err != nil {
		logger.Error("Failed to submit order", "order", orderID, "err", err)
		return nil, err
	}

	var authID string
	if err := workflow.ExecuteActivity(ctx, (*CheckoutActivities).AuthorizePayment, submitted.Total, req.CreditCard).Get(ctx, &authID); err != nil {
		logger.Error("Failed to authorize payment", "err", err)
		return nil, err
	}

	if err := workflow.ExecuteActivity(ctx, (*CheckoutActivities).ReserveInventory, orderID, submitted.CartItems).Get(ctx, nil); err != nil {
		logger.Error("Failed to reserve inventory", "err", err)
		return nil, err
	}

	var trackingID string
	if err := workflow.ExecuteActivity(ctx, (*CheckoutActivities).CreateShipment, req.Address, submitted.CartItems).Get(ctx, &trackingID); err != nil {
		logger.Error("Failed to create shipment", "err", err)
		return nil, err
	}

	var txID string
	if err := workflow.ExecuteActivity(ctx, (*CheckoutActivities).CapturePayment, authID).Get(ctx, &txID); err != nil {
		logger.Error("Failed to capture payment", "err", err)
		return nil, err
	}
	logger.Info("payment captured", "transaction ID", txID)

	if err := workflow.ExecuteActivity(ctx, (*CheckoutActivities).ClearCart, req.UserId).Get(ctx, nil); err != nil {
		logger.Error("Failed to clear cart", "err", err)
		return nil, err
	}

	orderResult := &pb.OrderResult{
		OrderId:            orderID,
		ShippingTrackingId: trackingID,
		ShippingCost:       submitted.ShippingCost,
		ShippingAddress:    req.Address,
		Items:              submitted.OrderItems,
	}

	if err := workflow.ExecuteActivity(ctx, (*CheckoutActivities).SendConfirmationEmail, req.Email, orderResult).Get(ctx, nil); err != nil {
		logger.Error("Failed to send confirmation email", "err", err)
		return nil, err
	}

	return orderResult, nil
}
