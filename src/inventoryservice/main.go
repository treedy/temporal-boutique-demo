package main

import (
	"fmt"
	"net"
	"os"
	"time"

	"github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/reflection"

	pb "github.com/GoogleCloudPlatform/microservices-demo/src/inventoryservice/genproto"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

const defaultPort = "50051"

var log *logrus.Logger

func init() {
	log = logrus.New()
	log.Level = logrus.DebugLevel
	log.Formatter = &logrus.JSONFormatter{
		FieldMap: logrus.FieldMap{
			logrus.FieldKeyTime:  "timestamp",
			logrus.FieldKeyLevel: "severity",
			logrus.FieldKeyMsg:   "message",
		},
		TimestampFormat: time.RFC3339Nano,
	}
	log.Out = os.Stdout
}

func newGRPCServer(inv *inventory) *grpc.Server {
	srv := grpc.NewServer()
	pb.RegisterInventoryServiceServer(srv, inv)
	healthpb.RegisterHealthServer(srv, health.NewServer())
	reflection.Register(srv)
	return srv
}

func main() {
	port := defaultPort
	if value, ok := os.LookupEnv("PORT"); ok {
		port = value
	}
	stock, err := loadStock(catalogJSON, defaultQuantity)
	if err != nil {
		log.Fatalf("failed to load catalog: %v", err)
	}
	lis, err := net.Listen("tcp", fmt.Sprintf(":%s", port))
	if err != nil {
		log.Fatalf("failed to listen: %v", err)
	}
	log.Infof("Inventory Service listening on port %s", port)
	if err := newGRPCServer(newInventory(stock)).Serve(lis); err != nil {
		log.Fatalf("failed to serve: %v", err)
	}
}
