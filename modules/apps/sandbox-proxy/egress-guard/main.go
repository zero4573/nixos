package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("egress-guard: ")
	if len(os.Args) == 3 && os.Args[1] == "init-ca" {
		if err := createAuthority(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) >= 4 && os.Args[1] == "relay" {
		log.Fatal(runRelays(os.Args[2], os.Args[3:]))
	}
	if len(os.Args) == 2 && os.Args[1] == "claude-hook" {
		if err := runClaudeHook(os.Stdin, os.Stdout, os.Getenv, directClient()); err != nil {
			log.Print(err)
		}
		return
	}
	configPath := flag.String("config", "/etc/egress-guard.json", "the guard's config (listen, logOnlyListen, caCert, caKey, fullAccess, pathAccess, gitFetchHosts, quietHosts)")
	flag.Parse()

	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	authority, err := loadAuthority(cfg.CACert, cfg.CAKey)
	if err != nil {
		log.Fatal(err)
	}
	serve := func(listen string, logOnly bool) error {
		handler, err := newGuard(cfg, authority, os.Stdout, logOnly)
		if err != nil {
			return err
		}
		srv := &http.Server{Addr: listen, Handler: handler, ReadHeaderTimeout: 30 * time.Second}
		return srv.ListenAndServe()
	}
	if _, err := newPolicy(cfg); err != nil {
		log.Fatal(err)
	}
	log.Printf("enforcing on %s, %d full-access host(s)", cfg.Listen, len(cfg.FullAccess))
	if cfg.LogOnlyListen != "" {
		log.Printf("log only on %s", cfg.LogOnlyListen)
		go func() { log.Fatal(serve(cfg.LogOnlyListen, true)) }()
	}
	log.Fatal(serve(cfg.Listen, false))
}
