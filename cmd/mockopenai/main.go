// Command mockopenai serves a minimal OpenAI-compatible chat completions mock.
package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func main() {
	listen := flag.String("listen", ":18081", "listen address")
	flag.Parse()

	mock := mockopenai.New()
	srv := &http.Server{
		Addr:              *listen,
		Handler:           mock.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
	fmt.Fprintf(os.Stderr, "mockopenai listening on %s\n", *listen)
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintf(os.Stderr, "mockopenai: %v\n", err)
		os.Exit(1)
	}
}
