package tmprl

import (
	"testing"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/genproto"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
)

func TestPlaceOrderWorkflowHappyPath(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	ca := &CheckoutActivities{}
	env.RegisterActivity(ca)

	var order []string
	rec := func(name string) func(mock.Arguments) {
		return func(mock.Arguments) { order = append(order, name) }
	}
	cart := []*pb.CartItem{{ProductId: "p1", Quantity: 2}}
	cost := &pb.Money{CurrencyCode: "USD", Units: 5}
	total := &pb.Money{CurrencyCode: "USD", Units: 25}

	env.OnActivity(ca.SubmitOrder, mock.Anything, mock.Anything).Run(rec("SubmitOrder")).
		Return(&SubmitOrderResult{CartItems: cart, OrderItems: []*pb.OrderItem{{Item: cart[0], Cost: cost}}, ShippingCost: cost, Total: total}, nil)
	env.OnActivity(ca.AuthorizePayment, mock.Anything, mock.Anything, mock.Anything).Run(rec("AuthorizePayment")).Return("auth-1", nil)
	env.OnActivity(ca.ReserveInventory, mock.Anything, "order-1", mock.Anything).Run(rec("ReserveInventory")).Return(nil)
	env.OnActivity(ca.CreateShipment, mock.Anything, mock.Anything, mock.Anything).Run(rec("CreateShipment")).Return("track-1", nil)
	env.OnActivity(ca.CapturePayment, mock.Anything, "auth-1").Run(rec("CapturePayment")).Return("tx-1", nil)
	env.OnActivity(ca.ClearCart, mock.Anything, "u1").Run(rec("ClearCart")).Return(nil)
	env.OnActivity(ca.SendConfirmationEmail, mock.Anything, "a@b.c", mock.Anything).Run(rec("SendConfirmationEmail")).Return(nil)

	env.ExecuteWorkflow(PlaceOrderWorkflow, &pb.PlaceOrderRequest{UserId: "u1", Email: "a@b.c", UserCurrency: "USD"}, "order-1")

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var res pb.OrderResult
	require.NoError(t, env.GetWorkflowResult(&res))
	require.Equal(t, "order-1", res.OrderId)
	require.Equal(t, "track-1", res.ShippingTrackingId)
	require.Equal(t, []string{"SubmitOrder", "AuthorizePayment", "ReserveInventory", "CreateShipment", "CapturePayment", "ClearCart", "SendConfirmationEmail"}, order)
}
