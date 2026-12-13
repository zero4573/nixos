package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"strings"
)

type config struct {
	Address        string            `json:"address"`
	LocalNames     map[string]string `json:"localNames"`
	LogOnly        bool              `json:"logOnly"`
	DNSListen      string            `json:"dnsListen"`
	HTTPListen     string            `json:"httpListen"`
	TLSListen      string            `json:"tlsListen"`
	CACert         string            `json:"caCert"`
	CAKey          string            `json:"caKey"`
	FullAccess     []string          `json:"fullAccess"`
	PathAccess     []string          `json:"pathAccess"`
	GitFetchHosts  []string          `json:"gitFetchHosts"`
	QuietHosts     []string          `json:"quietHosts"`
	SSHAccess      []string          `json:"sshAccess"`
	MaxURLBytes    int               `json:"maxUrlBytes"`
	MaxHeaderBytes int               `json:"maxHeaderBytes"`
}

const (
	defaultMaxURLBytes    = 4096
	defaultMaxHeaderBytes = 16384
)

func loadConfig(file string) (config, error) {
	var cfg config
	raw, err := os.ReadFile(file)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", file, err)
	}
	cfg.DNSListen = cmp.Or(cfg.DNSListen, ":53")
	cfg.HTTPListen = cmp.Or(cfg.HTTPListen, ":80")
	cfg.TLSListen = cmp.Or(cfg.TLSListen, ":443")
	return cfg, nil
}

type hostPattern struct {
	name       string
	subdomains bool
}

func parseHostPattern(entry string) (hostPattern, error) {
	name := strings.ToLower(strings.TrimSpace(entry))
	pattern := hostPattern{name: name}
	if rest, found := strings.CutPrefix(name, "*."); found {
		pattern = hostPattern{name: rest, subdomains: true}
	}
	if pattern.name == "" || strings.ContainsAny(pattern.name, "*/:@ ") || !strings.Contains(pattern.name, ".") {
		return hostPattern{}, fmt.Errorf("%q is not a host name or *.domain", entry)
	}
	return pattern, nil
}

func (p hostPattern) matches(host string) bool {
	if p.subdomains {
		return strings.HasSuffix(host, "."+p.name)
	}
	return host == p.name
}

type pathGrant struct {
	host   string
	prefix string
}

func parsePathGrant(entry string) (pathGrant, error) {
	host, rest, found := strings.Cut(strings.ToLower(strings.TrimSpace(entry)), "/")
	prefix := "/" + strings.Trim(rest, "/")
	if !found || host == "" || prefix == "/" || strings.ContainsAny(host, "*:@ ") || path.Clean(prefix) != prefix {
		return pathGrant{}, fmt.Errorf("%q is not <host>/<path>", entry)
	}
	return pathGrant{host: host, prefix: prefix}, nil
}

func (g pathGrant) matches(host, cleanPath string) bool {
	if host != g.host {
		return false
	}
	lowered := strings.ToLower(cleanPath)
	return lowered == g.prefix || strings.HasPrefix(lowered, g.prefix+"/") || strings.HasPrefix(lowered, g.prefix+".git/")
}

type policy struct {
	fullAccess     []hostPattern
	pathAccess     []pathGrant
	gitFetchHosts  []hostPattern
	quietHosts     []hostPattern
	sshAccess      []hostPattern
	maxURLBytes    int
	maxHeaderBytes int
}

func newPolicy(cfg config) (*policy, error) {
	p := &policy{maxURLBytes: cfg.MaxURLBytes, maxHeaderBytes: cfg.MaxHeaderBytes}
	if p.maxURLBytes <= 0 {
		p.maxURLBytes = defaultMaxURLBytes
	}
	if p.maxHeaderBytes <= 0 {
		p.maxHeaderBytes = defaultMaxHeaderBytes
	}
	for _, entry := range cfg.FullAccess {
		pattern, err := parseHostPattern(entry)
		if err != nil {
			return nil, fmt.Errorf("fullAccess: %w", err)
		}
		p.fullAccess = append(p.fullAccess, pattern)
	}
	for _, entry := range cfg.GitFetchHosts {
		pattern, err := parseHostPattern(entry)
		if err != nil {
			return nil, fmt.Errorf("gitFetchHosts: %w", err)
		}
		p.gitFetchHosts = append(p.gitFetchHosts, pattern)
	}
	for _, entry := range cfg.QuietHosts {
		pattern, err := parseHostPattern(entry)
		if err != nil {
			return nil, fmt.Errorf("quietHosts: %w", err)
		}
		p.quietHosts = append(p.quietHosts, pattern)
	}
	for _, entry := range cfg.SSHAccess {
		pattern, err := parseHostPattern(entry)
		if err != nil {
			return nil, fmt.Errorf("sshAccess: %w", err)
		}
		p.sshAccess = append(p.sshAccess, pattern)
	}
	for _, entry := range cfg.PathAccess {
		grant, err := parsePathGrant(entry)
		if err != nil {
			return nil, fmt.Errorf("pathAccess: %w", err)
		}
		p.pathAccess = append(p.pathAccess, grant)
	}
	return p, nil
}

func matchesAny(patterns []hostPattern, host string) bool {
	for _, pattern := range patterns {
		if pattern.matches(host) {
			return true
		}
	}
	return false
}

func (p *policy) hasFullAccess(host string) bool {
	return matchesAny(p.fullAccess, strings.ToLower(host))
}

func (p *policy) isQuiet(host string) bool {
	return matchesAny(p.quietHosts, strings.ToLower(host))
}

func (p *policy) unblock(host string) string {
	host = strings.ToLower(host)
	wholeHost := fmt.Sprintf("`sandbox-proxy allow web add %s` lets every sandbox send anything to %s", host, host)
	if matchesAny(p.gitFetchHosts, host) {
		return fmt.Sprintf("`sandbox-proxy allow push add git@%s:<owner>` allows every method under https://%s/<owner>/ and pushes to it, while %s, every account on it included", host, host, wholeHost)
	}
	return wholeHost
}

type verdict struct {
	allowed bool
	rule    string
	reason  string
}

func allow(rule string) verdict        { return verdict{allowed: true, rule: rule} }
func deny(rule, reason string) verdict { return verdict{rule: rule, reason: reason} }

func plainPath(escaped string) (string, bool) {
	lowered := strings.ToLower(escaped)
	for _, odd := range []string{";", "\\", "..", "%2e", "%2f", "%5c", "%3b", "%25"} {
		if strings.Contains(lowered, odd) {
			return "", false
		}
	}
	return path.Clean("/" + escaped), true
}

func headerBytes(header http.Header) int {
	total := 0
	for name, values := range header {
		for _, value := range values {
			total += len(name) + len(value)
		}
	}
	return total
}

func hasBody(r *http.Request) bool {
	return r.ContentLength != 0 || len(r.TransferEncoding) > 0
}

func asksForUpgrade(r *http.Request) bool {
	if r.Header.Get("Upgrade") != "" {
		return true
	}
	for _, value := range r.Header.Values("Connection") {
		if strings.Contains(strings.ToLower(value), "upgrade") {
			return true
		}
	}
	return false
}

func (p *policy) decide(host string, r *http.Request) verdict {
	host = strings.ToLower(host)
	if matchesAny(p.fullAccess, host) {
		return allow("full-access")
	}
	cleanPath, plain := plainPath(r.URL.EscapedPath())
	if plain {
		for _, grant := range p.pathAccess {
			if grant.matches(host, cleanPath) {
				return allow("path-access")
			}
		}
		if r.Method == http.MethodPost && matchesAny(p.gitFetchHosts, host) &&
			strings.HasSuffix(cleanPath, "/git-upload-pack") &&
			r.Header.Get("Content-Type") == "application/x-git-upload-pack-request" {
			return allow("git-fetch")
		}
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return deny("method", fmt.Sprintf("%s to %s is not forwarded: only GET and HEAD leave the sandbox", r.Method, host))
	}
	if asksForUpgrade(r) {
		return deny("upgrade", fmt.Sprintf("a connection upgrade (WebSocket) to %s is not forwarded", host))
	}
	if hasBody(r) {
		return deny("body", fmt.Sprintf("a %s with a body to %s is not forwarded", r.Method, host))
	}
	if size := len(r.URL.RequestURI()); size > p.maxURLBytes {
		return deny("url-size", fmt.Sprintf("the URL is %d bytes, over the %d allowed to %s", size, p.maxURLBytes, host))
	}
	if size := headerBytes(r.Header); size > p.maxHeaderBytes {
		return deny("header-size", fmt.Sprintf("the headers are %d bytes, over the %d allowed to %s", size, p.maxHeaderBytes, host))
	}
	return allow("read")
}
