// package github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/tmprl
package tmprl

import (
	"context"
	"fmt"
	"os"
	"time"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/genproto"
	"github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/money"

	"github.com/pkg/errors"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/temporal"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// moved from main unedited (except for name)
type CheckoutActivities struct {
	pb.UnimplementedCheckoutServiceServer

	productCatalogSvcAddr string
	productCatalogSvcConn *grpc.ClientConn

	cartSvcAddr string
	cartSvcConn *grpc.ClientConn

	currencySvcAddr string
	currencySvcConn *grpc.ClientConn

	shippingSvcAddr string
	shippingSvcConn *grpc.ClientConn

	emailSvcAddr string
	emailSvcConn *grpc.ClientConn

	paymentSvcAddr string
	paymentSvcConn *grpc.ClientConn

	inventorySvcAddr string
	inventorySvcConn *grpc.ClientConn

	logger log.Logger
}

// SubmitOrderResult is the priced order produced by SubmitOrder.
type SubmitOrderResult struct {
	CartItems    []*pb.CartItem
	OrderItems   []*pb.OrderItem
	ShippingCost *pb.Money
	Total        *pb.Money
}

// ACTIVITY: SubmitOrder (cart, pricing, shipping quote, total)
func (ca *CheckoutActivities) SubmitOrder(ctx context.Context, input PlaceOrderInput) (*SubmitOrderResult, error) {
	cartItems, err := ca.GetUserCart(ctx, input.UserID)
	if err != nil {
		return nil, err
	}
	if len(cartItems) < 1 {
		return nil, fmt.Errorf("no items in cart for user %q", input.UserID)
	}
	orderItems, err := ca.PrepOrderItems(ctx, cartItems, input.UserCurrency)
	if err != nil {
		return nil, err
	}
	shippingCost, err := ca.QuoteShipping(ctx, input.Address, cartItems, input.UserCurrency)
	if err != nil {
		return nil, err
	}
	total := pb.Money{CurrencyCode: input.UserCurrency}
	total, err = money.Sum(total, *shippingCost)
	if err != nil {
		return nil, err
	}
	for _, it := range orderItems {
		total, err = money.Sum(total, money.MultiplySlow(*it.Cost, uint32(it.GetItem().GetQuantity())))
		if err != nil {
			return nil, err
		}
	}
	return &SubmitOrderResult{CartItems: cartItems, OrderItems: orderItems, ShippingCost: shippingCost, Total: &total}, nil
}

// ACTIVITY: GetUserCart
func (ca *CheckoutActivities) GetUserCart(ctx context.Context, userID string) ([]*pb.CartItem, error) {
	cart, err := pb.NewCartServiceClient(ca.cartSvcConn).GetCart(ctx, &pb.GetCartRequest{UserId: userID})
	if err != nil {
		return nil, fmt.Errorf("failed to get user cart during checkout: %+v", err)
	}
	return cart.GetItems(), nil
}

// ACTIVITY: PrepOrderItems
func (ca *CheckoutActivities) PrepOrderItems(ctx context.Context, items []*pb.CartItem, userCurrency string) ([]*pb.OrderItem, error) {
	out := make([]*pb.OrderItem, len(items))
	cl := pb.NewProductCatalogServiceClient(ca.productCatalogSvcConn)

	for i, item := range items {
		product, err := cl.GetProduct(ctx, &pb.GetProductRequest{Id: item.GetProductId()})
		if err != nil {
			return nil, fmt.Errorf("failed to get product #%q", item.GetProductId())
		}
		price, err := ca.convertCurrency(ctx, product.GetPriceUsd(), userCurrency)
		if err != nil {
			return nil, fmt.Errorf("failed to convert price of %q to %s", item.GetProductId(), userCurrency)
		}
		out[i] = &pb.OrderItem{
			Item: item,
			Cost: price}
	}
	return out, nil
}

// ACTIVITY: QuoteShipping
func (ca *CheckoutActivities) QuoteShipping(ctx context.Context, address *pb.Address, items []*pb.CartItem, userCurrency string) (*pb.Money, error) {
	shippingQuote, err := pb.NewShippingServiceClient(ca.shippingSvcConn).
		GetQuote(ctx, &pb.GetQuoteRequest{
			Address: address,
			Items:   items})
	if err != nil {
		return nil, fmt.Errorf("failed to get shipping quote: %+v", err)
	}

	usdAmount := shippingQuote.GetCostUsd()
	return ca.convertCurrency(ctx, usdAmount, userCurrency)

}

// ACTIVITY: AuthorizePayment
func (ca *CheckoutActivities) AuthorizePayment(ctx context.Context, amount *pb.Money, creditCardKey string) (string, error) {
	resp, err := pb.NewPaymentServiceClient(ca.paymentSvcConn).Authorize(ctx, &pb.AuthorizeRequest{
		Amount:        amount,
		CreditCardKey: creditCardKey})
	if err != nil {
		return "", activityError("could not authorize payment", err)
	}
	return resp.GetAuthorizationId(), nil
}

// ACTIVITY: CapturePayment
func (ca *CheckoutActivities) CapturePayment(ctx context.Context, authorizationID string) (string, error) {
	resp, err := pb.NewPaymentServiceClient(ca.paymentSvcConn).Capture(ctx, &pb.CaptureRequest{AuthorizationId: authorizationID})
	if err != nil {
		return "", activityError("could not capture payment", err)
	}
	return resp.GetTransactionId(), nil
}

// ACTIVITY: ReserveInventory
func (ca *CheckoutActivities) ReserveInventory(ctx context.Context, orderID string, items []*pb.CartItem) error {
	_, err := pb.NewInventoryServiceClient(ca.inventorySvcConn).ReserveInventory(ctx, &pb.ReserveInventoryRequest{
		OrderId: orderID,
		Items:   items})
	if err != nil {
		return activityError("could not reserve inventory", err)
	}
	return nil
}

// ACTIVITY: VoidPayment
func (ca *CheckoutActivities) VoidPayment(ctx context.Context, authorizationID string) error {
	if _, err := pb.NewPaymentServiceClient(ca.paymentSvcConn).Void(ctx, &pb.VoidRequest{AuthorizationId: authorizationID}); err != nil {
		return activityError("could not void payment", err)
	}
	return nil
}

// ACTIVITY: ReleaseInventory
func (ca *CheckoutActivities) ReleaseInventory(ctx context.Context, orderID string) error {
	if _, err := pb.NewInventoryServiceClient(ca.inventorySvcConn).ReleaseInventory(ctx, &pb.ReleaseInventoryRequest{OrderId: orderID}); err != nil {
		return activityError("could not release inventory", err)
	}
	return nil
}

// ACTIVITY: CreateShipment
func (ca *CheckoutActivities) CreateShipment(ctx context.Context, address *pb.Address, items []*pb.CartItem) (string, error) {
	resp, err := pb.NewShippingServiceClient(ca.shippingSvcConn).ShipOrder(ctx, &pb.ShipOrderRequest{
		Address: address,
		Items:   items})
	if err != nil {
		return "", activityError("shipment failed", err)
	}
	return resp.GetTrackingId(), nil
}

// ACTIVITY: ClearCart
func (ca *CheckoutActivities) ClearCart(ctx context.Context, userID string) error {
	if _, err := pb.NewCartServiceClient(ca.cartSvcConn).EmptyCart(ctx, &pb.EmptyCartRequest{UserId: userID}); err != nil {
		return fmt.Errorf("failed to empty user cart during checkout: %+v", err)
	}
	return nil
}

// ACTIVITY: SendConfirmationEmail
func (ca *CheckoutActivities) SendConfirmationEmail(ctx context.Context, email string, result *pb.OrderResult) error {
	_, err := pb.NewEmailServiceClient(ca.emailSvcConn).SendOrderConfirmation(ctx, &pb.SendOrderConfirmationRequest{
		Email: email,
		Order: result,
	})
	if err != nil {
		return fmt.Errorf("failed to send order confirmation to %q: %+v", email, err)
	}
	ca.logger.Debug("order confirmation email sent", "email", email)
	return nil
}

// activityError wraps a downstream gRPC error. Business rejections (declined
// card, out of stock, bad input) are non-retryable so the workflow compensates
// instead of retrying; everything else is left retryable.
func activityError(msg string, err error) error {
	wrapped := fmt.Errorf("%s: %+v", msg, err)
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.NotFound, codes.PermissionDenied:
		return temporal.NewNonRetryableApplicationError(wrapped.Error(), "downstream_rejected", err)
	}
	return wrapped
}

func (ca *CheckoutActivities) convertCurrency(ctx context.Context, from *pb.Money, toCurrency string) (*pb.Money, error) {
	ca.logger.Debug("Converting", "from", from, "to", toCurrency)
	result, err := pb.NewCurrencyServiceClient(ca.currencySvcConn).Convert(ctx, &pb.CurrencyConversionRequest{
		From:   from,
		ToCode: toCurrency})
	if err != nil {
		return nil, fmt.Errorf("failed to convert currency: %+v", err)
	}
	ca.logger.Debug("Conversion done.", "result", result)
	return result, err
}

// GRPC Related functions
func mustMapEnv(target *string, envKey string) {
	v := os.Getenv(envKey)
	if v == "" {
		panic(fmt.Sprintf("environment variable %q not set", envKey))
	}
	*target = v
}

func mustConnGRPC(ctx context.Context, conn **grpc.ClientConn, addr string) {
	var err error
	ctx, cancel := context.WithTimeout(ctx, time.Second*3)
	defer cancel()
	*conn, err = grpc.DialContext(ctx, addr, grpc.WithInsecure())
	// grpc.WithUnaryInterceptor(otelgrpc.UnaryClientInterceptor()),
	// grpc.WithStreamInterceptor(otelgrpc.StreamClientInterceptor()))
	// *conn, err = grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		panic(errors.Wrapf(err, "grpc: failed to connect %s", addr))
	}
}

func NewCheckoutActivies(ctx context.Context, logger log.Logger) *CheckoutActivities {
	ca := &CheckoutActivities{}
	ca.logger = logger

	mustMapEnv(&ca.productCatalogSvcAddr, "PRODUCT_CATALOG_SERVICE_ADDR")
	mustMapEnv(&ca.cartSvcAddr, "CART_SERVICE_ADDR")
	mustMapEnv(&ca.currencySvcAddr, "CURRENCY_SERVICE_ADDR")
	mustMapEnv(&ca.shippingSvcAddr, "SHIPPING_SERVICE_ADDR")
	mustMapEnv(&ca.emailSvcAddr, "EMAIL_SERVICE_ADDR")
	mustMapEnv(&ca.paymentSvcAddr, "PAYMENT_SERVICE_ADDR")
	mustMapEnv(&ca.inventorySvcAddr, "INVENTORY_SERVICE_ADDR")

	mustConnGRPC(ctx, &ca.productCatalogSvcConn, ca.productCatalogSvcAddr)
	mustConnGRPC(ctx, &ca.cartSvcConn, ca.cartSvcAddr)
	mustConnGRPC(ctx, &ca.currencySvcConn, ca.currencySvcAddr)
	mustConnGRPC(ctx, &ca.shippingSvcConn, ca.shippingSvcAddr)
	mustConnGRPC(ctx, &ca.emailSvcConn, ca.emailSvcAddr)
	mustConnGRPC(ctx, &ca.paymentSvcConn, ca.paymentSvcAddr)
	mustConnGRPC(ctx, &ca.inventorySvcConn, ca.inventorySvcAddr)

	return ca
}
