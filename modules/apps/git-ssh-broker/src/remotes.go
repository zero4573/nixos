package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	remoteURLEntryRe = regexp.MustCompile(`(?is)^remote\.(.+)\.(push)?url$`)
	rewriteEntryRe   = regexp.MustCompile(`(?is)^url\.(.+)\.(push)?insteadof$`)
)

type foreignRemote struct{ repo, remote, url string }

func checkRemotesMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-remotes", flag.ContinueOnError)
	ownersFile := fs.String("push-owners", "", "a file with one git@<host>:<owner> per line: where pushes may go")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	policy, err := readPushOwners(*ownersFile)
	if err != nil {
		fmt.Fprintf(stderr, "git-ssh-broker: %v\n", err)
		return 2
	}
	for _, dotGit := range fs.Args() {
		for _, f := range policy.foreignRemotes(dotGit) {
			fmt.Fprintf(stdout, "%s\t%s\t%s\n", f.repo, f.remote, f.url)
		}
	}
	return 0
}

func (p pushPolicy) foreignRemotes(dotGit string) []foreignRemote {
	out, err := exec.Command("git", "config", "--file", gitConfigFile(dotGit), "-z", "--get-regexp", `^(remote|url)\.`).Output()
	if err != nil {
		return nil
	}
	urls, pushURLs := map[string][]string{}, map[string][]string{}
	var rewrites []string
	for _, entry := range strings.Split(string(out), "\x00") {
		key, value, _ := strings.Cut(entry, "\n")
		if m := remoteURLEntryRe.FindStringSubmatch(key); m != nil {
			if m[2] != "" {
				pushURLs[m[1]] = append(pushURLs[m[1]], value)
			} else {
				urls[m[1]] = append(urls[m[1]], value)
			}
		}
		if m := rewriteEntryRe.FindStringSubmatch(key); m != nil {
			rewrites = append(rewrites, m[1])
		}
	}
	for remote, pushed := range pushURLs {
		urls[remote] = pushed
	}
	repo := filepath.Dir(dotGit)
	var foreign []foreignRemote
	for remote, targets := range urls {
		for _, url := range targets {
			if p.checkAddress(shellWord{text: url}, true) != nil {
				foreign = append(foreign, foreignRemote{repo, remote, url})
			}
		}
	}
	for _, base := range rewrites {
		if p.checkAddress(shellWord{text: base}, true) != nil {
			foreign = append(foreign, foreignRemote{repo, "(URL rewrite)", base})
		}
	}
	sort.Slice(foreign, func(i, j int) bool {
		return foreign[i].remote+"\x00"+foreign[i].url < foreign[j].remote+"\x00"+foreign[j].url
	})
	return foreign
}

func gitConfigFile(dotGit string) string {
	content, err := os.ReadFile(dotGit)
	if err != nil {
		return filepath.Join(dotGit, "config")
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(content)), "gitdir:"))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(filepath.Dir(dotGit), gitDir)
	}
	if common, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		commonDir := strings.TrimSpace(string(common))
		if !filepath.IsAbs(commonDir) {
			commonDir = filepath.Join(gitDir, commonDir)
		}
		gitDir = commonDir
	}
	return filepath.Join(gitDir, "config")
}
