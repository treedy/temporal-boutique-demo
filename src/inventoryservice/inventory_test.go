package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/inventoryservice/genproto"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func startServer(t *testing.T, stock map[string]int32) (pb.InventoryServiceClient, healthpb.HealthClient) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := newGRPCServer(newInventory(stock))
	go srv.Serve(lis)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); srv.Stop() })
	return pb.NewInventoryServiceClient(conn), healthpb.NewHealthClient(conn)
}

func items(kv ...any) []*pb.CartItem {
	var out []*pb.CartItem
	for i := 0; i < len(kv); i += 2 {
		out = append(out, &pb.CartItem{ProductId: kv[i].(string), Quantity: int32(kv[i+1].(int))})
	}
	return out
}

func stockOf(t *testing.T, c pb.InventoryServiceClient, id string) int32 {
	t.Helper()
	r, err := c.GetStock(context.Background(), &pb.GetStockRequest{ProductId: id})
	if err != nil {
		t.Fatal(err)
	}
	return r.Quantity
}

func wantCode(t *testing.T, err error, c codes.Code) {
	t.Helper()
	if status.Code(err) != c {
		t.Fatalf("got %v, want code %v", err, c)
	}
}

func TestReserveDecrementsAndIsIdempotent(t *testing.T) {
	c, _ := startServer(t, map[string]int32{"A": 10})
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := c.ReserveInventory(ctx, &pb.ReserveInventoryRequest{OrderId: "o1", Items: items("A", 3)}); err != nil {
			t.Fatal(err)
		}
	}
	if got := stockOf(t, c, "A"); got != 7 {
		t.Fatalf("stock = %d, want 7", got)
	}
}

func TestReserveInsufficientIsAtomic(t *testing.T) {
	c, _ := startServer(t, map[string]int32{"A": 10, "B": 1})
	_, err := c.ReserveInventory(context.Background(), &pb.ReserveInventoryRequest{OrderId: "o1", Items: items("A", 5, "B", 2)})
	wantCode(t, err, codes.FailedPrecondition)
	if a, b := stockOf(t, c, "A"), stockOf(t, c, "B"); a != 10 || b != 1 {
		t.Fatalf("partial decrement: A=%d B=%d", a, b)
	}
	// a failed reserve must not be remembered as reserved
	if _, err := c.ReserveInventory(context.Background(), &pb.ReserveInventoryRequest{OrderId: "o1", Items: items("A", 5)}); err != nil {
		t.Fatal(err)
	}
}

func TestReserveAggregatesDuplicateLines(t *testing.T) {
	c, _ := startServer(t, map[string]int32{"A": 5})
	_, err := c.ReserveInventory(context.Background(), &pb.ReserveInventoryRequest{OrderId: "o1", Items: items("A", 3, "A", 3)})
	wantCode(t, err, codes.FailedPrecondition)
	if got := stockOf(t, c, "A"); got != 5 {
		t.Fatalf("stock = %d", got)
	}
}

func TestReserveUnknownProductAndBadInput(t *testing.T) {
	c, _ := startServer(t, map[string]int32{"A": 5})
	ctx := context.Background()
	_, err := c.ReserveInventory(ctx, &pb.ReserveInventoryRequest{OrderId: "o1", Items: items("A", 1, "nope", 1)})
	wantCode(t, err, codes.NotFound)
	if got := stockOf(t, c, "A"); got != 5 {
		t.Fatalf("stock = %d", got)
	}
	_, err = c.ReserveInventory(ctx, &pb.ReserveInventoryRequest{Items: items("A", 1)})
	wantCode(t, err, codes.InvalidArgument)
	_, err = c.ReserveInventory(ctx, &pb.ReserveInventoryRequest{OrderId: "o2", Items: items("A", 0)})
	wantCode(t, err, codes.InvalidArgument)
	_, err = c.GetStock(ctx, &pb.GetStockRequest{ProductId: "nope"})
	wantCode(t, err, codes.NotFound)
}

func TestReleaseRestoresAndIsIdempotent(t *testing.T) {
	c, _ := startServer(t, map[string]int32{"A": 10, "B": 4})
	ctx := context.Background()
	if _, err := c.ReserveInventory(ctx, &pb.ReserveInventoryRequest{OrderId: "o1", Items: items("A", 3, "B", 4)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := c.ReleaseInventory(ctx, &pb.ReleaseInventoryRequest{OrderId: "o1"}); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := stockOf(t, c, "A"), stockOf(t, c, "B"); a != 10 || b != 4 {
		t.Fatalf("A=%d B=%d", a, b)
	}
	// releasing an unknown order is a no-op
	if _, err := c.ReleaseInventory(ctx, &pb.ReleaseInventoryRequest{OrderId: "ghost"}); err != nil {
		t.Fatal(err)
	}
	if got := stockOf(t, c, "A"); got != 10 {
		t.Fatalf("stock = %d", got)
	}
}

func TestConcurrentReservesNeverOversell(t *testing.T) {
	c, _ := startServer(t, map[string]int32{"A": 10})
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := string(rune('a' + i))
			if _, err := c.ReserveInventory(context.Background(), &pb.ReserveInventoryRequest{OrderId: id, Items: items("A", 1)}); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if ok != 10 || stockOf(t, c, "A") != 0 {
		t.Fatalf("ok=%d stock=%d", ok, stockOf(t, c, "A"))
	}
}

func TestHealthCheck(t *testing.T) {
	_, h := startServer(t, nil)
	r, err := h.Check(context.Background(), &healthpb.HealthCheckRequest{})
	if err != nil || r.Status != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("%v %v", r, err)
	}
}

func TestSeedFromCatalog(t *testing.T) {
	stock, err := loadStock(catalogJSON, defaultQuantity)
	if err != nil || len(stock) == 0 {
		t.Fatalf("%v %d", err, len(stock))
	}
	c, _ := startServer(t, stock)
	for id := range stock {
		if got := stockOf(t, c, id); got != defaultQuantity {
			t.Fatalf("%s = %d", id, got)
		}
	}
}

// The embedded catalog copy must not drift from the product catalog service.
func TestEmbeddedCatalogMatchesProductCatalog(t *testing.T) {
	orig, err := os.ReadFile("../productcatalogservice/products.json")
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	json.Unmarshal(orig, &a)
	json.Unmarshal(catalogJSON, &b)
	ids := func(v any) map[string]bool {
		m := map[string]bool{}
		for _, p := range v.(map[string]any)["products"].([]any) {
			m[p.(map[string]any)["id"].(string)] = true
		}
		return m
	}
	x, y := ids(a), ids(b)
	if len(x) != len(y) {
		t.Fatalf("catalog drift: %v vs %v", x, y)
	}
	for id := range x {
		if !y[id] {
			t.Fatalf("missing %s", id)
		}
	}
}
