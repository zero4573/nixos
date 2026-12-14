package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"strings"
	"time"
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
	AnyAddress     bool              `json:"anyAddress"`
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
	if pattern.name == "" || strings.ContainsAny(pattern.name, "*/:@ ") || !strings.Contains(pattern.name, ".") || hasNumericTopLabel(pattern.name) {
		return hostPattern{}, fmt.Errorf("%q is not a host name or *.domain", entry)
	}
	return pattern, nil
}

func hasNumericTopLabel(name string) bool {
	top := name[strings.LastIndex(name, ".")+1:]
	return top != "" && strings.Trim(top, "0123456789") == ""
}

func (p hostPattern) matches(host string) bool {
	if p.subdomains {
		return strings.HasSuffix(host, "."+p.name)
	}
	return host == p.name
}

type access struct {
	names  []hostPattern
	ranges []netip.Prefix
}

func parseAddressRange(entry string) (netip.Prefix, bool) {
	entry = strings.TrimSpace(entry)
	if prefix, err := netip.ParsePrefix(entry); err == nil {
		return prefix.Masked(), true
	}
	if addr, err := netip.ParseAddr(entry); err == nil {
		return netip.PrefixFrom(addr, addr.BitLen()), true
	}
	return netip.Prefix{}, false
}

func parseAccess(entries []string) (access, error) {
	var a access
	for _, entry := range entries {
		if prefix, ok := parseAddressRange(entry); ok {
			a.ranges = append(a.ranges, prefix)
			continue
		}
		pattern, err := parseHostPattern(entry)
		if err != nil {
			return access{}, fmt.Errorf("%w, an address or an address range", err)
		}
		a.names = append(a.names, pattern)
	}
	return a, nil
}

func inRanges(ranges []netip.Prefix, addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, prefix := range ranges {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func lookupAddresses(ctx context.Context, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func (p *policy) admits(a access, host string) (netip.Addr, bool) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap(), inRanges(a.ranges, addr)
	}
	if len(a.ranges) == 0 {
		return netip.Addr{}, false
	}
	addrs, err := p.lookup(context.Background(), host)
	if err != nil {
		return netip.Addr{}, false
	}
	for _, addr := range addrs {
		if inRanges(a.ranges, addr) {
			return addr.Unmap(), true
		}
	}
	return netip.Addr{}, false
}

func isAddress(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil
}

func rangeExample(host string) string {
	addr, err := netip.ParseAddr(host)
	if err != nil || !addr.Is4() {
		return ""
	}
	return netip.PrefixFrom(addr, 24).Masked().String()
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
	fullAccess     access
	pathAccess     []pathGrant
	gitFetchHosts  []hostPattern
	quietHosts     []hostPattern
	sshAccess      access
	maxURLBytes    int
	maxHeaderBytes int
	lookup         func(ctx context.Context, host string) ([]netip.Addr, error)
}

func newPolicy(cfg config) (*policy, error) {
	p := &policy{maxURLBytes: cfg.MaxURLBytes, maxHeaderBytes: cfg.MaxHeaderBytes, lookup: lookupAddresses}
	if p.maxURLBytes <= 0 {
		p.maxURLBytes = defaultMaxURLBytes
	}
	if p.maxHeaderBytes <= 0 {
		p.maxHeaderBytes = defaultMaxHeaderBytes
	}
	var err error
	if p.fullAccess, err = parseAccess(cfg.FullAccess); err != nil {
		return nil, fmt.Errorf("fullAccess: %w", err)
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
	if p.sshAccess, err = parseAccess(cfg.SSHAccess); err != nil {
		return nil, fmt.Errorf("sshAccess: %w", err)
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

func (p *policy) fullAccessTo(host string) (verdict, bool) {
	host = strings.ToLower(host)
	if matchesAny(p.fullAccess.names, host) {
		return allow("full-access"), true
	}
	if addr, ok := p.admits(p.fullAccess, host); ok {
		return verdict{allowed: true, rule: "full-access-range", address: addr.String()}, true
	}
	return verdict{}, false
}

func (p *policy) isQuiet(host string) bool {
	return matchesAny(p.quietHosts, strings.ToLower(host))
}

func (p *policy) unblock(host string) string {
	host = strings.ToLower(host)
	if example := rangeExample(host); example != "" {
		return fmt.Sprintf("`sandbox-proxy allow web add %s` (or a range holding it, like %s) lets every sandbox send anything to it", host, example)
	}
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
	address string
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
	if granted, ok := p.fullAccessTo(host); ok {
		return granted
	}
	if isAddress(host) {
		return deny("address", host+" is an address outside every allowed range")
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
