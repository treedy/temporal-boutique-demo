package tmprl

import (
	"errors"
	"testing"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/genproto"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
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
	env.OnActivity(ca.AuthorizePayment, mock.Anything, mock.Anything, "credit_card:order-1").Run(rec("AuthorizePayment")).Return("auth-1", nil)
	env.OnActivity(ca.ReserveInventory, mock.Anything, "order-1", mock.Anything).Run(rec("ReserveInventory")).Return(nil)
	env.OnActivity(ca.CreateShipment, mock.Anything, mock.Anything, mock.Anything).Run(rec("CreateShipment")).Return("track-1", nil)
	env.OnActivity(ca.CapturePayment, mock.Anything, "auth-1").Run(rec("CapturePayment")).Return("tx-1", nil)
	env.OnActivity(ca.ClearCart, mock.Anything, "u1").Run(rec("ClearCart")).Return(nil)
	env.OnActivity(ca.SendConfirmationEmail, mock.Anything, "a@b.c", mock.Anything).Run(rec("SendConfirmationEmail")).Return(nil)

	env.ExecuteWorkflow(PlaceOrderWorkflow, PlaceOrderInput{
		OrderID:       "order-1",
		UserID:        "u1",
		Email:         "a@b.c",
		UserCurrency:  "USD",
		CreditCardKey: "credit_card:order-1",
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var res pb.OrderResult
	require.NoError(t, env.GetWorkflowResult(&res))
	require.Equal(t, "order-1", res.OrderId)
	require.Equal(t, "track-1", res.ShippingTrackingId)
	require.Equal(t, []string{"SubmitOrder", "AuthorizePayment", "ReserveInventory", "CreateShipment", "CapturePayment", "ClearCart", "SendConfirmationEmail"}, order)
}

type wfFixture struct {
	env *testsuite.TestWorkflowEnvironment
	ca  *CheckoutActivities
	log *[]string
}

func newFixture(t *testing.T) wfFixture {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	ca := &CheckoutActivities{}
	env.RegisterActivity(ca)
	var calls []string
	rec := func(name string) func(mock.Arguments) {
		return func(mock.Arguments) { calls = append(calls, name) }
	}
	cart := []*pb.CartItem{{ProductId: "p1", Quantity: 2}}
	cost := &pb.Money{CurrencyCode: "USD", Units: 5}
	env.OnActivity(ca.SubmitOrder, mock.Anything, mock.Anything).Run(rec("SubmitOrder")).
		Return(&SubmitOrderResult{CartItems: cart, OrderItems: []*pb.OrderItem{{Item: cart[0], Cost: cost}}, ShippingCost: cost, Total: cost}, nil)
	env.OnActivity(ca.VoidPayment, mock.Anything, "auth-1").Run(rec("VoidPayment")).Return(nil)
	env.OnActivity(ca.ReleaseInventory, mock.Anything, "order-1").Run(rec("ReleaseInventory")).Return(nil)
	return wfFixture{env: env, ca: ca, log: &calls}
}

func (f wfFixture) record(name string) func(mock.Arguments) {
	return func(mock.Arguments) { *f.log = append(*f.log, name) }
}

func (f wfFixture) run() {
	f.env.ExecuteWorkflow(PlaceOrderWorkflow, PlaceOrderInput{
		OrderID:       "order-1",
		UserID:        "u1",
		Email:         "a@b.c",
		CreditCardKey: "credit_card:order-1",
	})
}

func rejected(msg string) error {
	return temporal.NewNonRetryableApplicationError(msg, "downstream_rejected", nil)
}

func TestPlaceOrderWorkflowDeclinedCardNothingToCompensate(t *testing.T) {
	f := newFixture(t)
	f.env.OnActivity(f.ca.AuthorizePayment, mock.Anything, mock.Anything, mock.Anything).Return("", rejected("card declined"))
	f.run()
	require.Error(t, f.env.GetWorkflowError())
	require.Equal(t, []string{"SubmitOrder"}, *f.log)
}

func TestPlaceOrderWorkflowOutOfStockVoidsPayment(t *testing.T) {
	f := newFixture(t)
	f.env.OnActivity(f.ca.AuthorizePayment, mock.Anything, mock.Anything, mock.Anything).Run(f.record("AuthorizePayment")).Return("auth-1", nil)
	f.env.OnActivity(f.ca.ReserveInventory, mock.Anything, mock.Anything, mock.Anything).Return(rejected("out of stock"))
	f.run()
	require.Error(t, f.env.GetWorkflowError())
	require.Equal(t, []string{"SubmitOrder", "AuthorizePayment", "ReleaseInventory", "VoidPayment"}, *f.log)
}

func TestPlaceOrderWorkflowShipmentFailureCompensatesInReverse(t *testing.T) {
	f := newFixture(t)
	f.env.OnActivity(f.ca.AuthorizePayment, mock.Anything, mock.Anything, mock.Anything).Run(f.record("AuthorizePayment")).Return("auth-1", nil)
	f.env.OnActivity(f.ca.ReserveInventory, mock.Anything, mock.Anything, mock.Anything).Run(f.record("ReserveInventory")).Return(nil)
	f.env.OnActivity(f.ca.CreateShipment, mock.Anything, mock.Anything, mock.Anything).Return("", rejected("bad address"))
	f.run()
	require.Error(t, f.env.GetWorkflowError())
	require.Equal(t, []string{"SubmitOrder", "AuthorizePayment", "ReserveInventory", "ReleaseInventory", "VoidPayment"}, *f.log)
}

func happyTail(f wfFixture) {
	f.env.OnActivity(f.ca.AuthorizePayment, mock.Anything, mock.Anything, mock.Anything).Return("auth-1", nil)
	f.env.OnActivity(f.ca.ReserveInventory, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	f.env.OnActivity(f.ca.CreateShipment, mock.Anything, mock.Anything, mock.Anything).Return("track-1", nil)
	f.env.OnActivity(f.ca.CapturePayment, mock.Anything, "auth-1").Return("tx-1", nil)
	f.env.OnActivity(f.ca.ClearCart, mock.Anything, "u1").Return(nil)
}

func TestPlaceOrderWorkflowEmailRetriesThenSucceeds(t *testing.T) {
	f := newFixture(t)
	happyTail(f)
	f.env.OnActivity(f.ca.SendConfirmationEmail, mock.Anything, mock.Anything, mock.Anything).Return(errors.New("smtp down")).Twice()
	f.env.OnActivity(f.ca.SendConfirmationEmail, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	f.run()
	require.NoError(t, f.env.GetWorkflowError())
	require.NotContains(t, *f.log, "VoidPayment")
}

func TestPlaceOrderWorkflowEmailAlwaysFailsOrderStillSucceeds(t *testing.T) {
	f := newFixture(t)
	happyTail(f)
	f.env.OnActivity(f.ca.SendConfirmationEmail, mock.Anything, mock.Anything, mock.Anything).Return(errors.New("smtp down"))
	f.run()
	require.NoError(t, f.env.GetWorkflowError())
	var res pb.OrderResult
	require.NoError(t, f.env.GetWorkflowResult(&res))
	require.Equal(t, "track-1", res.ShippingTrackingId)
	require.Equal(t, []string{"SubmitOrder"}, *f.log)
}

func TestPlaceOrderWorkflowWithEncryptionDataConverter(t *testing.T) {
	codec, err := NewEncryptionCodec("v1", map[string][]byte{"v1": testKey(7)})
	require.NoError(t, err)

	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetDataConverter(NewEncryptionDataConverter(codec))

	ca := &CheckoutActivities{}
	env.RegisterActivity(ca)

	cart := []*pb.CartItem{{ProductId: "p1", Quantity: 1}}
	cost := &pb.Money{CurrencyCode: "USD", Units: 10}
	total := &pb.Money{CurrencyCode: "USD", Units: 20}

	env.OnActivity(ca.SubmitOrder, mock.Anything, mock.Anything).
		Return(&SubmitOrderResult{CartItems: cart, OrderItems: []*pb.OrderItem{{Item: cart[0], Cost: cost}}, ShippingCost: cost, Total: total}, nil)
	env.OnActivity(ca.AuthorizePayment, mock.Anything, mock.Anything, "credit_card:order-enc").Return("auth-enc", nil)
	env.OnActivity(ca.ReserveInventory, mock.Anything, "order-enc", mock.Anything).Return(nil)
	env.OnActivity(ca.CreateShipment, mock.Anything, mock.Anything, mock.Anything).Return("track-enc", nil)
	env.OnActivity(ca.CapturePayment, mock.Anything, "auth-enc").Return("tx-enc", nil)
	env.OnActivity(ca.ClearCart, mock.Anything, "u-enc").Return(nil)
	env.OnActivity(ca.SendConfirmationEmail, mock.Anything, "secret@example.com", mock.Anything).Return(nil)

	env.ExecuteWorkflow(PlaceOrderWorkflow, PlaceOrderInput{
		OrderID:       "order-enc",
		UserID:        "u-enc",
		Email:         "secret@example.com",
		UserCurrency:  "USD",
		Address:       &pb.Address{StreetAddress: "123 Private Way", City: "Secretville"},
		CreditCardKey: "credit_card:order-enc",
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var res pb.OrderResult
	require.NoError(t, env.GetWorkflowResult(&res))
	require.Equal(t, "order-enc", res.OrderId)
	require.Equal(t, "track-enc", res.ShippingTrackingId)
	require.Equal(t, "123 Private Way", res.ShippingAddress.StreetAddress)
}
