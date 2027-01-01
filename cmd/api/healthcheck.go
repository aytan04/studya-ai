package main

import (
	"cmp"
	"fmt"
	"io"
	"net/http"
	"time"
)

// `studya healthcheck` is the health check of the Docker image (see the
// Dockerfile's HEALTHCHECK). The image has no shell and no curl, so Docker
// runs this same binary a second time, beside the server, and it asks the
// server's GET /health. main starts it when the first argument is
// "healthcheck".

// healthcheckTimeout is how long the check waits for the answer. GET /health
// pings the database and Redis, each for up to 2 seconds, so 5 seconds is
// enough. The Dockerfile gives the whole check 6 seconds.
const healthcheckTimeout = 5 * time.Second

// healthURL is the address of GET /health on this machine: at port (the
// PORT variable), or at the server's default port 3000 when port is empty.
func healthURL(port string) string {
	return "http://127.0.0.1:" + cmp.Or(port, "3000") + "/health"
}

// healthcheck asks url and returns the exit code for Docker: 0 (healthy)
// when the answer is 200, which GET /health gives only when the database and
// Redis both answer; 1 (unhealthy) for any other answer, no answer, or an
// answer slower than timeout. The reason goes to stderr: docker inspect shows
// it.
func healthcheck(url string, timeout time.Duration, stderr io.Writer) int {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(url)
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "healthcheck: GET /health answered", resp.Status)
		return 1
	}
	return 0
}
