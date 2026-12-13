package main

import (
	"flag"
	"log"
	"os"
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
	if len(os.Args) == 4 && os.Args[1] == "connect" {
		if err := connectThrough(os.Getenv("SANDBOX_EGRESS_GUARD"), os.Args[2], os.Args[3], os.Stdin, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "claude-hook" {
		if err := runClaudeHook(os.Stdin, os.Stdout, os.Getenv, directClient()); err != nil {
			log.Print(err)
		}
		return
	}
	configPath := flag.String("config", "/etc/egress-guard.json", "the guard's config (address, logOnly, localNames, dnsListen, httpListen, tlsListen, caCert, caKey, fullAccess, pathAccess, gitFetchHosts, quietHosts, sshAccess)")
	flag.Parse()

	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	authority, err := loadAuthority(cfg.CACert, cfg.CAKey)
	if err != nil {
		log.Fatal(err)
	}
	g, err := newGuard(cfg, authority, os.Stdout)
	if err != nil {
		log.Fatal(err)
	}
	l, err := listen(cfg)
	if err != nil {
		log.Fatal(err)
	}
	mode := "enforcing"
	if cfg.LogOnly {
		mode = "log only"
	}
	log.Printf("%s as %s (DNS %s, HTTP %s, TLS %s), %d full-access host(s)", mode, cfg.Address, cfg.DNSListen, cfg.HTTPListen, cfg.TLSListen, len(cfg.FullAccess))
	log.Fatal(g.serve(l))
}
