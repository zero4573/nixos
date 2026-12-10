package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type shellWord struct {
	text    string
	dynamic bool
}

type remoteAddress struct {
	shellWord
	inCommand string
	push      bool
}

type pushCall struct {
	dir       shellWord
	remote    string
	jj        bool
	inCommand string
}

var (
	remoteURLKeyRe = regexp.MustCompile(`(?i)^remote\..+\.(push)?url$`)
	remoteURLSetRe = regexp.MustCompile(`(?i)^remote\..+\.(push)?url=(.*)$`)
	insteadOfKeyRe = regexp.MustCompile(`(?i)^url\.(.+)\.(push)?insteadof(=.*)?$`)
	scpAddressRe   = regexp.MustCompile(`^(?:([^@/:]+)@)?([^@/:]+):(.*)$`)
	sshURLRe       = regexp.MustCompile(`^(?i:ssh|git\+ssh)://(?:([^@/:]+)@)?([^@/:]+)(?::[0-9]+)?/(.*)$`)

	gitOptionsWithValue    = map[string]bool{"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true, "--exec-path": true, "--config-env": true}
	pushOptionsWithValue   = map[string]bool{"-o": true, "--push-option": true, "--receive-pack": true, "--exec": true}
	remoteOptionsWithValue = map[string]bool{"-t": true, "-m": true}
	jjOptionsWithValue     = map[string]bool{"-R": true, "--repository": true, "--remote": true, "-b": true, "--bookmark": true, "-r": true, "--revisions": true, "-c": true, "--change": true, "--named": true, "--at-op": true, "--at-operation": true, "--config": true, "--config-file": true, "--color": true}
)

func guardMain(args []string, stdin io.Reader, stderr io.Writer) int {
	fs := flag.NewFlagSet("claude-hook", flag.ContinueOnError)
	ownersFile := fs.String("push-owners", "", "a file with one git@<host>:<owner> per line: where remotes and pushes may point")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var call struct {
		ToolName  string `json:"tool_name"`
		Cwd       string `json:"cwd"`
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	if err := json.NewDecoder(stdin).Decode(&call); err != nil || call.ToolName != "Bash" {
		return 0
	}
	policy, err := readPushOwners(*ownersFile)
	if err != nil {
		fmt.Fprintf(stderr, "git-ssh-broker: %v\n", err)
		return 2
	}
	if err := policy.checkCommand(call.ToolInput.Command, call.Cwd); err != nil {
		fmt.Fprintf(stderr, "git-ssh-broker: %v\n", err)
		return 2
	}
	return 0
}

func readPushOwners(file string) (pushPolicy, error) {
	f, err := os.Open(file)
	if err != nil {
		return pushPolicy{}, nil
	}
	defer f.Close()
	var owners []string
	for lines := bufio.NewScanner(f); lines.Scan(); {
		if line := strings.TrimSpace(lines.Text()); line != "" {
			owners = append(owners, line)
		}
	}
	return newPushPolicy(owners)
}

func (p pushPolicy) checkCommand(command, cwd string) error {
	if cwd == "" {
		cwd = "."
	}
	addresses, pushes := commandTargets(command, shellWord{text: cwd})
	for _, address := range addresses {
		if err := p.checkAddress(address.shellWord, address.push); err != nil {
			return p.refusal(fmt.Sprintf("%s: %v", address.inCommand, err))
		}
	}
	for _, call := range pushes {
		if err := p.checkPush(call); err != nil {
			return p.refusal(fmt.Sprintf("%s: %v", call.inCommand, err))
		}
	}
	return nil
}

func (p pushPolicy) checkAddress(address shellWord, push bool) error {
	if address.dynamic {
		return fmt.Errorf("the address %q is built from a variable or a substitution, write it out so it can be checked", address.text)
	}
	user, host, path, network := splitAddress(address.text)
	if !network {
		if push {
			return fmt.Errorf("%s is not an ssh address, and pushes go over ssh to git@<host>:<owner>/<repo> only", address.text)
		}
		return nil
	}
	if host == "" {
		return fmt.Errorf("%s is not a git@<host>:<owner>/<repo> address", address.text)
	}
	if user != "git" || !p.allows(host, path) {
		return fmt.Errorf("%s is outside the places this sandbox may add as a remote or push to", address.text)
	}
	return nil
}

func (p pushPolicy) checkPush(call pushCall) error {
	if call.dir.dynamic {
		return fmt.Errorf("the directory it runs in is built from a variable or a substitution, write it out so the repository's remotes can be checked")
	}
	repo, ok := repositoryOf(call)
	if !ok {
		return nil
	}
	remotes := []string{call.remote}
	if call.remote == "" {
		out, err := repo.git("remote")
		if err != nil {
			return fmt.Errorf("the remotes of %s cannot be listed, so where this push goes cannot be checked: %v", call.dir.text, err)
		}
		remotes = strings.Fields(out)
	}
	for _, remote := range remotes {
		out, err := repo.git("remote", "get-url", "--push", "--all", remote)
		if err != nil {
			return fmt.Errorf("%s has no remote named %q at this moment, so where this push goes cannot be checked", call.dir.text, remote)
		}
		for _, url := range strings.Split(strings.TrimSpace(out), "\n") {
			if err := p.checkAddress(shellWord{text: url}, true); err != nil {
				return fmt.Errorf("the remote %q of %s: %v", remote, call.dir.text, err)
			}
		}
	}
	return nil
}

type repository struct{ gitArgs []string }

func (r repository) git(args ...string) (string, error) {
	out, err := exec.Command("git", append(append([]string{"--no-pager"}, r.gitArgs...), args...)...).Output()
	return string(out), err
}

func repositoryOf(call pushCall) (repository, bool) {
	if call.jj {
		if gitDir, ok := jjGitDir(call.dir.text); ok {
			return repository{[]string{"--git-dir", gitDir}}, true
		}
	}
	repo := repository{[]string{"-C", call.dir.text}}
	_, err := repo.git("rev-parse", "--git-dir")
	return repo, err == nil
}

func jjGitDir(dir string) (string, bool) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	for {
		store := filepath.Join(dir, ".jj", "repo", "store")
		if target, err := os.ReadFile(filepath.Join(store, "git_target")); err == nil {
			gitDir := strings.TrimSpace(string(target))
			if !filepath.IsAbs(gitDir) {
				gitDir = filepath.Join(store, gitDir)
			}
			return gitDir, true
		}
		if info, err := os.Stat(filepath.Join(store, "git")); err == nil && info.IsDir() {
			return filepath.Join(store, "git"), true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func enter(dir, target shellWord) shellWord {
	if dir.dynamic || target.dynamic || target.text == "-" {
		return shellWord{dynamic: true}
	}
	path := target.text
	if rest, ok := strings.CutPrefix(path, "~"); ok && (rest == "" || rest[0] == '/') {
		path = os.Getenv("HOME") + rest
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir.text, path)
	}
	return shellWord{text: filepath.Clean(path)}
}

func splitAddress(address string) (user, host, path string, network bool) {
	if scheme, _, ok := strings.Cut(address, "://"); ok {
		if strings.EqualFold(scheme, "file") {
			return "", "", "", false
		}
		if m := sshURLRe.FindStringSubmatch(address); m != nil {
			return m[1], m[2], m[3], true
		}
		return "", "", "", true
	}
	if m := scpAddressRe.FindStringSubmatch(address); m != nil {
		return m[1], m[2], m[3], true
	}
	return "", "", "", false
}

func commandTargets(command string, dir shellWord) ([]remoteAddress, []pushCall) {
	var found []remoteAddress
	var pushes []pushCall
	for _, words := range simpleCommands(command) {
		add := func(what string, push bool, addresses ...shellWord) {
			for _, a := range addresses {
				found = append(found, remoteAddress{shellWord: a, inCommand: what, push: push})
			}
		}
		if words[0].text == "cd" || words[0].text == "pushd" {
			target := shellWord{text: "~"}
			if args := positionals(words[1:], nil, 0); len(args) > 0 {
				target = args[0]
			}
			dir = enter(dir, target)
			continue
		}
		for i, w := range words {
			if w.text != command && strings.ContainsAny(w.text, " \t\n") {
				addresses, calls := commandTargets(w.text, dir)
				found, pushes = append(found, addresses...), append(pushes, calls...)
			}
			if m := remoteURLSetRe.FindStringSubmatch(w.text); m != nil {
				add("setting a remote's URL", false, shellWord{m[2], w.dynamic})
			}
			if m := insteadOfKeyRe.FindStringSubmatch(w.text); m != nil {
				add("rewriting remote URLs", false, shellWord{m[1], w.dynamic})
			}
			if remoteURLKeyRe.MatchString(w.text) && i+1 < len(words) && !strings.HasPrefix(words[i+1].text, "-") {
				add("setting a remote's URL", false, words[i+1])
			}
			if w.text == "remote" && i+1 < len(words) {
				switch words[i+1].text {
				case "add":
					add("git remote add", false, positionals(words[i+2:], remoteOptionsWithValue, 1)...)
				case "set-url":
					if !hasWord(words[i+2:], "--delete") {
						add("git remote set-url", false, positionals(words[i+2:], nil, 1)...)
					}
				}
			}
		}
		if call, ok := jjPush(words, dir); ok {
			pushes = append(pushes, call)
			continue
		}
		if sub, rest, inDirs := gitSubcommand(words); sub == "push" {
			pushDir := dir
			for _, d := range inDirs {
				pushDir = enter(pushDir, d)
			}
			named := false
			for i, w := range rest {
				if value, ok := strings.CutPrefix(w.text, "--repo="); ok {
					add("git push", true, shellWord{value, w.dynamic})
					named = true
				}
				if w.text == "--repo" && i+1 < len(rest) {
					add("git push", true, rest[i+1])
					named = true
				}
			}
			pushOptions := map[string]bool{"--repo": true}
			for o := range pushOptionsWithValue {
				pushOptions[o] = true
			}
			target := positionals(rest, pushOptions, 0)
			switch {
			case len(target) > 0 && (target[0].dynamic || namesAnAddress(target[0])):
				add("git push", true, target[0])
			case len(target) > 0:
				pushes = append(pushes, pushCall{dir: pushDir, remote: target[0].text, inCommand: "git push"})
			case !named:
				pushes = append(pushes, pushCall{dir: pushDir, inCommand: "git push"})
			}
		}
	}
	return found, pushes
}

func jjPush(words []shellWord, dir shellWord) (pushCall, bool) {
	for i, w := range words {
		if w.text != "jj" && !strings.HasSuffix(w.text, "/jj") {
			continue
		}
		rest := words[i+1:]
		if sub := positionals(rest, jjOptionsWithValue, 0); len(sub) < 2 || sub[0].text != "git" || sub[1].text != "push" {
			return pushCall{}, false
		}
		call := pushCall{dir: dir, jj: true, inCommand: "jj git push"}
		for j, o := range rest {
			name, value, joined := strings.Cut(o.text, "=")
			if !joined && j+1 < len(rest) {
				value = rest[j+1].text
			}
			dynamic := o.dynamic || (!joined && j+1 < len(rest) && rest[j+1].dynamic)
			switch name {
			case "-R", "--repository":
				call.dir = enter(call.dir, shellWord{value, dynamic})
			case "--remote":
				call.remote = value
				if dynamic {
					call.dir = shellWord{dynamic: true}
				}
			}
		}
		return call, true
	}
	return pushCall{}, false
}

func namesAnAddress(w shellWord) bool {
	return strings.ContainsAny(w.text, "/:") || strings.HasPrefix(w.text, ".")
}

func hasWord(words []shellWord, text string) bool {
	for _, w := range words {
		if w.text == text {
			return true
		}
	}
	return false
}

func positionals(words []shellWord, optionsWithValue map[string]bool, skip int) []shellWord {
	var out []shellWord
	for i := 0; i < len(words); i++ {
		switch {
		case optionsWithValue[words[i].text]:
			i++
		case strings.HasPrefix(words[i].text, "-"):
		default:
			out = append(out, words[i])
		}
	}
	if len(out) < skip {
		return nil
	}
	return out[skip:]
}

func gitSubcommand(words []shellWord) (string, []shellWord, []shellWord) {
	var inDirs []shellWord
	for i, w := range words {
		if w.text != "git" && !strings.HasSuffix(w.text, "/git") {
			continue
		}
		for j := i + 1; j < len(words); j++ {
			switch {
			case gitOptionsWithValue[words[j].text]:
				if words[j].text == "-C" && j+1 < len(words) {
					inDirs = append(inDirs, words[j+1])
				}
				j++
			case strings.HasPrefix(words[j].text, "-"):
			default:
				return words[j].text, words[j+1:], inDirs
			}
		}
	}
	return "", nil, nil
}

func simpleCommands(command string) [][]shellWord {
	var commands [][]shellWord
	var words []shellWord
	var word shellWord
	inWord := false
	endWord := func() {
		if inWord {
			words = append(words, word)
		}
		word, inWord = shellWord{}, false
	}
	endCommand := func() {
		endWord()
		if len(words) > 0 {
			commands = append(commands, words)
		}
		words = nil
	}
	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		switch c := runes[i]; c {
		case '\'':
			inWord = true
			for i++; i < len(runes) && runes[i] != '\''; i++ {
				word.text += string(runes[i])
			}
		case '"':
			inWord = true
			for i++; i < len(runes) && runes[i] != '"'; i++ {
				if runes[i] == '\\' && i+1 < len(runes) {
					i++
				} else if runes[i] == '$' || runes[i] == '`' {
					word.dynamic = true
				}
				word.text += string(runes[i])
			}
		case '\\':
			if i+1 < len(runes) {
				i++
				if runes[i] != '\n' {
					inWord = true
					word.text += string(runes[i])
				}
			}
		case ' ', '\t':
			endWord()
		case ';', '|', '&', '\n', '(', ')', '{', '}':
			endCommand()
		case '$', '`':
			inWord, word.dynamic = true, true
			word.text += string(c)
			if c == '$' && i+1 < len(runes) && (runes[i+1] == '(' || runes[i+1] == '{') {
				closing := map[rune]rune{'(': ')', '{': '}'}[runes[i+1]]
				for i++; i < len(runes) && runes[i] != closing; i++ {
					word.text += string(runes[i])
				}
				word.text += string(closing)
			}
		default:
			inWord = true
			word.text += string(c)
		}
	}
	endCommand()
	return commands
}
