// mdm-sim runs a NanoMDM API simulator with virtual iPhones for demos and UI development.
// It is not an MDM server and never talks to real devices.
//
//	go run ./cmd/mdm-sim -listen 127.0.0.1:9700 -webhook http://127.0.0.1:9443/webhook/nanomdm
//	env: SIM_API_KEY (default "sim-key"), SIM_HMAC_KEY (default "sim-hmac")
package main

import (
	"flag"
	"log"
	"net/http"
	"os"

	"carkey-toolbox/internal/iphone/mdm/nanomdm/nanomdmsim"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:9700", "API listen address")
	webhook := flag.String("webhook", "http://127.0.0.1:9443/webhook/nanomdm", "webhook URL of the toolbox (webhook mode) or relay")
	flag.Parse()
	key, hmac := os.Getenv("SIM_API_KEY"), os.Getenv("SIM_HMAC_KEY")
	if key == "" {
		key = "sim-key"
	}
	if hmac == "" {
		hmac = "sim-hmac"
	}
	sim := nanomdmsim.New(key, *webhook, []byte(hmac))
	sim.AddDevice("00008140-000A1B2C3D4E5F60", nanomdmsim.Behavior{Supervised: true}) // iPhone 17 Pro (supervised)
	sim.AddDevice("00008130-0011223344556677", nanomdmsim.Behavior{Supervised: true, NotNow: 1})
	sim.AddDevice("00008120-00AABBCCDDEEFF00", nanomdmsim.Behavior{Supervised: false}) // unsupervised
	sim.AddDevice("00008110-0099887766554433", nanomdmsim.Behavior{Offline: true})
	log.Printf("mdm-sim on %s, webhooks to %s", *listen, *webhook)
	log.Fatal(http.ListenAndServe(*listen, sim.Handler()))
}
