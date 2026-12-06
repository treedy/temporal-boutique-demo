package main

import (
	"context"
	"log/slog"
	"os"

	tmprl "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/tmprl"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/contrib/envconfig"
	"go.temporal.io/sdk/contrib/sysinfo"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelDebug, // Explicitly enable Debug logs (default SDK level is Warn)
	}))

	dc, err := tmprl.NewEncryptionDataConverterFromEnv()
	if err != nil {
		logger.Error("Unable to initialize Temporal encryption data converter", "error", err)
		os.Exit(1)
	}

	opts, err := envconfig.LoadDefaultClientOptions()
	if err != nil {
		logger.Error("Unable to load Temporal client options", "error", err)
		os.Exit(1)
	}
	opts.Logger = log.NewStructuredLogger(logger)
	opts.DataConverter = dc
	c, err := client.Dial(opts)

	if err != nil {
		logger.Error("Unable to create client", "error", err)
		os.Exit(1)
	}
	defer c.Close()

	w := worker.New(c, tmprl.OrderQueue, worker.Options{
		SysInfoProvider: sysinfo.SysInfoProvider(),
	})

	w.RegisterWorkflow(tmprl.PlaceOrderWorkflow)
	// w.RegisterActivity(tmprl.GetUserCart)
	ctx := context.Background()
	ca := tmprl.NewCheckoutActivies(ctx, opts.Logger)
	w.RegisterActivity(ca)

	err = w.Run(worker.InterruptCh())
	if err != nil {
		logger.Error("Unable to start worker", "error", err)
	}
}
