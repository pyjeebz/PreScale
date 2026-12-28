// Command buggy-checkout-agent is a small shop server with three planted bugs. It
// works perfectly for one customer. PreScale is meant to find what breaks after
// that. See README.md.
package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "address to serve the shop on")
	fakeAddr := flag.String("fake-addr", "127.0.0.1:9099", "address for the pretend payment, order, stock and AI services")
	flag.Parse()

	fakeURL := "http://" + *fakeAddr
	urls := Upstreams{
		Payments:  envOr("PAYMENTS_URL", fakeURL),
		Orders:    envOr("ORDERS_URL", fakeURL),
		Inventory: envOr("INVENTORY_URL", fakeURL),
		LLM:       envOr("LLM_URL", fakeURL),
	}

	fake, err := net.Listen("tcp", *fakeAddr)
	if err != nil {
		log.Fatal(err)
	}
	go func() { log.Fatal(serve(fake, NewFake())) }()

	shop, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("shop on http://%s, pretend services on %s", *addr, fakeURL)
	log.Fatal(serve(shop, NewShop(urls)))
}

func serve(l net.Listener, h http.Handler) error {
	s := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	return s.Serve(l)
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
