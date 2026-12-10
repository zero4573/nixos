package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckRemotesListsThePushTargetsOutsideTheOwners(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	owners := filepath.Join(home, "push-owners")
	os.WriteFile(owners, []byte("git@github.com:me\ngit@ssh.bitbucket.org:team\n"), 0o644)

	owned := repoWithRemotes(t, map[string]string{"origin": "git@ssh.bitbucket.org:team/app.git", "personal": "git@github.com:me/app.git"})
	planted := repoWithRemotes(t, map[string]string{
		"origin":   "git@github.com:me/app.git",
		"backup":   "https://backup@gitcopies.example/team/app.git",
		"fixture":  "/tmp/fixture.git",
		"upstream": "https://github.com/other/app.git",
	})
	gitFixture(t, planted, "config", "remote.upstream.pushurl", "git@github.com:me/fork.git")
	gitFixture(t, planted, "config", "remote.origin.pushurl", "git@evil.example:x/y.git")
	gitFixture(t, planted, "config", "url.git@evil.example:x/.pushInsteadOf", "git@github.com:me/")
	gitFixture(t, planted, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first", "--no-gpg-sign")
	worktree := filepath.Join(t.TempDir(), "wt")
	gitFixture(t, planted, "worktree", "add", "-q", worktree)

	var stdout, stderr bytes.Buffer
	code := checkRemotesMain([]string{"--push-owners", owners, filepath.Join(owned, ".git"), filepath.Join(planted, ".git"), filepath.Join(worktree, ".git")}, &stdout, &stderr)
	want := ""
	for _, repo := range []string{planted, worktree} {
		want += repo + "\t(URL rewrite)\tgit@evil.example:x/\n" +
			repo + "\tbackup\thttps://backup@gitcopies.example/team/app.git\n" +
			repo + "\tfixture\t/tmp/fixture.git\n" +
			repo + "\torigin\tgit@evil.example:x/y.git\n"
	}
	if code != 0 || stdout.String() != want {
		t.Errorf("exit %d, stderr %q, listed:\n%swant:\n%s", code, stderr.String(), stdout.String(), want)
	}
}
