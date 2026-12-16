package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/htzserv/MBot/internal/api"
	"github.com/htzserv/MBot/internal/bot"
	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/fulfill"
	"github.com/htzserv/MBot/internal/version"
)

//go:embed web/*
var webFS embed.FS

func main() {
	port := flag.String("port", "2083", "HTTP listen port")
	dataDir := flag.String("data", "/var/lib/mbot", "Data directory for SQLite DB & secret key")
	showVer := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVer {
		fmt.Printf("MBot v%s\n", version.Current)
		return
	}

	if envPort := os.Getenv("MBOT_PORT"); envPort != "" {
		*port = envPort
	}
	if envData := os.Getenv("MBOT_DATA"); envData != "" {
		*dataDir = envData
	}

	store, err := db.Open(*dataDir)
	if err != nil {
		log.Fatalf("[mbot] failed to open database: %v", err)
	}
	defer store.Close()

	fulfiller := &fulfill.Service{Store: store}
	tgBot := bot.New(store, fulfiller)
	fulfiller.Notify = tgBot.SendMessage
	tgBot.Start()

	shutdownCh := make(chan struct{}, 1)
	triggerShutdown := func() {
		select {
		case shutdownCh <- struct{}{}:
		default:
		}
	}

	apiSrv := api.NewServer(store, tgBot, fulfiller, webFS, triggerShutdown)
	httpSrv := &http.Server{
		Addr:              ":" + *port,
		Handler:           apiSrv.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("[mbot] v%s listening on http://0.0.0.0:%s (Desktop: / | Web App: /app)", version.Current, *port)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[mbot] http server error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-sigCh:
		log.Println("[mbot] signal received, shutting down...")
	case <-shutdownCh:
		log.Println("[mbot] restart requested after update, exiting cleanly for systemd...")
	}

	tgBot.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}
