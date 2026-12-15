// Package risk sorts a permission request into normal or risky (D3).
//
// Risky requests cannot be approved from the list: the user attaches and
// answers Claude's own prompt, or types an explicit override. The classifier
// errs towards risky: a command it cannot parse is risky.
package risk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Verdict is the classifier's answer.
type Verdict struct {
	Risky bool
	Why   string // for risky: what could go wrong, in a few words
}

func risky(why string) Verdict { return Verdict{Risky: true, Why: why} }

// Classify looks at one tool call made in cwd.
func Classify(tool string, input json.RawMessage, cwd string) Verdict {
	var in map[string]any
	if len(input) > 0 && json.Unmarshal(input, &in) != nil {
		return risky("could not read the request")
	}
	str := func(k string) string { v, _ := in[k].(string); return v }
	switch tool {
	case "Bash":
		return Command(str("command"), cwd)
	case "Write", "Edit", "MultiEdit", "NotebookEdit":
		p := str("file_path")
		if p == "" {
			p = str("notebook_path")
		}
		if isSecret(p) {
			return risky("writes a secrets file")
		}
		if !inside(p, cwd) {
			return risky("writes outside the project")
		}
	case "Read":
		if isSecret(str("file_path")) {
			return risky("reads a secrets file")
		}
	}
	return Verdict{}
}

// Command classifies a shell command line.
func Command(cmd, cwd string) Verdict {
	segs, ok := split(cmd)
	if !ok {
		return risky("could not parse the command")
	}
	for i, seg := range segs {
		if v := segment(seg.words, cwd, 0); v.Risky {
			return v
		}
		// curl … | sh: running what was just downloaded.
		if seg.pipeIn && i > 0 && isShell(seg.words) && fetches(segs[i-1].words) {
			return risky("pipes a download into a shell")
		}
	}
	return Verdict{}
}

// segment classifies one simple command (no operators). depth limits sh -c recursion.
func segment(w []word, cwd string, depth int) Verdict {
	// Redirections first: they apply whatever the command is.
	var args []string
	for i := 0; i < len(w); i++ {
		t := w[i]
		if !t.quoted && isRedirect(t.s) {
			if i+1 < len(w) {
				if t.s[len(t.s)-1] == '>' {
					if v := writeTarget(w[i+1].s, cwd); v.Risky {
						return v
					}
				}
				i++
			}
			continue
		}
		args = append(args, t.s)
	}
	// Strip leading env assignments and wrappers that run the rest.
	for len(args) > 0 {
		a := args[0]
		switch {
		case strings.Contains(a, "=") && !strings.HasPrefix(a, "=") && !strings.ContainsAny(a[:strings.Index(a, "=")], "/-"):
			args = args[1:]
		case a == "{" || a == "}" || a == "!" || a == "if" || a == "then" || a == "else" || a == "elif" ||
			a == "do" || a == "while" || a == "until" || a == "fi" || a == "done":
			args = args[1:]
		case a == "for" || a == "case" || a == "function" || a == "select":
			return Verdict{} // the loop header itself runs nothing; its body is other segments
		case a == "sudo" || a == "doas":
			return risky("runs as root")
		case a == "env" || a == "nohup" || a == "time" || a == "command" || a == "exec" || a == "nice":
			args = args[1:]
			for len(args) > 0 && strings.HasPrefix(args[0], "-") {
				args = args[1:]
			}
		case a == "xargs":
			args = args[1:]
			for len(args) > 0 && strings.HasPrefix(args[0], "-") {
				args = args[1:]
			}
		default:
			goto run
		}
	}
	return Verdict{}
run:
	name := filepath.Base(args[0])
	rest := args[1:]
	for _, a := range args {
		if isSecret(a) {
			return risky("touches a secrets file")
		}
	}
	switch name {
	case "sh", "bash", "zsh", "dash", "fish":
		for i, a := range rest {
			if a == "-c" && i+1 < len(rest) {
				if depth > 3 {
					return risky("could not parse the command")
				}
				segs, ok := split(rest[i+1])
				if !ok {
					return risky("could not parse the command")
				}
				for _, s := range segs {
					if v := segment(s.words, cwd, depth+1); v.Risky {
						return v
					}
				}
				return Verdict{}
			}
		}
	case "eval":
		return risky("runs a command built at run time")
	case "rm":
		if hasFlag(rest, "r", "recursive") || hasFlag(rest, "R", "") {
			return risky("deletes a directory tree")
		}
		for _, a := range nonFlags(rest) {
			if !inside(a, cwd) {
				return risky("deletes outside the project")
			}
		}
	case "shred", "dd", "mkfs", "diskutil", "fdisk":
		return risky(name + " can destroy data")
	case "chmod", "chown", "chgrp":
		if hasFlag(rest, "R", "recursive") {
			return risky("changes permissions recursively")
		}
	case "mv", "cp", "tee", "touch", "mkdir", "ln", "install", "rsync":
		for _, a := range nonFlags(rest) {
			if v := writeTarget(a, cwd); v.Risky && (name != "cp" && name != "rsync" || a == lastNonFlag(rest)) {
				return v
			}
		}
	case "git":
		return gitVerdict(rest)
	case "curl", "wget", "http", "xh":
		if sends(name, rest) {
			return risky("sends data to a server")
		}
	case "npm", "pnpm", "yarn", "bun":
		if first(rest) == "publish" || first(rest) == "unpublish" || first(rest) == "deprecate" {
			return risky("publishes a package")
		}
	case "cargo", "gem", "twine", "poetry", "flit", "hatch":
		if f := first(rest); f == "publish" || f == "push" || f == "upload" || f == "yank" {
			return risky("publishes a package")
		}
	case "gh":
		switch strings.Join(take(nonFlags(rest), 2), " ") {
		case "pr merge", "repo delete", "release create", "release delete", "secret set", "secret delete":
			return risky("changes the GitHub repository")
		}
	case "docker", "podman":
		switch strings.Join(take(nonFlags(rest), 2), " ") {
		case "system prune", "volume prune", "volume rm", "image prune", "container prune", "rmi", "push":
			return risky("deletes or publishes container data")
		}
		if f := first(rest); f == "push" || f == "rmi" {
			return risky("deletes or publishes container data")
		}
	case "kubectl", "helm":
		switch first(nonFlags(rest)) {
		case "delete", "apply", "replace", "patch", "scale", "drain", "uninstall", "upgrade", "install", "rollback":
			return risky("changes a cluster")
		}
	case "terraform", "tofu", "pulumi":
		switch first(nonFlags(rest)) {
		case "apply", "destroy", "import", "up", "state":
			return risky("changes infrastructure")
		}
	case "psql", "mysql", "sqlite3", "mongosh", "redis-cli", "dropdb", "createdb":
		return risky("talks to a database")
	case "prisma", "alembic", "knex", "sequelize", "flyway", "liquibase", "migrate", "goose", "atlas":
		return risky("runs database migrations")
	case "rails", "rake":
		if strings.HasPrefix(first(rest), "db:") {
			return risky("runs database migrations")
		}
	case "npx", "bunx":
		if f := first(nonFlags(rest)); f == "prisma" || f == "knex" || f == "sequelize" {
			return risky("runs database migrations")
		}
	case "kill", "killall", "pkill", "launchctl", "systemctl", "shutdown", "reboot", "crontab":
		return risky("changes running processes or the system")
	case "security", "op", "pass", "gpg", "ssh-add", "aws", "gcloud", "az":
		return risky("uses credentials or cloud accounts")
	case "ssh", "scp", "sftp":
		return risky("connects to another machine")
	}
	return Verdict{}
}

func gitVerdict(rest []string) Verdict {
	// Skip git's own options: -C dir, -c k=v, --git-dir=…
	for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
		if (rest[0] == "-C" || rest[0] == "-c") && len(rest) > 1 {
			rest = rest[1:]
		}
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return Verdict{}
	}
	sub, args := rest[0], rest[1:]
	switch sub {
	case "push":
		if hasFlag(args, "f", "force") || hasLong(args, "force-with-lease") || hasLong(args, "force-if-includes") || hasPlusRef(args) {
			return risky("force-push rewrites remote history")
		}
		if hasFlag(args, "d", "delete") || hasColonRef(args) {
			return risky("deletes a remote branch")
		}
		return risky("pushes to a remote")
	case "reset":
		if hasLong(args, "hard") || hasLong(args, "merge") || hasLong(args, "keep") {
			return risky("reset --hard discards work")
		}
	case "clean":
		if hasFlag(args, "f", "force") {
			return risky("clean -f deletes untracked files")
		}
	case "branch":
		if hasFlag(args, "D", "") || hasFlag(args, "d", "delete") || hasFlag(args, "M", "") {
			return risky("deletes a branch")
		}
	case "checkout":
		if hasFlag(args, "f", "force") || contains(args, "--") || contains(args, ".") {
			return risky("discards uncommitted changes")
		}
	case "restore":
		if !hasFlag(args, "S", "staged") || hasFlag(args, "W", "worktree") {
			return risky("discards uncommitted changes")
		}
	case "stash":
		if f := first(args); f == "drop" || f == "clear" {
			return risky("drops stashed work")
		}
	case "rebase", "filter-branch", "filter-repo", "replace", "update-ref":
		return risky("rewrites history")
	case "tag":
		if hasFlag(args, "d", "delete") || hasFlag(args, "f", "force") {
			return risky("deletes or moves a tag")
		}
	case "remote":
		if f := first(args); f == "remove" || f == "rm" || f == "set-url" {
			return risky("changes the remote")
		}
	case "config":
		if hasLong(args, "global") || hasLong(args, "system") {
			return risky("changes global git config")
		}
	}
	return Verdict{}
}

// ---- helpers ----

func first(a []string) string {
	if len(a) == 0 {
		return ""
	}
	return a[0]
}

func take(a []string, n int) []string {
	if len(a) < n {
		return a
	}
	return a[:n]
}

func contains(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}

func nonFlags(a []string) []string {
	var out []string
	for _, x := range a {
		if !strings.HasPrefix(x, "-") || x == "-" {
			out = append(out, x)
		}
	}
	return out
}

func lastNonFlag(a []string) string {
	nf := nonFlags(a)
	if len(nf) == 0 {
		return ""
	}
	return nf[len(nf)-1]
}

// hasFlag reports a short flag (also inside a cluster like -rf) or its long form.
func hasFlag(a []string, short, long string) bool {
	for _, x := range a {
		if x == "--" {
			return false
		}
		if long != "" && (x == "--"+long || strings.HasPrefix(x, "--"+long+"=")) {
			return true
		}
		if short != "" && len(x) > 1 && x[0] == '-' && x[1] != '-' && strings.Contains(x[1:], short) {
			return true
		}
	}
	return false
}

func hasLong(a []string, long string) bool { return hasFlag(a, "", long) }

func hasPlusRef(a []string) bool {
	for _, x := range nonFlags(a) {
		if strings.HasPrefix(x, "+") {
			return true
		}
	}
	return false
}

func hasColonRef(a []string) bool {
	for _, x := range nonFlags(a) {
		if strings.HasPrefix(x, ":") {
			return true
		}
	}
	return false
}

func isShell(w []word) bool {
	if len(w) == 0 {
		return false
	}
	switch filepath.Base(w[0].s) {
	case "sh", "bash", "zsh", "dash", "fish", "python", "python3", "node", "ruby", "perl", "sudo":
		return true
	}
	return false
}

func fetches(w []word) bool {
	if len(w) == 0 {
		return false
	}
	switch filepath.Base(w[0].s) {
	case "curl", "wget", "http", "xh", "fetch":
		return true
	}
	return false
}

// sends reports an HTTP client call that uploads or changes something.
func sends(name string, a []string) bool {
	for i, x := range a {
		switch {
		case x == "-X" || x == "--request":
			if i+1 < len(a) && !strings.EqualFold(a[i+1], "GET") && !strings.EqualFold(a[i+1], "HEAD") {
				return true
			}
		case strings.HasPrefix(x, "-X") && len(x) > 2:
			m := strings.ToUpper(x[2:])
			if m != "GET" && m != "HEAD" {
				return true
			}
		case x == "-d" || x == "-F" || x == "-T" || strings.HasPrefix(x, "--data") || x == "--form" || x == "--upload-file" || x == "--json" || x == "--post-data" || x == "--post-file":
			return true
		case (name == "http" || name == "xh") && (x == "POST" || x == "PUT" || x == "PATCH" || x == "DELETE"):
			return true
		}
	}
	return false
}

var secretNames = []string{".env", ".npmrc", ".pypirc", ".netrc", "id_rsa", "id_ed25519", "id_ecdsa", "credentials", "credentials.json", ".git-credentials", "secrets.yml", "secrets.yaml", "secrets.json"}

// isSecret matches keys, .env files and credential stores by file name.
func isSecret(p string) bool {
	if p == "" {
		return false
	}
	base := filepath.Base(p)
	if base == ".env.example" || base == ".env.sample" || base == ".env.template" {
		return false
	}
	for _, s := range secretNames {
		if base == s {
			return true
		}
	}
	if strings.HasPrefix(base, ".env.") {
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".keystore", ".jks"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return strings.Contains(p, "/.ssh/") || strings.Contains(p, "/.aws/") || strings.Contains(p, "/.gnupg/") || strings.HasPrefix(p, "~/.ssh")
}

var scratch = []string{"/tmp", "/private/tmp", "/var/folders", "/private/var/folders", "/dev/null", "/dev/stdout", "/dev/stderr"}

// writeTarget is risky when path lies outside cwd (scratch folders aside).
func writeTarget(p, cwd string) Verdict {
	if isSecret(p) {
		return risky("writes a secrets file")
	}
	if strings.HasPrefix(p, "&") { // 2>&1
		return Verdict{}
	}
	if !inside(p, cwd) {
		return risky("writes outside the project")
	}
	return Verdict{}
}

// inside reports whether p, relative to cwd, stays within cwd or a scratch folder.
// A path it cannot resolve ($VAR, ~user) is not inside.
func inside(p, cwd string) bool {
	if p == "" {
		return true
	}
	if strings.HasPrefix(p, "~") {
		home, err := os.UserHomeDir()
		if err != nil || !(p == "~" || strings.HasPrefix(p, "~/")) {
			return false
		}
		p = home + p[1:]
	}
	if strings.Contains(p, "$") {
		return false
	}
	if !filepath.IsAbs(p) {
		if cwd == "" {
			return false
		}
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)
	if tmp := os.Getenv("TMPDIR"); tmp != "" && within(p, filepath.Clean(tmp)) {
		return true
	}
	for _, s := range scratch {
		if within(p, s) {
			return true
		}
	}
	return cwd != "" && within(p, filepath.Clean(cwd))
}

func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

func isRedirect(s string) bool {
	switch strings.TrimLeft(s, "0123456789") {
	case ">", ">>", "&>", "<", "<<<":
		return true
	}
	return false
}
