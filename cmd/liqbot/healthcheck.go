package main

// healthcheck: exit 0 when the bot's /metrics answers 200, else 1. For Docker HEALTHCHECK: the distroless
// image has no shell or curl. Read-only: one local GET, nothing else.

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"
)

func cmdHealthcheck(args []string) int {
	fs := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	url := fs.String("url", "http://127.0.0.1:9108/metrics", "address to check (the -metrics-addr server)")
	timeout := fs.Duration("timeout", 3*time.Second, "give up after this long")
	_ = fs.Parse(args)
	return healthcheck(&http.Client{Timeout: *timeout}, *url)
}

func healthcheck(c *http.Client, url string) int {
	resp, err := c.Get(url)
	if err != nil {
		fmt.Fprintln(os.Stderr, "unhealthy: no answer from the metrics server")
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "unhealthy: HTTP %d\n", resp.StatusCode)
		return 1
	}
	fmt.Println("ok")
	return 0
}
