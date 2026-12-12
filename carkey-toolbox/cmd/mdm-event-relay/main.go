// mdm-event-relay runs next to NanoMDM. NanoMDM posts webhooks to it (-webhook-url
// http://127.0.0.1:9600/webhook -webhook-hmac-key ...) and the Car Key Toolbox desktop app
// fetches the events over HTTPS (put this service behind the same TLS reverse proxy as NanoMDM).
//
// Secrets are read from the environment only:
//
//	RELAY_WEBHOOK_HMAC_KEY  same value as NanoMDM -webhook-hmac-key (required)
//	RELAY_TOKEN             bearer token the desktop app uses (required, >= 32 chars)
package main

import (
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"

	"carkey-toolbox/internal/iphone/mdm/relay"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:9600", "listen address (terminate TLS in front of it)")
	capacity := flag.Int("capacity", 10000, "number of events kept in memory")
	flag.Parse()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	secret := os.Getenv("RELAY_WEBHOOK_HMAC_KEY")
	token := os.Getenv("RELAY_TOKEN")
	if secret == "" || len(token) < 32 {
		logger.Error("RELAY_WEBHOOK_HMAC_KEY and RELAY_TOKEN (>= 32 chars) must be set")
		os.Exit(2)
	}
	srv := relay.NewServer(*capacity, token, logger)
	hs := &http.Server{Addr: *addr, Handler: srv.Handler([]byte(secret)), ReadHeaderTimeout: 10 * time.Second}
	logger.Info("mdm-event-relay listening", "addr", *addr, "capacity", *capacity)
	if err := hs.ListenAndServe(); err != nil {
		logger.Error("server stopped", "err", err)
		os.Exit(1)
	}
}
