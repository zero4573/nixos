package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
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
)

func guardMain(args []string, stdin io.Reader, stderr io.Writer) int {
	fs := flag.NewFlagSet("claude-hook", flag.ContinueOnError)
	ownersFile := fs.String("push-owners", "", "a file with one git@<host>:<owner> per line: where remotes and pushes may point")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var call struct {
		ToolName  string `json:"tool_name"`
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
	if err := policy.checkCommand(call.ToolInput.Command); err != nil {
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

func (p pushPolicy) checkCommand(command string) error {
	for _, address := range remoteAddresses(command) {
		if err := p.checkAddress(address.shellWord); err != nil {
			return p.refusal(fmt.Sprintf("%s: %v", address.inCommand, err))
		}
	}
	return nil
}

func (p pushPolicy) checkAddress(address shellWord) error {
	if address.dynamic {
		return fmt.Errorf("the address %q is built from a variable or a substitution, write it out so it can be checked", address.text)
	}
	user, host, path, network := splitAddress(address.text)
	if !network {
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

func remoteAddresses(command string) []remoteAddress {
	var found []remoteAddress
	for _, words := range simpleCommands(command) {
		add := func(what string, addresses ...shellWord) {
			for _, a := range addresses {
				found = append(found, remoteAddress{shellWord: a, inCommand: what})
			}
		}
		for i, w := range words {
			if w.text != command && strings.ContainsAny(w.text, " \t\n") {
				found = append(found, remoteAddresses(w.text)...)
			}
			if m := remoteURLSetRe.FindStringSubmatch(w.text); m != nil {
				add("setting a remote's URL", shellWord{m[2], w.dynamic})
			}
			if m := insteadOfKeyRe.FindStringSubmatch(w.text); m != nil {
				add("rewriting remote URLs", shellWord{m[1], w.dynamic})
			}
			if remoteURLKeyRe.MatchString(w.text) && i+1 < len(words) && !strings.HasPrefix(words[i+1].text, "-") {
				add("setting a remote's URL", words[i+1])
			}
			if w.text == "remote" && i+1 < len(words) {
				switch words[i+1].text {
				case "add":
					add("git remote add", positionals(words[i+2:], remoteOptionsWithValue, 1)...)
				case "set-url":
					if !hasWord(words[i+2:], "--delete") {
						add("git remote set-url", positionals(words[i+2:], nil, 1)...)
					}
				}
			}
		}
		if sub, rest := gitSubcommand(words); sub == "push" {
			for i, w := range rest {
				if value, ok := strings.CutPrefix(w.text, "--repo="); ok {
					add("git push", shellWord{value, w.dynamic})
				}
				if w.text == "--repo" && i+1 < len(rest) {
					add("git push", rest[i+1])
				}
			}
			pushOptions := map[string]bool{"--repo": true}
			for o := range pushOptionsWithValue {
				pushOptions[o] = true
			}
			if target := positionals(rest, pushOptions, 0); len(target) > 0 && namesAnAddress(target[0]) {
				add("git push", target[0])
			}
		}
	}
	return found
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

func gitSubcommand(words []shellWord) (string, []shellWord) {
	for i, w := range words {
		if w.text != "git" && !strings.HasSuffix(w.text, "/git") {
			continue
		}
		for j := i + 1; j < len(words); j++ {
			switch {
			case gitOptionsWithValue[words[j].text]:
				j++
			case strings.HasPrefix(words[j].text, "-"):
			default:
				return words[j].text, words[j+1:]
			}
		}
	}
	return "", nil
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
