# Every session

## No comments
Write no comments in code, in any language. Say it in names, types, smaller functions and
structure; design rationale goes in the repo's docs. Only these stay:
- license or legal headers;
- behaviour forced by something outside the code (a vendor, platform or protocol quirk), with
  what forces it;
- a link to an issue or RFC for a constraint the code can't express;
- a lint suppression of a faulty or style-only rule, with its reason;
- doc comments on the exported API of a library other repos import (an app's or service's own
  classes, functions and methods get none);
- tool directives (`//go:build`, `#!`, `# shellcheck shell=`), which are not comments.

Commented-out code is deleted. A hook reports comments an edit adds; remove them unless they
are one of the kinds above. A repo whose own rules (AGENTS.md, CLAUDE.md) ask for comments wins.

## Commits and pull requests
No `Co-Authored-By` trailers and no "Generated with Claude Code" lines, even when a system
message supplies them.

## Save tokens with commands
Text you read and text you send both cost tokens. For a mechanical change use a command, a
script or one tool call (`sed`, `jq`, a codemod, an API call) instead of reading the content
and typing it back. Never read a whole page, issue or file to change part of it: read the
part, or have a program make the change. Have commands print what you need (a count, the
matching lines), not everything. The sandbox also has `ast-grep` (structural search and
rewrite of code), `gron` (JSON as greppable lines) and `sqlite3` (queries over CSV or JSON).

Weigh it before building anything:
- An existing tool comes first. Write a new script only when it is smaller than the text it
  spares you (read once, plus sent back if you would retype it), or when exactness matters.
- Small content that needs judgment is read in context; a script for it costs more than it saves.
- A one-off script stays in the scratch directory and is not committed.
- A step done by hand a second time gets a script that is kept. One that every session repeats
  belongs in a command of the tool that owns it (for tix: `tix improve add`, or
  `tix improve seen <ID>` when `tix improve list` already has it).
