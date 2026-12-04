package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/genproto"
	"github.com/redis/go-redis/v9"
)

const (
	creditCardKeyPrefix = "credit_card:"
	creditCardTTL       = time.Hour
	creditCardDeleteTTL = 3 * time.Second
)

func creditCardKey(orderID string) string {
	return creditCardKeyPrefix + orderID
}

// storedCreditCard matches the snake_case CreditCardInfo JSON schema expected by paymentservice.
type storedCreditCard struct {
	CreditCardNumber          string `json:"credit_card_number"`
	CreditCardCvv             int32  `json:"credit_card_cvv"`
	CreditCardExpirationYear  int32  `json:"credit_card_expiration_year"`
	CreditCardExpirationMonth int32  `json:"credit_card_expiration_month"`
}

func marshalCreditCard(card *pb.CreditCardInfo) ([]byte, error) {
	if card == nil {
		return nil, fmt.Errorf("credit card info is required")
	}
	return json.Marshal(storedCreditCard{
		CreditCardNumber:          card.GetCreditCardNumber(),
		CreditCardCvv:             card.GetCreditCardCvv(),
		CreditCardExpirationYear:  card.GetCreditCardExpirationYear(),
		CreditCardExpirationMonth: card.GetCreditCardExpirationMonth(),
	})
}

type creditCardStore interface {
	Save(ctx context.Context, key string, card *pb.CreditCardInfo, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}

type redisCardStore struct {
	client *redis.Client
}

func newRedisCardStore(addr string) *redisCardStore {
	return &redisCardStore{
		client: redis.NewClient(&redis.Options{
			Addr: addr,
		}),
	}
}

func (s *redisCardStore) Save(ctx context.Context, key string, card *pb.CreditCardInfo, ttl time.Duration) error {
	payload, err := marshalCreditCard(card)
	if err != nil {
		return err
	}
	return s.client.Set(ctx, key, payload, ttl).Err()
}

func (s *redisCardStore) Delete(ctx context.Context, key string) error {
	return s.client.Del(ctx, key).Err()
}
