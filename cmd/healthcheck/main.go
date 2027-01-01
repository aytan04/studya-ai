// Command healthcheck is the health check of the Docker image: the
// Dockerfile's HEALTHCHECK runs /app/healthcheck, and so does the api service
// of docker-compose.yml. The image has no shell and no curl, so Docker runs
// this small program beside the API. It asks GET
// http://127.0.0.1:$PORT/health (port 3000 when PORT is not set) and exits
// with 0 (healthy) when the answer is 200, which comes only when the
// database and Redis both answer; with 1 (unhealthy) for any other answer,
// for no answer, and for an answer slower than 3 seconds. The reason goes to
// stderr: docker inspect shows it. It uses the standard library only.
package main

import (
	"cmp"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

// timeout is how long the check waits for the answer.
const timeout = 3 * time.Second

func main() {
	os.Exit(check(healthURL(os.Getenv("PORT")), timeout, os.Stderr))
}

// healthURL is the address of GET /health on this machine: at port, or at
// the API's default port 3000 when port is empty.
func healthURL(port string) string {
	return "http://127.0.0.1:" + cmp.Or(port, "3000") + "/health"
}

// check asks url and returns the exit code for Docker: 0 for a 200 answer
// within timeout, 1 otherwise, with the reason on stderr.
func check(url string, timeout time.Duration, stderr io.Writer) int {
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
