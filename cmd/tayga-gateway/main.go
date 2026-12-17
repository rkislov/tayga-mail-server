// SPDX-License-Identifier: Apache-2.0
// Command tayga-gateway terminates a private SIP trunk for Tayga meetings.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/tayga/tms/internal/meetinggateway"
	"github.com/tayga/tms/internal/version"
)

func main() {
	worker := flag.String("transcoder", "", "serve isolated video worker from JSON configuration")
	path := flag.String("config", "", "path to gateway JSON configuration")
	show := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *show {
		fmt.Println(version.For("tayga-gateway"))
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *worker != "" {
		if *path != "" {
			log.Fatal("choose either -config or -transcoder")
		}
		if err := meetinggateway.RunTranscoder(ctx, *worker); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *path == "" {
		log.Fatal("-config is required")
	}
	cfg, err := meetinggateway.ReadConfig(*path)
	if err != nil {
		log.Fatal(err)
	}
	gateway, err := meetinggateway.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("Tayga SIP gateway, UDP %s, %d mapped extensions, %d lines", cfg.Listen, len(cfg.Routes), cfg.LineCount())
	if err = gateway.Serve(ctx); err != nil {
		log.Fatal(err)
	}
}
