// Command tayga-media runs an optional media node for Tayga video meetings.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tayga/tms/internal/mediaserver"
	"github.com/tayga/tms/internal/version"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	listen := flag.String("media-listen", "0.0.0.0:8444", "IPv4 UDP listener for browser WebRTC")
	public := flag.String("media-public-ip", "", "advertised IPv4 when behind NAT")
	control := flag.String("control-listen", ":9444", "private HTTPS signaling and cascade listener")
	cert := flag.String("cert", "", "HTTPS certificate chain PEM")
	key := flag.String("key", "", "HTTPS private key PEM")
	ca := flag.String("peer-ca", "", "optional CA PEM for other media nodes")
	capacity := flag.Int("capacity", 128, "maximum simultaneous WebRTC connections")
	tokenEnv := flag.String("token-env", "TAYGA_MEDIA_TOKEN", "environment variable containing the shared media control token")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.For("tayga-media"))
		return nil
	}
	token := os.Getenv(*tokenEnv)
	if *cert == "" || *key == "" || len(token) < 32 || len(token) > 256 {
		return errors.New("certificate, key and a 32–256 byte media control token are required")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	node, err := mediaserver.Start(ctx, mediaserver.Options{
		Listen: *listen, PublicIP: *public, Token: token, CAFile: *ca, Capacity: *capacity,
	})
	if err != nil {
		return err
	}
	defer node.Close()
	server := &http.Server{
		Addr: *control, Handler: node, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	errs := make(chan error, 1)
	go func() { errs <- server.ListenAndServeTLS(*cert, *key) }()
	log.Printf("tayga-media signaling %s, WebRTC %s, capacity %d", *control, *listen, *capacity)
	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		return server.Shutdown(shutdown)
	}
	return nil
}
