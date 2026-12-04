package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/genproto"
	tmprl "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/tmprl"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeCardStore struct {
	savedKey  string
	savedCard *pb.CreditCardInfo
	savedTTL  time.Duration
	saveCalls int
	saveErr   error

	deletedKeys []string
	deleteErr   error
	events      *[]string
}

func (f *fakeCardStore) Save(_ context.Context, key string, card *pb.CreditCardInfo, ttl time.Duration) error {
	f.saveCalls++
	f.savedKey = key
	f.savedCard = card
	f.savedTTL = ttl
	if f.events != nil {
		*f.events = append(*f.events, "save")
	}
	return f.saveErr
}

func (f *fakeCardStore) Delete(_ context.Context, key string) error {
	f.deletedKeys = append(f.deletedKeys, key)
	if f.events != nil {
		*f.events = append(*f.events, "delete")
	}
	return f.deleteErr
}

func samplePlaceOrderReq() *pb.PlaceOrderRequest {
	return &pb.PlaceOrderRequest{
		UserId:       "user-1",
		UserCurrency: "USD",
		Email:        "user@example.com",
		Address:      &pb.Address{StreetAddress: "123 Main St"},
		CreditCard: &pb.CreditCardInfo{
			CreditCardNumber:          "4432-8015-6152-0454",
			CreditCardCvv:             672,
			CreditCardExpirationYear:  2030,
			CreditCardExpirationMonth: 5,
		},
	}
}

func TestMarshalCreditCard(t *testing.T) {
	raw, err := marshalCreditCard(samplePlaceOrderReq().CreditCard)
	require.NoError(t, err)

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, "4432-8015-6152-0454", decoded["credit_card_number"])
	require.Equal(t, float64(672), decoded["credit_card_cvv"])
	require.Equal(t, float64(2030), decoded["credit_card_expiration_year"])
	require.Equal(t, float64(5), decoded["credit_card_expiration_month"])

	_, err = marshalCreditCard(nil)
	require.Error(t, err)
}

func TestPlaceOrderSavesCardRunsWorkflowAndDeletes(t *testing.T) {
	var events []string
	store := &fakeCardStore{events: &events}
	var gotInput tmprl.PlaceOrderInput

	svc := &checkoutService{
		cardStore: store,
		runWorkflowFn: func(_ context.Context, input tmprl.PlaceOrderInput) (*pb.OrderResult, error) {
			events = append(events, "workflow")
			gotInput = input
			return &pb.OrderResult{OrderId: input.OrderID}, nil
		},
	}

	req := samplePlaceOrderReq()
	resp, err := svc.PlaceOrder(context.Background(), req)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Equal(t, gotInput.OrderID, resp.Order.OrderId)

	expectedKey := "credit_card:" + gotInput.OrderID
	require.True(t, strings.HasPrefix(store.savedKey, "credit_card:"))
	require.Equal(t, expectedKey, store.savedKey)
	require.Equal(t, expectedKey, gotInput.CreditCardKey)
	require.Equal(t, time.Hour, store.savedTTL)
	require.Equal(t, req.CreditCard, store.savedCard)
	require.Equal(t, []string{expectedKey}, store.deletedKeys)
	require.Equal(t, []string{"save", "workflow", "delete"}, events)
}

func TestPlaceOrderRedisWriteFailureDoesNotStartWorkflow(t *testing.T) {
	store := &fakeCardStore{saveErr: errors.New("redis unavailable")}
	workflowCalled := false

	svc := &checkoutService{
		cardStore: store,
		runWorkflowFn: func(_ context.Context, _ tmprl.PlaceOrderInput) (*pb.OrderResult, error) {
			workflowCalled = true
			return nil, nil
		},
	}

	resp, err := svc.PlaceOrder(context.Background(), samplePlaceOrderReq())
	require.Nil(t, resp)
	require.Error(t, err)
	require.Equal(t, codes.Internal, status.Code(err))
	require.False(t, workflowCalled)
	require.Empty(t, store.deletedKeys)
}

func TestPlaceOrderDeletesCardOnWorkflowOrStartFailure(t *testing.T) {
	store := &fakeCardStore{}
	wfErr := errors.New("workflow failed to start")

	svc := &checkoutService{
		cardStore: store,
		runWorkflowFn: func(_ context.Context, _ tmprl.PlaceOrderInput) (*pb.OrderResult, error) {
			return nil, wfErr
		},
	}

	resp, err := svc.PlaceOrder(context.Background(), samplePlaceOrderReq())
	require.Nil(t, resp)
	require.ErrorIs(t, err, wfErr)
	require.Equal(t, []string{store.savedKey}, store.deletedKeys)
}

func TestPlaceOrderIgnoresDeleteFailure(t *testing.T) {
	store := &fakeCardStore{deleteErr: errors.New("redis timeout")}

	svc := &checkoutService{
		cardStore: store,
		runWorkflowFn: func(_ context.Context, input tmprl.PlaceOrderInput) (*pb.OrderResult, error) {
			return &pb.OrderResult{OrderId: input.OrderID}, nil
		},
	}

	resp, err := svc.PlaceOrder(context.Background(), samplePlaceOrderReq())
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Equal(t, []string{store.savedKey}, store.deletedKeys)
}

func TestPlaceOrderSkipsDeleteWhenCallerContextCancelled(t *testing.T) {
	store := &fakeCardStore{}
	ctx, cancel := context.WithCancel(context.Background())

	svc := &checkoutService{
		cardStore: store,
		runWorkflowFn: func(wfCtx context.Context, _ tmprl.PlaceOrderInput) (*pb.OrderResult, error) {
			cancel()
			return nil, wfCtx.Err()
		},
	}

	resp, err := svc.PlaceOrder(ctx, samplePlaceOrderReq())
	require.Nil(t, resp)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, store.deletedKeys)
}
