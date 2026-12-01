package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/inventoryservice/genproto"
)

const defaultQuantity int32 = 100

// catalogJSON is a copy of ../productcatalogservice/products.json (the Docker
// build context cannot reach outside this directory); a test guards drift.
//
//go:embed products.json
var catalogJSON []byte

func loadStock(data []byte, qty int32) (map[string]int32, error) {
	var c struct {
		Products []struct {
			ID string `json:"id"`
		} `json:"products"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	stock := make(map[string]int32, len(c.Products))
	for _, p := range c.Products {
		stock[p.ID] = qty
	}
	return stock, nil
}

type inventory struct {
	pb.UnimplementedInventoryServiceServer
	mu       sync.Mutex
	stock    map[string]int32
	reserved map[string]map[string]int32 // order_id -> product_id -> quantity
}

func newInventory(stock map[string]int32) *inventory {
	cp := make(map[string]int32, len(stock))
	for k, v := range stock {
		cp[k] = v
	}
	return &inventory{stock: cp, reserved: map[string]map[string]int32{}}
}

func (s *inventory) ReserveInventory(ctx context.Context, in *pb.ReserveInventoryRequest) (*pb.Empty, error) {
	if in.OrderId == "" {
		return nil, status.Error(codes.InvalidArgument, "order_id is required")
	}
	want := map[string]int32{}
	for _, it := range in.Items {
		if it.Quantity <= 0 {
			return nil, status.Errorf(codes.InvalidArgument, "invalid quantity %d for product %q", it.Quantity, it.ProductId)
		}
		want[it.ProductId] += it.Quantity
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, done := s.reserved[in.OrderId]; done {
		return &pb.Empty{}, nil
	}
	for id, q := range want {
		have, ok := s.stock[id]
		if !ok {
			return nil, status.Errorf(codes.NotFound, "unknown product %q", id)
		}
		if have < q {
			return nil, status.Errorf(codes.FailedPrecondition, "insufficient stock for product %q: have %d, want %d", id, have, q)
		}
	}
	for id, q := range want {
		s.stock[id] -= q
	}
	s.reserved[in.OrderId] = want
	log.Debugf("Successfully reserved stock for Order %s", in.OrderId)
	return &pb.Empty{}, nil
}

func (s *inventory) ReleaseInventory(ctx context.Context, in *pb.ReleaseInventoryRequest) (*pb.Empty, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, q := range s.reserved[in.OrderId] {
		s.stock[id] += q
	}
	delete(s.reserved, in.OrderId)
	log.Debugf("Successfully released stock for Order %s", in.OrderId)
	return &pb.Empty{}, nil
}

func (s *inventory) GetStock(ctx context.Context, in *pb.GetStockRequest) (*pb.GetStockResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.stock[in.ProductId]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "unknown product %q", in.ProductId)
	}
	return &pb.GetStockResponse{Quantity: q}, nil
}
