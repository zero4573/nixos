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
	configPath := flag.String("config", "/etc/egress-guard.json", "the guard's config (listen, logOnly, caCert, caKey, fullAccess, pathAccess, gitFetchHosts)")
	flag.Parse()

	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	authority, err := loadAuthority(cfg.CACert, cfg.CAKey)
	if err != nil {
		log.Fatal(err)
	}
	handler, err := newGuard(cfg, authority, os.Stdout)
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
	}
	mode := "enforcing"
	if cfg.LogOnly {
		mode = "log only"
	}
	log.Printf("listening on %s (%s), %d full-access host(s)", cfg.Listen, mode, len(cfg.FullAccess))
	log.Fatal(srv.ListenAndServe())
}
