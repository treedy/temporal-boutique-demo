package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	tmprl "github.com/GoogleCloudPlatform/microservices-demo/src/checkoutservice/tmprl"
	"go.temporal.io/sdk/converter"
)

const (
	defaultHost   = "127.0.0.1"
	defaultPort   = "8081"
	defaultWebURL = "https://cloud.temporal.io"
)

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func parseAllowedOrigins(spec string) []string {
	var origins []string
	for _, part := range strings.Split(spec, ",") {
		o := strings.TrimRight(strings.TrimSpace(part), "/")
		if o != "" {
			origins = append(origins, o)
		}
	}
	return origins
}

func corsMiddleware(allowedOrigins []string, next http.Handler) http.Handler {
	allowedSet := make(map[string]struct{}, len(allowedOrigins))
	allowAll := false
	for _, o := range allowedOrigins {
		if o == "*" {
			allowAll = true
		}
		allowedSet[o] = struct{}{}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else if _, ok := allowedSet[origin]; ok {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
			}
			w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "X-Namespace, Content-Type, Authorization")
		}

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func newHandler(codec converter.PayloadCodec, allowedOrigins []string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("/", converter.NewPayloadCodecHTTPHandler(codec))
	return corsMiddleware(allowedOrigins, mux)
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	host := flag.String("host", envOrDefault("CODEC_SERVER_HOST", defaultHost), "Host interface to bind to (env: CODEC_SERVER_HOST)")
	port := flag.String("port", envOrDefault("CODEC_SERVER_PORT", defaultPort), "Port to listen on (env: CODEC_SERVER_PORT)")
	web := flag.String("web", envOrDefault("TEMPORAL_WEB_URL", defaultWebURL), "Comma-separated allowed CORS origins (env: TEMPORAL_WEB_URL)")
	flag.Parse()

	codec, err := tmprl.NewEncryptionCodecFromEnv()
	if err != nil {
		logger.Error("Failed to initialize encryption codec", "error", err)
		os.Exit(1)
	}

	allowedOrigins := parseAllowedOrigins(*web)
	addr := net.JoinHostPort(*host, *port)

	srv := &http.Server{
		Addr:              addr,
		Handler:           newHandler(codec, allowedOrigins),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("Starting Temporal Codec Server",
			"addr", fmt.Sprintf("http://%s", addr),
			"allowed_origins", allowedOrigins,
		)
		errCh <- srv.ListenAndServe()
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		logger.Info("Shutting down Codec Server", "signal", sig.String())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			logger.Error("Graceful shutdown failed", "error", err)
			os.Exit(1)
		}
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("Codec Server exited with error", "error", err)
			os.Exit(1)
		}
	}
}
