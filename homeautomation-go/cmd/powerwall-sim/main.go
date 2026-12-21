// Command powerwall-sim serves one or more simulated pypowerwall sites.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"homeautomation/internal/powerwallsim"
)

func main() {
	var specs []string
	flag.Func("site", "site name and listen address, NAME=ADDRESS (repeatable)", func(spec string) error {
		specs = append(specs, spec)
		return nil
	})
	curve := flag.Bool("curve", false, "vary solar power and charge over the day")
	flag.Parse()
	if len(specs) == 0 {
		specs = []string{"Garage - East=:18675"}
	}

	results := make(chan error, len(specs))
	for _, spec := range specs {
		name, addr, ok := strings.Cut(spec, "=")
		if !ok || strings.TrimSpace(name) == "" || addr == "" {
			log.Fatalf("invalid -site %q, expected NAME=ADDRESS", spec)
		}
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			log.Fatalf("listen for %s: %v", name, err)
		}
		site := powerwallsim.New(name)
		site.Curve = *curve
		server := &http.Server{Handler: site, ReadHeaderTimeout: 5 * time.Second}
		site.Refuse = server.Close
		log.Printf("Simulating %s at %s", name, listener.Addr())
		go func() {
			if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				results <- fmt.Errorf("serve %s: %w", name, err)
				return
			}
			results <- nil
		}()
	}
	for range specs {
		if err := <-results; err != nil {
			log.Fatal(err)
		}
	}
}
