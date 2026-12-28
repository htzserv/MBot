package main

import (
	"context"
	"crypto/tls"
	"embed"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/htzserv/MBot/internal/api"
	"github.com/htzserv/MBot/internal/bot"
	"github.com/htzserv/MBot/internal/cli"
	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/fulfill"
	"github.com/htzserv/MBot/internal/scheduler"
	"github.com/htzserv/MBot/internal/version"
)

//go:embed web/*
var webFS embed.FS

func main() {
	cliData := "/var/lib/mbot"
	if envData := os.Getenv("MBOT_DATA"); envData != "" {
		cliData = envData
	}
	// Dispatch CLI subcommands before flag parsing (e.g. mbot menu | status | update | reset-password | serve)
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		if strings.EqualFold(os.Args[1], "serve") {
			os.Args = append([]string{os.Args[0]}, os.Args[2:]...)
		} else if cli.Dispatch(os.Args[1:], cliData) {
			return
		}
	} else if len(os.Args) == 1 && os.Getenv("INVOCATION_ID") == "" && cli.IsInteractiveTTY() {
		// Running bare `mbot` in an interactive terminal opens the CLI menu (systemd always passes flags & INVOCATION_ID)
		cli.RunInteractiveMenu(cliData)
		return
	}

	port := flag.String("port", "2083", "HTTP/HTTPS listen port")
	dataDir := flag.String("data", "/var/lib/mbot", "Data directory for SQLite DB, TLS certs & secret key")
	showVer := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVer {
		if sc := version.ShortCommit(); sc != "" {
			fmt.Printf("MBot v%s (%s)\n", version.Current, sc)
		} else {
			fmt.Printf("MBot v%s\n", version.Current)
		}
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
	_ = store.SetSettingRaw("listen_port", *port)

	fulfiller := &fulfill.Service{Store: store}
	botMgr := bot.NewManager(store, fulfiller)
	fulfiller.Notify = botMgr.SendMessage
	fulfiller.DeliverVPN = botMgr.DeliverOrderCard
	fulfiller.LogTopic = botMgr.LogOpsTopic
	botMgr.StartAll()
	sched := scheduler.New(store, botMgr)
	sched.Start()

	shutdownCh := make(chan struct{}, 1)
	triggerShutdown := func() {
		select {
		case shutdownCh <- struct{}{}:
		default:
		}
	}

	certPath := filepath.Join(*dataDir, "tls.crt")
	keyPath := filepath.Join(*dataDir, "tls.key")
	useTLS := false
	if _, e1 := os.Stat(certPath); e1 == nil {
		if _, e2 := os.Stat(keyPath); e2 == nil {
			if _, kerr := tls.LoadX509KeyPair(certPath, keyPath); kerr == nil {
				useTLS = true
			} else {
				log.Printf("[mbot] WARNING: tls.crt/tls.key invalid (%v); falling back to HTTP", kerr)
			}
		}
	}

	apiSrv := api.NewServer(store, botMgr, fulfiller, webFS, *port, useTLS, triggerShutdown)
	apiSrv.SetBeforeRestore(func() {
		sched.Stop()
		botMgr.StopAll()
	})
	httpSrv := &http.Server{
		Addr:              ":" + *port,
		Handler:           apiSrv.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		scheme := "http"
		if useTLS {
			scheme = "https"
		}
		verLbl := "v" + version.Current
		if sc := version.ShortCommit(); sc != "" {
			verLbl += " (" + sc + ")"
		}
		log.Printf("[mbot] %s listening on %s://0.0.0.0:%s (Desktop: / | Web App: /app | Mini App: /miniapp)", verLbl, scheme, *port)
		var lerr error
		if useTLS {
			lerr = httpSrv.ListenAndServeTLS(certPath, keyPath)
		} else {
			lerr = httpSrv.ListenAndServe()
		}
		if lerr != nil && lerr != http.ErrServerClosed {
			log.Fatalf("[mbot] server error: %v", lerr)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-sigCh:
		log.Println("[mbot] signal received, shutting down...")
	case <-shutdownCh:
		log.Println("[mbot] restart requested, exiting cleanly for systemd...")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	sched.Stop()
	botMgr.StopAll()
}
