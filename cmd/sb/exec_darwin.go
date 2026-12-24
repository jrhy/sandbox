//go:build darwin

package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type sandboxProfileOptions struct {
	AllowNetwork         bool
	AllowGPU             bool
	MinimalFS            bool
	NoUser               bool
	HTTPAllowHosts       []string
	LocalhostAllowPorts  []int
	LocalhostListenPorts []int
	LocalhostProxyPort   int
	// GPUCacheDir is discovered before sandboxing when AllowGPU is enabled.
	GPUCacheDir string
	// AllowRead and AllowWrite are paths opened up beyond the mode's defaults.
	// Write implies read. Paths are resolved against cwd at run time.
	AllowRead  []string
	AllowWrite []string
	// HomeDir, when set, is used as HOME inside the sandbox (read-write)
	// instead of a fresh temp dir, so caches under ~ survive between runs.
	HomeDir string
	// HomeClone seeds the throwaway home with copy-on-write clones of the
	// named files or directories (APFS clonefile where possible). The
	// clones live in the sandbox-private home and are deleted at exit, so
	// writes never reach the originals. Cannot be combined with HomeDir.
	HomeClone []string
	// TmpDir, when set, makes $TMPDIR and $TMP inside the sandbox point at
	// this caller-prescribed path and persist it across sb exec invocations.
	// The path is created (recursively) if missing and granted read/write
	// access; sb's own per-exec scratch stays in a private directory
	// outside it, so concurrent runs cannot see or tamper with each
	// other's internals. sb never removes the prescribed directory;
	// cleanup of it is the caller's job. The SB_EXEC_TMPDIR env var is a
	// fallback when the flag is absent; the flag wins.
	TmpDir string
	// EnvAllow names parent environment variables to pass through to the
	// child. Without it the child env is sanitized to OS defaults.
	EnvAllow []string
}

const localhostNoProxyValue = "localhost,127.0.0.1,::1"

const (
	anonymousUserName = "sandbox"
	anonymousShell    = "/bin/sh"
)

//go:embed anonidentity/libanonidentity.dylib
var anonymousIdentityLibrary []byte

// These are the identity-aware Apple command-line tools that need a per-run
// signed copy to load the libc interposer. Other dynamically linked user
// programs receive the interposer directly through DYLD_INSERT_LIBRARIES.
var anonymousIdentityTools = map[string]string{
	"bash":        "/bin/bash",
	"groups":      "/usr/bin/groups",
	"hostname":    "/bin/hostname",
	"id":          "/usr/bin/id",
	"logname":     "/usr/bin/logname",
	"python3":     "/usr/bin/python3",
	"scp":         "/usr/bin/scp",
	"sftp":        "/usr/bin/sftp",
	"ssh":         "/usr/bin/ssh",
	"ssh-add":     "/usr/bin/ssh-add",
	"ssh-agent":   "/usr/bin/ssh-agent",
	"ssh-keygen":  "/usr/bin/ssh-keygen",
	"ssh-keyscan": "/usr/bin/ssh-keyscan",
	"sh":          "/bin/sh",
	"whoami":      "/usr/bin/whoami",
	"zsh":         "/bin/zsh",
}

func init() {
	funcs["exec"] = subcommand{
		`[--minimal-fs] [--gpu] [--no-user] [--allow-read path]... [--allow-write path]... [--home dir] [--home-clone path]... [--env-allow name[,name...]]...
   [--network | [--http-allow host-glob[,host-glob...]] [--localhost-allow port[,port...]] [--localhost-listen-allow port[,port...]]]
     <command> [args...]
    --minimal-fs       restrict access to cwd plus temp dirs, with minimal system/runtime reads (tuned for Go)
    --network          allow all inbound and outbound network access, including connecting to and listening on localhost ports
    --gpu              allow Apple Silicon Metal GPU/IOSurface access and Metal shader caches
    --http-allow       allow HTTP(S) only through a localhost proxy, filtered by hostname glob;
                       loopback, link-local, and multicast targets are never dialed
    --localhost-allow  allow direct TCP connections only to selected localhost ports
    --localhost-listen-allow allow binding and accepting connections on selected localhost TCP ports
    --no-user          deny ALL access under /Users; no cwd access; PATH entries under /Users are removed
    --allow-read       allow reading an existing file or directory tree (repeatable)
    --allow-write      allow reading and writing an existing file or directory tree (repeatable)
    --home             use an existing directory as HOME (read-write) instead of a throwaway temp dir
    --home-clone      copy-on-write clone an existing file or directory into the throwaway home
                      a requested symlink becomes a relative link to its cloned target
                      (repeatable); writes to clones stay in the sandbox and vanish at exit
    --tmp-dir          use this caller-named path as $TMPDIR/$TMP inside the sandbox and keep it
                       across sb exec invocations; created if missing; sb never removes it
                       (sb's own scratch stays outside it); env fallback SB_EXEC_TMPDIR
    --env-allow        pass through named environment variables from the parent (comma-separated, repeatable);
                       all others are withheld; the child gets OS defaults for PATH, LANG, TERM

    Account lookups use a throwaway local identity named "sandbox" (display name
    "Sandbox", shell /bin/sh) whose home matches HOME. Host Open Directory
    lookups remain denied and fail closed if the local identity shim cannot load.
    Identity-aware Apple command-line tools run from per-invocation ad-hoc-signed
    copies so the libc shim can load; their code is unchanged. Login-session
    tools (who, w, users, last) fail closed. Raw numeric UID/GID
    and supplementary group values remain observable to code that invokes the
    kernel directly, as do hostname/sysctl data, console-user state,
    cwd, PATH, symlinks, and file ownership. Paths granted with --allow-read,
    --allow-write, --home, or --home-clone are visible as supplied.`,
		"Run a command under a macOS sandbox profile (mktemp and identity shims included)",
		func(a []string) int {
			opts, cmdArgs, err := parseSandboxExecArgs(a)
			if err != nil {
				die(fmt.Sprintf("parse: %v", err))
			}
			if len(cmdArgs) == 0 {
				return exitSubcommandUsage
			}
			baseDir, err := os.Getwd()
			if err != nil {
				die(fmt.Sprintf("cwd: %v", err))
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			exitCode, err := runSandboxExecWithOptionsContext(ctx, baseDir, cmdArgs, nil, opts, os.Stdin, os.Stdout, os.Stderr)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				if exitCode == 0 {
					return exitError
				}
			}
			return exitCode
		},
	}
}

func parseSandboxExecArgs(args []string) (sandboxProfileOptions, []string, error) {
	opts := sandboxProfileOptions{}
	remaining := args
	for len(remaining) > 0 {
		a := remaining[0]
		if a == "-h" || a == "--help" {
			return opts, nil, nil
		}
		if a == "--" {
			remaining = remaining[1:]
			break
		}
		if !strings.HasPrefix(a, "--") || a == "-" {
			break
		}
		if strings.HasPrefix(a, "--http-allow=") {
			patterns, err := parseHTTPAllowPatterns(strings.TrimPrefix(a, "--http-allow="))
			if err != nil {
				return sandboxProfileOptions{}, nil, err
			}
			opts.HTTPAllowHosts = append(opts.HTTPAllowHosts, patterns...)
			remaining = remaining[1:]
			continue
		}
		if strings.HasPrefix(a, "--localhost-allow=") {
			ports, err := parseLocalhostAllowPorts(strings.TrimPrefix(a, "--localhost-allow="))
			if err != nil {
				return sandboxProfileOptions{}, nil, err
			}
			opts.LocalhostAllowPorts = append(opts.LocalhostAllowPorts, ports...)
			remaining = remaining[1:]
			continue
		}
		if strings.HasPrefix(a, "--localhost-listen-allow=") {
			ports, err := parseLocalhostAllowPorts(strings.TrimPrefix(a, "--localhost-listen-allow="))
			if err != nil {
				return sandboxProfileOptions{}, nil, err
			}
			opts.LocalhostListenPorts = append(opts.LocalhostListenPorts, ports...)
			remaining = remaining[1:]
			continue
		}
		if v, ok := strings.CutPrefix(a, "--allow-read="); ok {
			if v == "" {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --allow-read")
			}
			opts.AllowRead = append(opts.AllowRead, v)
			remaining = remaining[1:]
			continue
		}
		if v, ok := strings.CutPrefix(a, "--home="); ok {
			if v == "" {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --home")
			}
			opts.HomeDir = v
			remaining = remaining[1:]
			continue
		}
		if v, ok := strings.CutPrefix(a, "--home-clone="); ok {
			if v == "" {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --home-clone")
			}
			opts.HomeClone = append(opts.HomeClone, v)
			remaining = remaining[1:]
			continue
		}
		if v, ok := strings.CutPrefix(a, "--allow-write="); ok {
			if v == "" {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --allow-write")
			}
			opts.AllowWrite = append(opts.AllowWrite, v)
			remaining = remaining[1:]
			continue
		}
		if v, ok := strings.CutPrefix(a, "--tmp-dir="); ok {
			if v == "" {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --tmp-dir")
			}
			opts.TmpDir = v
			remaining = remaining[1:]
			continue
		}
		if v, ok := strings.CutPrefix(a, "--env-allow="); ok {
			if v == "" {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --env-allow")
			}
			names, err := parseEnvAllowNames(v)
			if err != nil {
				return sandboxProfileOptions{}, nil, err
			}
			opts.EnvAllow = append(opts.EnvAllow, names...)
			remaining = remaining[1:]
			continue
		}
		switch a {
		case "--home":
			if len(remaining) < 2 || remaining[1] == "" {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --home")
			}
			opts.HomeDir = remaining[1]
			remaining = remaining[1:]
		case "--home-clone":
			if len(remaining) < 2 || remaining[1] == "" {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --home-clone")
			}
			opts.HomeClone = append(opts.HomeClone, remaining[1])
			remaining = remaining[1:]
		case "--tmp-dir":
			if len(remaining) < 2 || remaining[1] == "" {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --tmp-dir")
			}
			opts.TmpDir = remaining[1]
			remaining = remaining[1:]
		case "--allow-read", "--allow-write":
			if len(remaining) < 2 || remaining[1] == "" {
				return sandboxProfileOptions{}, nil, fmt.Errorf("missing value for %s", a)
			}
			if a == "--allow-read" {
				opts.AllowRead = append(opts.AllowRead, remaining[1])
			} else {
				opts.AllowWrite = append(opts.AllowWrite, remaining[1])
			}
			remaining = remaining[1:]
		case "--minimal-fs", "--runtime", "--allow-runtime":
			opts.MinimalFS = true
		case "--network":
			opts.AllowNetwork = true
		case "--gpu":
			opts.AllowGPU = true
		case "--no-user":
			opts.NoUser = true
		case "--http-allow":
			if len(remaining) < 2 {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --http-allow")
			}
			patterns, err := parseHTTPAllowPatterns(remaining[1])
			if err != nil {
				return sandboxProfileOptions{}, nil, err
			}
			opts.HTTPAllowHosts = append(opts.HTTPAllowHosts, patterns...)
			remaining = remaining[1:]
		case "--env-allow":
			if len(remaining) < 2 {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --env-allow")
			}
			names, err := parseEnvAllowNames(remaining[1])
			if err != nil {
				return sandboxProfileOptions{}, nil, err
			}
			opts.EnvAllow = append(opts.EnvAllow, names...)
			remaining = remaining[1:]
		case "--localhost-allow":
			if len(remaining) < 2 {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --localhost-allow")
			}
			ports, err := parseLocalhostAllowPorts(remaining[1])
			if err != nil {
				return sandboxProfileOptions{}, nil, err
			}
			opts.LocalhostAllowPorts = append(opts.LocalhostAllowPorts, ports...)
			remaining = remaining[1:]
		case "--localhost-listen-allow":
			if len(remaining) < 2 {
				return sandboxProfileOptions{}, nil, errors.New("missing value for --localhost-listen-allow")
			}
			ports, err := parseLocalhostAllowPorts(remaining[1])
			if err != nil {
				return sandboxProfileOptions{}, nil, err
			}
			opts.LocalhostListenPorts = append(opts.LocalhostListenPorts, ports...)
			remaining = remaining[1:]
		default:
			return sandboxProfileOptions{}, nil, fmt.Errorf("unknown option %q", a)
		}
		remaining = remaining[1:]
	}
	if opts.AllowNetwork && (len(opts.HTTPAllowHosts) > 0 || len(opts.LocalhostAllowPorts) > 0 || len(opts.LocalhostListenPorts) > 0) {
		return sandboxProfileOptions{}, nil, errors.New("--network cannot be combined with --http-allow, --localhost-allow, or --localhost-listen-allow")
	}
	if len(opts.HomeClone) > 0 && opts.HomeDir != "" {
		return sandboxProfileOptions{}, nil, errors.New("--home-clone cannot be combined with --home: clones seed a throwaway home")
	}
	return opts, remaining, nil
}

// prescribedTmpDir returns the caller-prescribed persistent tmp path: the
// --tmp-dir flag wins over the SB_EXEC_TMPDIR environment fallback.
func prescribedTmpDir(opts sandboxProfileOptions) string {
	if opts.TmpDir != "" {
		return opts.TmpDir
	}
	return os.Getenv("SB_EXEC_TMPDIR")
}

func runSandboxExec(baseDir string, args []string, envOverride map[string]string, stdin io.Reader, stdout io.Writer, stderr io.Writer) (int, error) {
	return runSandboxExecWithOptions(baseDir, args, envOverride, sandboxProfileOptions{}, stdin, stdout, stderr)
}

func runSandboxExecWithOptions(baseDir string, args []string, envOverride map[string]string, opts sandboxProfileOptions, stdin io.Reader, stdout io.Writer, stderr io.Writer) (int, error) {
	return runSandboxExecWithOptionsContext(context.Background(), baseDir, args, envOverride, opts, stdin, stdout, stderr)
}

func runSandboxExecWithOptionsContext(ctx context.Context, baseDir string, args []string, envOverride map[string]string, opts sandboxProfileOptions, stdin io.Reader, stdout io.Writer, stderr io.Writer) (int, error) {
	if len(args) == 0 {
		return exitSubcommandUsage, errors.New("missing command")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	baseDir = filepath.Clean(baseDir)
	baseDirReal := baseDir
	if real, err := filepath.EvalSymlinks(baseDir); err == nil {
		baseDirReal = real
	}

	userHome := os.Getenv("HOME")
	if userHome == "" || !strings.HasPrefix(userHome, "/Users/") {
		if u, err := user.Current(); err == nil && u.Username != "" {
			userHome = "/Users/" + u.Username
		}
	}

	tmpBase := os.Getenv("TMPDIR")
	if tmpBase == "" {
		tmpBase = "/tmp"
	}

	// Scratch holds per-exec sandbox internals (profile, throwaway home,
	// shims, anonymous identity) in a fresh private dir removed at exit.
	// With a caller-prescribed persistent tmp (flag or SB_EXEC_TMPDIR) the
	// child sees that path as $TMPDIR/$TMP instead, but the scratch stays
	// here: the prescribed dir is shared across invocations, so sb's
	// internals must not live in it.
	persistentTmp := prescribedTmpDir(opts)
	tmpDir, err := os.MkdirTemp(tmpBase, "sandbox-tmp.")
	if err != nil {
		return exitError, fmt.Errorf("tmpdir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	childTmp := tmpDir
	if persistentTmp != "" {
		abs, aerr := filepath.Abs(persistentTmp)
		if aerr != nil {
			return exitError, fmt.Errorf("--tmp-dir: %w", aerr)
		}
		if merr := os.MkdirAll(abs, 0700); merr != nil {
			return exitError, fmt.Errorf("--tmp-dir: cannot create %s: %w", abs, merr)
		}
		childTmp = abs
		opts.AllowWrite = append(opts.AllowWrite, abs)
	}

	profileFile, err := os.CreateTemp(tmpDir, "sandbox.profile.")
	if err != nil {
		return exitError, fmt.Errorf("profile: %w", err)
	}
	profilePath := profileFile.Name()
	defer os.Remove(profilePath)

	var homeDir string
	if opts.HomeDir != "" {
		if len(opts.HomeClone) > 0 {
			return exitError, errors.New("--home-clone cannot be combined with --home: clones seed a throwaway home")
		}
		resolved, err := resolveAllowPaths(baseDir, []string{opts.HomeDir})
		if err != nil {
			return exitError, fmt.Errorf("--home: %w", err)
		}
		if opts.NoUser && isUsersPath(resolved[0]) {
			return exitError, fmt.Errorf("--no-user cannot be combined with --home under /Users: %s", resolved[0])
		}
		homeDir = resolved[0]
		opts.AllowWrite = append(opts.AllowWrite, resolved...)
	} else {
		homeDir, err = os.MkdirTemp(tmpDir, "sandbox-home.")
		if err != nil {
			return exitError, fmt.Errorf("home: %w", err)
		}
		if len(opts.HomeClone) > 0 {
			if err := seedHomeClones(homeDir, tmpDir, userHome, baseDir, opts.HomeClone); err != nil {
				return exitError, fmt.Errorf("--home-clone: %w", err)
			}
		}
	}

	opts.AllowRead, err = resolveAllowPaths(baseDir, opts.AllowRead)
	if err != nil {
		return exitError, fmt.Errorf("--allow-read: %w", err)
	}
	opts.AllowWrite, err = resolveAllowPaths(baseDir, opts.AllowWrite)
	if err != nil {
		return exitError, fmt.Errorf("--allow-write: %w", err)
	}
	if opts.NoUser {
		for _, p := range append(append([]string{}, opts.AllowRead...), opts.AllowWrite...) {
			if isUsersPath(p) {
				return exitError, fmt.Errorf("--no-user cannot be combined with an allowed path under /Users: %s", p)
			}
		}
	}
	if opts.AllowGPU {
		opts.GPUCacheDir, err = metalCacheDir()
		if err != nil {
			return exitError, fmt.Errorf("--gpu: %w", err)
		}
	}

	baseEnv := execBaseEnv(opts.EnvAllow)
	pathEnv := baseEnv["PATH"]
	if envOverride != nil {
		if v, ok := envOverride["PATH"]; ok {
			pathEnv = v
		}
	}

	// Install an mktemp wrapper at the front of PATH. On macOS,
	// default /usr/bin/mktemp invocations prefer
	// confstr(_CS_DARWIN_USER_TEMP_DIR), which points into the host per-user
	// temp dir (/var/folders/...) — not writable under the sandbox profile. The
	// shim routes default invocations into the sandbox-private $TMPDIR.
	shimDir, err := writeMktempShim(tmpDir)
	if err != nil {
		return exitError, fmt.Errorf("mktemp shim: %w", err)
	}
	identityLibrary, err := writeAnonymousIdentityProvider(tmpDir)
	if err != nil {
		return exitError, fmt.Errorf("anonymous identity provider: %w", err)
	}
	if err := writeAnonymousIdentityShims(shimDir, tmpDir, identityLibrary); err != nil {
		return exitError, fmt.Errorf("anonymous identity shims: %w", err)
	}
	pathEnv = shimDir + ":" + pathEnv

	if len(opts.HTTPAllowHosts) > 0 {
		proxy, err := startHTTPAllowlistProxy(opts.HTTPAllowHosts)
		if err != nil {
			return exitError, fmt.Errorf("http proxy: %w", err)
		}
		defer proxy.Close()
		opts.LocalhostProxyPort = proxy.port
		noProxy := ""
		if len(opts.LocalhostAllowPorts) > 0 {
			noProxy = localhostNoProxyValue
		}
		envOverride = mergeProxyEnv(envOverride, proxy.url, noProxy)
	}

	profile, err := buildSandboxProfileWithOptions(baseDir, baseDirReal, userHome, tmpDir, pathEnv, opts)
	if err != nil {
		return exitError, err
	}

	if _, err := profileFile.WriteString(profile); err != nil {
		return exitError, fmt.Errorf("profile write: %w", err)
	}
	if err := profileFile.Close(); err != nil {
		return exitError, fmt.Errorf("profile close: %w", err)
	}

	// Probe existing absolute directories under the same profile before handing
	// PATH to the child. A denied directory can make execvp return EPERM
	// instead of continuing to later PATH entries. Preserve relative and missing
	// entries, whose meaning may change after the child starts.
	pathEnv, err = filterInaccessiblePath(ctx, profilePath, baseDir, pathEnv)
	if err != nil {
		return exitError, fmt.Errorf("PATH probe: %w", err)
	}

	cmdArgs := rewriteAnonymousIdentityCommand(args, shimDir)
	launchArgs := []string{"-f", profilePath, "/usr/bin/env", "DYLD_INSERT_LIBRARIES=" + identityLibrary}
	launchArgs = append(launchArgs, cmdArgs...)
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", launchArgs...)
	cmd.Dir = baseDir
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// The child env is sanitized: OS defaults plus --env-allow passthrough,
	// sandbox-managed paths, internal overrides, and finally the fixed identity
	// and PATH values. This keeps the anonymous identity from silently falling
	// back to caller-supplied values.
	cmd.Env = mergeEnv(nil, baseEnv, map[string]string{
		"HOME":   homeDir,
		"TMPDIR": childTmp,
		"TMP":    childTmp,
		"TEMP":   childTmp,
	}, envOverride, anonymousIdentityEnv(shimDir), map[string]string{"PATH": pathEnv})

	err = cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ProcessState.ExitCode(), nil
	}
	return exitError, err
}

func anonymousIdentityEnv(shimDir string) map[string]string {
	return map[string]string{
		"HOSTNAME":              anonymousUserName,
		"LOGNAME":               anonymousUserName,
		"SB_ANONYMOUS_SHIM_DIR": shimDir,
		"SHELL":                 anonymousShell,
		"USER":                  anonymousUserName,
	}
}

func writeAnonymousIdentityProvider(tmpDir string) (string, error) {
	identityDir := filepath.Join(tmpDir, "anon")
	if err := os.MkdirAll(filepath.Join(identityDir, "bin"), 0700); err != nil {
		return "", err
	}
	libraryPath := filepath.Join(identityDir, "libanonidentity.dylib")
	if err := os.WriteFile(libraryPath, anonymousIdentityLibrary, 0444); err != nil {
		return "", err
	}
	return libraryPath, nil
}

func writeAnonymousIdentityShims(shimDir, tmpDir, libraryPath string) error {
	binDir := filepath.Join(tmpDir, "anon", "bin")
	names := make([]string, 0, len(anonymousIdentityTools))
	for name := range anonymousIdentityTools {
		names = append(names, name)
	}
	sort.Strings(names)

	var cases strings.Builder
	for _, name := range names {
		fmt.Fprintf(&cases, "        %s) source=%s ;;\n", name, shellSingleQuote(anonymousIdentityTools[name]))
	}
	script := fmt.Sprintf(`#!/bin/sh
set -u
name=${0##*/}
case "$name" in
%s        *) exit 125 ;;
esac

bin_dir=%s
library=%s
target=$bin_dir/$name

if [ ! -x "$target" ]; then
    temporary=$target.$$
    /bin/cp "$source" "$temporary" || exit 125
    /bin/chmod u+w "$temporary" || { /bin/rm -f "$temporary"; exit 125; }
    /usr/bin/codesign --remove-signature "$temporary" >/dev/null 2>&1 || true
    /usr/bin/codesign -f -s - "$temporary" >/dev/null 2>&1 || { /bin/rm -f "$temporary"; exit 125; }
    /bin/mv -f "$temporary" "$target" || { /bin/rm -f "$temporary"; exit 125; }
fi

exec /usr/bin/env "DYLD_INSERT_LIBRARIES=$library" "$target" "$@"
`, cases.String(), shellSingleQuote(binDir), shellSingleQuote(libraryPath))

	shimPath := filepath.Join(shimDir, "_anonymous")
	if err := os.WriteFile(shimPath, []byte(script), 0755); err != nil {
		return err
	}
	if err := os.Chmod(shimPath, 0755); err != nil {
		return err
	}
	for _, name := range names {
		link := filepath.Join(shimDir, name)
		if err := os.Symlink("_anonymous", link); err != nil {
			return err
		}
	}
	return nil
}

func rewriteAnonymousIdentityCommand(args []string, shimDir string) []string {
	if len(args) == 0 || !strings.ContainsRune(args[0], filepath.Separator) {
		return args
	}
	requested := filepath.Clean(args[0])
	name := filepath.Base(requested)
	if expected, ok := anonymousIdentityTools[name]; !ok || requested != expected {
		return args
	}
	rewritten := append([]string(nil), args...)
	rewritten[0] = filepath.Join(shimDir, name)
	return rewritten
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// mktempShim redirects default invocations to the sandbox-private TMPDIR.
// macOS prefers confstr(_CS_DARWIN_USER_TEMP_DIR) unless -p is supplied;
// that host directory is not writable under the sandbox profile. Explicit
// directories and literal templates are passed through to /usr/bin/mktemp.
const mktempShim = `#!/bin/sh
# Inspect options without changing the original arguments. As in BSD getopt,
# p and t consume the rest of their option word, or the following argument.
# The first operand (including anything after --) is a literal template.
skip_next=0
end_options=0

for a in "$@"; do
    if [ "$skip_next" -eq 1 ]; then
        skip_next=0
        continue
    fi
    if [ "$end_options" -eq 1 ]; then
        exec /usr/bin/mktemp "$@"
    fi
    case "$a" in
        --) end_options=1 ;;
        --directory|--quiet|--dry-run) ;;
        --*) exec /usr/bin/mktemp "$@" ;;
        -?*)
            options=${a#-}
            while [ -n "$options" ]; do
                case "$options" in
                    [dqu]*) options=${options#?} ;;
                    p*) exec /usr/bin/mktemp "$@" ;;
                    t*)
                        if [ "$options" = t ]; then
                            skip_next=1
                        fi
                        break
                        ;;
                    *) exec /usr/bin/mktemp "$@" ;;
                esac
            done
            ;;
        *) exec /usr/bin/mktemp "$@" ;;
    esac
done

exec /usr/bin/mktemp -p "${TMPDIR:-/tmp}" "$@"
`

// writeMktempShim installs the mktemp shim under tmpDir and returns the
// shim directory, ready to be prepended to the sandboxed PATH.
func writeMktempShim(tmpDir string) (string, error) {
	shimDir := filepath.Join(tmpDir, "shims")
	if err := os.MkdirAll(shimDir, 0755); err != nil {
		return "", err
	}
	shimPath := filepath.Join(shimDir, "mktemp")
	if err := os.WriteFile(shimPath, []byte(mktempShim), 0755); err != nil {
		return "", err
	}
	if err := os.Chmod(shimPath, 0755); err != nil {
		return "", err
	}
	return shimDir, nil
}

func buildSandboxProfile(baseDir, baseDirReal, userHome, tmpDir, pathEnv string) (string, error) {
	return buildSandboxProfileWithOptions(baseDir, baseDirReal, userHome, tmpDir, pathEnv, sandboxProfileOptions{})
}

func buildSandboxProfileWithOptions(baseDir, baseDirReal, userHome, tmpDir, pathEnv string, opts sandboxProfileOptions) (string, error) {
	buf := &bytes.Buffer{}
	buf.WriteString("(version 1)\n")
	buf.WriteString("(deny default)\n\n")
	buf.WriteString("(allow process*)\n")
	buf.WriteString("(allow sysctl-read)\n")
	buf.WriteString("(allow mach-lookup)\n")
	// Prevent account lookups through libc and the Open Directory API.
	buf.WriteString(`(deny mach-lookup
    (global-name "com.apple.system.opendirectoryd.libinfo")
    (global-name "com.apple.system.DirectoryService.libinfo_v1")
    (global-name "com.apple.system.opendirectoryd.api"))

`)
	if opts.AllowGPU {
		// Apple's intelligenceplatformd and GPU task profiles allow these
		// clients. AGX opens the Apple Silicon GPU; IOSurface is also required
		// for Metal shared events. Verified with MLX import and GPU evaluation.
		buf.WriteString("(allow iokit-open\n" +
			"    (iokit-user-client-class \"AGXDeviceUserClient\")\n" +
			"    (iokit-user-client-class \"IOSurfaceRootUserClient\"))\n\n")
		if opts.GPUCacheDir != "" {
			// Metal's compiler helper writes here even with HOME/TMPDIR changed.
			// Its read-write extensions must be restricted to these same caches.
			for _, name := range []string{"com.apple.metal", "com.apple.metalfe", "com.apple.gpuarchiver"} {
				cachePath := quoteProfile(filepath.Join(opts.GPUCacheDir, name))
				fmt.Fprintf(buf, "(allow file-read* file-write* (subpath %s))\n", cachePath)
				fmt.Fprintf(buf, "(allow file-issue-extension (require-all (extension-class \"com.apple.app-sandbox.read-write\") (subpath %s)))\n", cachePath)
			}
		}
	}

	buf.WriteString(buildNetworkRules(opts))
	buf.WriteString("\n")

	buf.WriteString("(allow file-read* (subpath \"/System\") (subpath \"/usr\") (subpath \"/Library\") (subpath \"/System/Volumes/Data/Library\") (subpath \"/private\") (subpath \"/etc\") (subpath \"/dev\") (subpath \"/bin\") (subpath \"/sbin\"))\n")
	// Hide live login-session state (who, w, users read utmpx) and login
	// history (last's wtmp emulation reads the ASL store) so they fail closed.
	buf.WriteString("(deny file-read* (literal \"/private/var/run/utmpx\"))\n")
	buf.WriteString("(deny file-read* (subpath \"/private/var/log/asl\"))\n")
	buf.WriteString("(allow file-map-executable (subpath \"/System\") (subpath \"/usr\") (subpath \"/Library\") (subpath \"/System/Volumes/Data/Library\") (subpath \"/bin\") (subpath \"/sbin\"))\n")
	buf.WriteString("(allow file-read-metadata (subpath \"/System/Cryptexes/App\") (subpath \"/System/Cryptexes/OS\"))\n")
	buf.WriteString("(allow file-write* (literal \"/dev/null\") (literal \"/dev/tty\") (literal \"/dev/fd\"))\n")
	// Many programs probe "/" during startup; allowing literal "/" does not grant recursive access.
	buf.WriteString("(allow file-read-data (literal \"/\"))\n")
	buf.WriteString("(allow file-read-metadata (literal \"/\"))\n")
	buf.WriteString("(allow file-read-metadata (subpath \"/var\"))\n")
	buf.WriteString("(allow file-ioctl (subpath \"/dev\"))\n")
	// Scratch lives under the system temp dir, which the /private allow above
	// covers (/var resolves to /private/var), so other runs' scratch dirs
	// would be readable. A deny beats matching allows regardless of rule
	// order; seatbelt silently ignores regex rules it cannot parse, so the
	// regexes here stick to constructs verified against sandbox-exec.
	buf.WriteString(buildSiblingScratchDeny(tmpDir))

	if opts.NoUser {
		// --no-user: no cwd access, no /Users access. Only system paths,
		// package manager roots (discovered from PATH), and a temp dir.
		buf.WriteString(buildTmpDirRules(tmpDir))
		buf.WriteString(buildNoUserPathRules(pathEnv))
		buf.WriteString(buildNoUserDenyRules())
	} else {
		pathRules := buildPathRules(userHome, pathEnv)
		parentRules := buildParentRules(baseDir)
		allowedPaths := append(append([]string{}, opts.AllowRead...), opts.AllowWrite...)
		userDenyRules := buildUserDenyRules(baseDir, baseDirReal, userHome, pathEnv, allowedPaths)

		buf.WriteString(fmt.Sprintf("(allow file-read* (subpath %s))\n", quoteProfile(baseDir)))
		buf.WriteString(fmt.Sprintf("(allow file-read* (subpath %s))\n", quoteProfile(baseDirReal)))
		buf.WriteString(fmt.Sprintf("(allow file-write* (subpath %s))\n", quoteProfile(baseDir)))
		buf.WriteString(fmt.Sprintf("(allow file-write* (subpath %s))\n", quoteProfile(baseDirReal)))
		buf.WriteString(buildTmpDirRules(tmpDir))
		buf.WriteString(pathRules)
		buf.WriteString(parentRules)
		buf.WriteString(userDenyRules)
	}

	// These explicit paths are also excluded from the /Users deny rules above.
	buf.WriteString(buildAllowPathRules(opts.AllowRead, opts.AllowWrite))

	if opts.MinimalFS {
		// Extra compatibility allowances for programs that probe host runtime state.
		buf.WriteString("(allow file-read-data (literal \"/dev/autofs_nowait\"))\n")
		buf.WriteString("(allow file-read-data (literal \"/dev/dtracehelper\"))\n")
		buf.WriteString("(allow file-read-data (literal \"/Library/Preferences/Logging/com.apple.diagnosticd.filter.plist\"))\n")
		if userHome != "" && !opts.NoUser {
			buf.WriteString(fmt.Sprintf("(allow file-read-data (literal %s))\n", quoteProfile(filepath.Join(userHome, ".CFUserTextEncoding"))))
			if strings.HasPrefix(userHome, "/Users/") {
				rel := strings.TrimPrefix(userHome, "/Users/")
				buf.WriteString(fmt.Sprintf("(allow file-read-data (literal %s))\n", quoteProfile(filepath.Join("/System/Volumes/Data/Users", rel, ".CFUserTextEncoding"))))
			}
		}
		buf.WriteString("(allow ipc-posix-shm-read-data)\n")
	}

	return buf.String(), nil
}

// metalCacheDir uses Darwin's cache location, not ~/Library/Caches. Metal's
// compiler uses confstr(_CS_DARWIN_USER_CACHE_DIR), exposed by getconf.
func metalCacheDir() (string, error) {
	timeoutSeconds := 5
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSeconds)*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/bin/getconf", "DARWIN_USER_CACHE_DIR").Output()
	if err != nil {
		return "", fmt.Errorf("get Metal cache directory: %w", err)
	}
	dir := filepath.Clean(strings.TrimSpace(string(output)))
	if !filepath.IsAbs(dir) || dir == "/" {
		return "", fmt.Errorf("invalid Metal cache directory %q", dir)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("resolve Metal cache directory: %w", err)
	}
	return real, nil
}

// buildTmpDirRules grants read/write on the temp dir under both its given and
// symlink-resolved paths. The default macOS TMPDIR is under /var, a symlink to
// /private/var, and the sandbox matches the resolved path, so a rule on the
// /var form alone would deny every file opened through $TMPDIR.
func buildTmpDirRules(tmpDir string) string {
	paths := []string{tmpDir}
	if real, err := filepath.EvalSymlinks(tmpDir); err == nil && real != tmpDir {
		paths = append(paths, real)
	}
	var buf bytes.Buffer
	for _, p := range paths {
		buf.WriteString(fmt.Sprintf("(allow file-read* (subpath %s))\n", quoteProfile(p)))
		buf.WriteString(fmt.Sprintf("(allow file-write* (subpath %s))\n", quoteProfile(p)))
		// Identity-aware system tools are executed from per-run copies in this
		// directory. Keep executable mapping confined to the anonymous shim tree.
		buf.WriteString(fmt.Sprintf("(allow file-map-executable (subpath %s))\n", quoteProfile(filepath.Join(p, "anon"))))
	}
	return buf.String()
}

// buildSiblingScratchDeny hides other sb exec runs' scratch directories from
// this run's child. Scratch lives under the system temp dir, which the
// system-path allowlist already covers through /private (the canonical home
// of /var), so without this deny one run's child could read another run's
// throwaway home, profile, and identity shims. Each rule matches only
// sandbox-tmp.<n> scratch dirs under one of the two temp-dir spellings and
// excludes this run's own scratch under both spellings. The spellings are
// separate rules because seatbelt regexes silently fail to compile (and the
// rule is dropped) when they use constructs like optional groups.
func buildSiblingScratchDeny(scratch string) string {
	excludes := []string{scratch}
	if real, err := filepath.EvalSymlinks(scratch); err == nil && real != scratch {
		excludes = append(excludes, real)
	}
	var buf bytes.Buffer
	for _, prefix := range []string{"/private/var/folders", "/var/folders"} {
		buf.WriteString("(deny file-read*\n  (require-all\n")
		fmt.Fprintf(&buf, "    (regex #\"^%s/.*/sandbox-tmp\\.[0-9]+\")\n", prefix)
		for _, p := range excludes {
			fmt.Fprintf(&buf, "    (require-not (subpath %s))\n", quoteProfile(p))
		}
		buf.WriteString("  ))\n")
	}
	return buf.String()
}

// isForbiddenProxyIP reports whether ip is an address the sandboxed process
// must never reach through the HTTP allowlist proxy, regardless of the
// allowlist: loopback, unspecified (a loopback alias on most stacks),
// link-local unicast (incl. the cloud metadata service at 169.254.169.254),
// and multicast (not a valid TCP target).
//
// RFC1918/ULA and CGNAT destinations are allowed when their hostname matches
// the allowlist, including routed private networks and Tailscale. This also
// permits host services listening on the host's LAN address.
func isForbiddenProxyIP(ip net.IP) bool {
	return ip.IsLoopback() ||
		ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsMulticast()
}

// forbiddenProxyAddrError reports a dial target whose resolved address is
// forbidden. It maps to 403 Forbidden rather than 502 Bad Gateway.
type forbiddenProxyAddrError struct {
	addr string
}

func (e *forbiddenProxyAddrError) Error() string {
	return fmt.Sprintf("forbidden address %s", e.addr)
}

// buildProxyDialer returns a dialer whose Control validates the
// resolved address before connect(2) runs, so every candidate address
// (including Happy Eyeballs alternates) is checked with no TOCTOU gap.
func buildProxyDialer() *net.Dialer {
	return &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("proxy dial: invalid address %q", address)
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("proxy dial: address %q is not an IP", host)
			}
			if isForbiddenProxyIP(ip) {
				return &forbiddenProxyAddrError{addr: ip.String()}
			}
			return nil
		},
	}
}

// filterInaccessiblePath tests directory traversal inside the actual profile.
// The host check distinguishes denied existing directories from missing ones.
func filterInaccessiblePath(ctx context.Context, profilePath, baseDir, pathEnv string) (string, error) {
	entries := strings.Split(pathEnv, ":")
	var candidates []string
	var indexes []int
	for i, p := range entries {
		if !filepath.IsAbs(p) {
			continue
		}
		info, err := os.Stat(p)
		if err == nil && info.IsDir() {
			candidates = append(candidates, p)
			indexes = append(indexes, i)
		}
	}
	if len(candidates) == 0 {
		return pathEnv, nil
	}
	args := []string{"-f", profilePath, "/bin/sh", "-c", `for p do if test -d "$p"; then printf 1; else printf 0; fi; done`, "sb-path-probe"}
	args = append(args, candidates...)
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", args...)
	cmd.Dir = baseDir
	result, err := cmd.Output()
	if err != nil {
		return "", err
	}
	if len(result) != len(candidates) {
		return "", errors.New("unexpected probe output")
	}
	remove := make(map[int]bool)
	for j, ch := range result {
		if ch == '0' {
			remove[indexes[j]] = true
		} else if ch != '1' {
			return "", errors.New("invalid probe output")
		}
	}
	var kept []string
	for i, p := range entries {
		if !remove[i] {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, ":"), nil
}

// buildNoUserPathRules discovers package manager roots from PATH entries
// (e.g., /opt/homebrew/bin → /opt/homebrew) and grants read-only access.
// Entries under /Users are skipped entirely. Entries already covered by
// system paths (/usr, /bin, /sbin, /Library, /System) are skipped.
func buildNoUserPathRules(pathEnv string) string {
	roots := map[string]bool{}
	for _, p := range strings.Split(pathEnv, ":") {
		p = filepath.Clean(p)
		if p == "" || p == "." {
			continue
		}
		// Skip /Users paths — the whole point of --no-user.
		if strings.HasPrefix(p, "/Users/") || strings.HasPrefix(p, "/System/Volumes/Data/Users/") {
			continue
		}
		// Skip paths already covered by broad system allows.
		if isSystemPath(p) {
			continue
		}
		root := packageManagerRoot(p)
		if root != "" {
			roots[root] = true
		}
	}
	var buf bytes.Buffer
	for root := range roots {
		// Parent directory metadata needed for path resolution
		// (e.g., /opt must be traversable to reach /opt/homebrew).
		parent := filepath.Dir(root)
		if parent != "/" {
			buf.WriteString(fmt.Sprintf("(allow file-read-metadata (literal %s))\n", quoteProfile(parent)))
		}
		buf.WriteString(fmt.Sprintf("(allow file-read* (subpath %s))\n", quoteProfile(root)))
		buf.WriteString(fmt.Sprintf("(allow file-map-executable (subpath %s))\n", quoteProfile(root)))
	}
	return buf.String()
}

func isSystemPath(p string) bool {
	for _, dir := range []string{"/usr", "/bin", "/sbin", "/Library", "/System", "/etc", "/private", "/dev"} {
		if p == dir || strings.HasPrefix(p, dir+"/") {
			return true
		}
	}
	return false
}

// packageManagerRoot returns the top-level root for known package managers,
// or the path itself for unknown non-system paths.
func packageManagerRoot(path string) string {
	switch {
	case strings.HasPrefix(path, "/opt/homebrew"):
		return "/opt/homebrew"
	case strings.HasPrefix(path, "/nix/"):
		return "/nix"
	default:
		return path
	}
}

// buildNoUserDenyRules produces hard deny rules for all user data paths.
// Placed at the end of the profile to override broader allows (e.g., /System
// covers /System/Volumes/Data/Users via APFS firmlink).
func buildNoUserDenyRules() string {
	return "(deny file-read* (subpath \"/Users\"))\n" +
		"(deny file-write* (subpath \"/Users\"))\n" +
		"(deny file-map-executable (subpath \"/Users\"))\n" +
		"(deny file-read* (subpath \"/System/Volumes/Data/Users\"))\n" +
		"(deny file-write* (subpath \"/System/Volumes/Data/Users\"))\n" +
		"(deny file-map-executable (subpath \"/System/Volumes/Data/Users\"))\n"
}

func buildPathRules(userHome, pathEnv string) string {
	if userHome == "" {
		return ""
	}
	var buf bytes.Buffer
	seen := map[string]bool{}
	for _, p := range strings.Split(pathEnv, ":") {
		p = filepath.Clean(p)
		if p == "." || p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if p == userHome {
			continue
		}
		buf.WriteString(fmt.Sprintf("(allow file-read* (subpath %s))\n", quoteProfile(p)))
		buf.WriteString(fmt.Sprintf("(allow file-map-executable (subpath %s))\n", quoteProfile(p)))
	}
	return buf.String()
}

func buildParentRules(baseDir string) string {
	var buf bytes.Buffer
	parent := filepath.Clean(baseDir)
	for parent != "/" {
		parent = filepath.Dir(parent)
		if parent == "/" {
			break
		}
		buf.WriteString(fmt.Sprintf("(allow file-read-metadata (literal %s))\n", quoteProfile(parent)))
		buf.WriteString(fmt.Sprintf("(deny file-read-data (literal %s))\n", quoteProfile(parent)))
	}
	return buf.String()
}

func buildUserDenyRules(baseDir, baseDirReal, userHome, pathEnv string, allowedPaths []string) string {
	var exceptions []string
	seen := map[string]bool{}
	addPath := func(p string) {
		p = filepath.Clean(p)
		if strings.HasPrefix(p, "/System/Volumes/Data/Users") {
			p = strings.TrimPrefix(p, "/System/Volumes/Data")
		}
		if (p != "/Users" && !strings.HasPrefix(p, "/Users/")) || seen[p] {
			return
		}
		seen[p] = true
		for _, alias := range []string{p, "/System/Volumes/Data" + p} {
			exceptions = append(exceptions, fmt.Sprintf("(subpath %s)", quoteProfile(alias)))
		}
	}
	implicitPaths := append([]string{baseDir, baseDirReal}, strings.Split(pathEnv, ":")...)
	for _, p := range implicitPaths {
		p = filepath.Clean(p)
		if p != userHome && strings.HasPrefix(p, "/Users/") {
			addPath(p)
		}
	}
	for _, p := range allowedPaths {
		addPath(p)
	}

	// sandbox-exec rejects string literals of 1024 bytes or more. Express
	// exceptions as path filters instead of one regex containing all of PATH.
	filter := `(require-any (subpath "/Users") (subpath "/System/Volumes/Data/Users"))`
	if len(exceptions) > 0 {
		filter = "(require-all " + filter + " (require-not (require-any " + strings.Join(exceptions, " ") + ")))"
	}
	return "(allow file-read-metadata (subpath \"/Users\"))\n" +
		"(allow file-read-metadata (subpath \"/System/Volumes/Data/Users\"))\n" +
		fmt.Sprintf("(deny file-read-data %s)\n(deny file-map-executable %s)\n", filter, filter)
}

// resolveAllowPaths makes each path absolute relative to baseDir and returns
// both the cleaned and the symlink-resolved forms, since the sandbox matches
// on the path the kernel sees. Paths must exist so a typo fails loudly
// instead of silently granting nothing.
func resolveAllowPaths(baseDir string, paths []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range paths {
		if rest, ok := strings.CutPrefix(p, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			p = filepath.Join(home, rest)
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(baseDir, p)
		}
		p = filepath.Clean(p)
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			return nil, err
		}
		add(p)
		add(real)
	}
	return out, nil
}

func isUsersPath(p string) bool {
	return p == "/Users" || strings.HasPrefix(p, "/Users/") ||
		p == "/System/Volumes/Data/Users" || strings.HasPrefix(p, "/System/Volumes/Data/Users/")
}

// seedHomeClones copies each spec into the throwaway home before the sandbox
// starts, so the clones exist inside homeDir — which the profile allows
// read-write and which is deleted at exit. Sources are APFS clonefile'd onto
// the same volume and copied normally across volumes; either way the child's
// writes to a clone never reach the original.
func seedHomeClones(homeDir, tmpDir, userHome, baseDir string, specs []string) error {
	// Clone sources are symlink-resolved, so home comparisons must resolve too.
	if real, err := filepath.EvalSymlinks(userHome); err == nil {
		userHome = real
	}
	type cloneSpec struct {
		spec                string
		src                 string
		dst                 string
		link                string
		requested, pointsTo string
		covered             bool
		mergeHome           bool
	}
	clones := make([]cloneSpec, 0, len(specs))
	for _, spec := range specs {
		resolved, err := resolveAllowPaths(baseDir, []string{spec})
		if err != nil {
			return err
		}
		src := resolved[len(resolved)-1]
		if src == "/" || trimDataVolumeAlias(src) == "/" {
			return fmt.Errorf("cannot clone the filesystem root: %s", spec)
		}
		if pathWithin(src, tmpDir) {
			return fmt.Errorf("source is inside the sandbox tmp dir: %s", spec)
		}
		dst, mergeHome := cloneDest(src, homeDir, userHome)
		if pathWithin(dst, src) {
			return fmt.Errorf("destination would land inside the source: %s", spec)
		}
		cl := cloneSpec{spec: spec, src: src, dst: dst, mergeHome: mergeHome}
		info, err := os.Lstat(resolved[0])
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Resolve parent aliases (such as /var), keeping the link's own name.
			parent, err := filepath.EvalSymlinks(filepath.Dir(resolved[0]))
			if err != nil {
				return err
			}
			link := filepath.Join(parent, filepath.Base(resolved[0]))
			cl.link, _ = cloneDest(link, homeDir, userHome)
			cl.requested = resolved[0]
			cl.pointsTo, err = os.Readlink(link)
			if err != nil {
				return err
			}
			if !filepath.IsAbs(cl.pointsTo) {
				cl.pointsTo = filepath.Join(parent, cl.pointsTo)
			}
		}
		// A recursive home merge must precede copies that could plant
		// destination symlinks anywhere in its tree.
		if mergeHome {
			clones = append([]cloneSpec{cl}, clones...)
		} else {
			clones = append(clones, cl)
		}
	}
	// A requested link can reuse a target provided by another copy.
	// Keep ordinary overlapping copies invalid regardless of argument order.
	for i := range clones {
		inner := &clones[i]
		for j := range clones {
			outer := &clones[j]
			if i == j || !pathWithin(inner.src, outer.src) {
				continue
			}
			if inner.link == "" {
				if inner.src == outer.src && outer.link != "" {
					continue
				}
				return fmt.Errorf("overlapping sources: %s and %s", inner.spec, outer.spec)
			}
			suffix, err := filepath.Rel(outer.src, inner.src)
			if err != nil {
				return err
			}
			if filepath.Join(outer.dst, suffix) != inner.dst {
				return fmt.Errorf("inconsistent clone destinations: %s and %s", inner.spec, outer.spec)
			}
			// For identical targets let the first link (or an explicit
			// non-link source) supply the copy.
			if inner.src != outer.src || outer.link == "" || j < i {
				inner.covered = true
			}
		}
	}
	for _, cl := range clones {
		if cl.covered {
			continue
		}
		if err := prepareCloneDestination(homeDir, cl.dst); err != nil {
			return fmt.Errorf("%s: %w", cl.spec, err)
		}
		src := cl.src
		if !cl.mergeHome {
			if fi, err := os.Stat(cl.dst); err == nil && fi.IsDir() {
				// cp -R would nest src inside an existing dst directory;
				// replace it so the destination always mirrors the source.
				if err := os.RemoveAll(cl.dst); err != nil {
					return fmt.Errorf("%s: %w", cl.spec, err)
				}
			}
		}
		args := []string{"-a"}
		if sameDevice(src, homeDir) {
			args = append(args, "-c")
		}
		if cl.mergeHome {
			src = src + "/."
		}
		args = append(args, src, cl.dst)
		if out, err := exec.Command("/bin/cp", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: cp: %s", cl.spec, strings.TrimSpace(string(out)))
		}
	}
	// Create links last so no subsequent copy can traverse or replace them.
	for _, cl := range clones {
		if cl.link == "" {
			continue
		}
		if err := prepareCloneDestination(homeDir, cl.link); err != nil {
			return fmt.Errorf("%s: %w", cl.spec, err)
		}
		// Preserve a path through another requested link (e.g. current/bin/codex)
		// only when the remaining path leads directly to the cloned target.
		dst := cl.dst
		for _, other := range clones {
			if other.link == "" || other.link == cl.link {
				continue
			}
			suffix, err := filepath.Rel(other.requested, filepath.Clean(cl.pointsTo))
			if err == nil && filepath.IsLocal(suffix) && filepath.Join(other.src, suffix) == cl.src {
				dst = filepath.Join(other.link, suffix)
				break
			}
		}
		target, err := filepath.Rel(filepath.Dir(cl.link), dst)
		if err != nil {
			return err
		}
		if err := os.Symlink(target, cl.link); err != nil {
			return fmt.Errorf("%s: %w", cl.spec, err)
		}
	}
	return nil
}

func prepareCloneDestination(homeDir, dst string) error {
	// Earlier clones may have populated any component, including the leaf.
	rel, err := filepath.Rel(homeDir, dst)
	if err != nil {
		return err
	}
	path := homeDir
	for _, component := range strings.Split(rel, string(filepath.Separator)) {
		path = filepath.Join(path, component)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink in clone destination: %s", path)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	return nil
}

// dataVolumePrefix is the APFS firmlink prefix under which the data volume
// exposes the same paths (e.g. /Users/x) as the synthetic root.
const dataVolumePrefix = "/System/Volumes/Data"

// trimDataVolumeAlias strips the /System/Volumes/Data firmlink prefix so
// two spellings of the same path (/Users/x and /System/Volumes/Data/Users/x)
// compare equal. Home directories are visible under both spellings, so
// home-vs-source matching must normalize both sides or clone destinations
// fall into the wrong layout. The result is always a clean absolute path;
// input without the prefix, or with a non-boundary match such as
// /System/Volumes/DataExtra, is returned unchanged.
func trimDataVolumeAlias(p string) string {
	if p == dataVolumePrefix {
		return "/"
	}
	if rel, ok := strings.CutPrefix(p, dataVolumePrefix+string(filepath.Separator)); ok {
		return string(filepath.Separator) + rel
	}
	return p
}

// cloneDest maps a clone source onto a destination inside the throwaway home.
// A source under the real home keeps its home-relative path; the home itself
// merges into the destination; anything else mirrors from the filesystem root.
// Both sides are normalized with trimDataVolumeAlias so /Users and
// /System/Volumes/Data/Users spellings match; root-mirror destinations still
// use the real, untrimmed src path.
func cloneDest(src, homeDir, userHome string) (dst string, mergeHome bool) {
	trimmedSrc := trimDataVolumeAlias(src)
	trimmedHome := trimDataVolumeAlias(userHome)
	if trimmedSrc == trimmedHome {
		return homeDir, true
	}
	if rel, ok := strings.CutPrefix(trimmedSrc, trimmedHome+string(filepath.Separator)); ok {
		return filepath.Join(homeDir, rel), false
	}
	return filepath.Join(homeDir, strings.TrimPrefix(src, "/")), false
}

// pathWithin reports whether p equals or lives under dir. Both sides are
// cleaned and symlink-resolved before comparing, so /var vs /private/var
// spellings of the same directory don't slip past the check.
func pathWithin(p, dir string) bool {
	cleanP := filepath.Clean(p)
	cleanDir := filepath.Clean(dir)
	if real, err := filepath.EvalSymlinks(cleanP); err == nil {
		cleanP = real
	}
	if real, err := filepath.EvalSymlinks(cleanDir); err == nil {
		cleanDir = real
	}
	if cleanP == cleanDir {
		return true
	}
	_, ok := strings.CutPrefix(cleanP, cleanDir+string(filepath.Separator))
	return ok
}

func sameDevice(a, b string) bool {
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	if err != nil {
		return false
	}
	da, ok := sa.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	db, ok := sb.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return da.Dev == db.Dev
}

func buildAllowPathRules(readPaths, writePaths []string) string {
	var buf bytes.Buffer
	ancestors := map[string]bool{}
	for _, p := range append(append([]string{}, readPaths...), writePaths...) {
		buf.WriteString(fmt.Sprintf("(allow file-read* (subpath %s))\n", quoteProfile(p)))
		buf.WriteString(fmt.Sprintf("(allow file-map-executable (subpath %s))\n", quoteProfile(p)))
		for parent := filepath.Dir(p); parent != "/" && !ancestors[parent]; parent = filepath.Dir(parent) {
			ancestors[parent] = true
			buf.WriteString(fmt.Sprintf("(allow file-read-metadata (literal %s))\n", quoteProfile(parent)))
		}
	}
	for _, p := range writePaths {
		buf.WriteString(fmt.Sprintf("(allow file-write* (subpath %s))\n", quoteProfile(p)))
	}
	return buf.String()
}

func quoteProfile(p string) string {
	return "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(p) + "\""
}

func buildNetworkRules(opts sandboxProfileOptions) string {
	if opts.AllowNetwork {
		return "(allow network*)\n"
	}

	var buf bytes.Buffer
	if opts.LocalhostProxyPort > 0 {
		buf.WriteString(localhostTCPAllowRule(opts.LocalhostProxyPort))
	}
	for _, port := range opts.LocalhostAllowPorts {
		buf.WriteString(localhostTCPAllowRule(port))
	}
	for _, port := range opts.LocalhostListenPorts {
		address := net.JoinHostPort("localhost", strconv.Itoa(port))
		fmt.Fprintf(&buf, "(allow network-bind (local ip %s))\n", quoteProfile(address))
		fmt.Fprintf(&buf, "(allow network-inbound (local ip %s))\n", quoteProfile(address))
	}
	return buf.String()
}

func localhostTCPAllowRule(port int) string {
	return fmt.Sprintf("(allow network-outbound (remote tcp %s))\n", quoteProfile(net.JoinHostPort("localhost", strconv.Itoa(port))))
}

func mergeEnv(base []string, add ...map[string]string) []string {
	out := map[string]string{}
	for _, kv := range base {
		parts := strings.SplitN(kv, "=", 2)
		if len(parts) == 2 {
			out[parts[0]] = parts[1]
		}
	}
	for _, m := range add {
		for k, v := range m {
			out[k] = v
		}
	}
	res := make([]string, 0, len(out))
	for k, v := range out {
		res = append(res, k+"="+v)
	}
	return res
}

// sanitizedExecEnvDefaults are the OS-default values the sandboxed child
// receives for PATH, LANG, and TERM. Every other parent environment variable
// is withheld unless named by --env-allow.
func sanitizedExecEnvDefaults() map[string]string {
	return map[string]string{
		"PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
		"LANG": "en_US.UTF-8",
		"TERM": "xterm-256color",
	}
}

// execBaseEnv builds the sanitized base environment for the sandboxed child:
// OS defaults plus the values of parent variables named by --env-allow.
func execBaseEnv(envAllow []string) map[string]string {
	base := sanitizedExecEnvDefaults()
	for _, name := range envAllow {
		if v, ok := os.LookupEnv(name); ok {
			base[name] = v
		}
	}
	return base
}

func parseEnvAllowNames(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	names := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if !isValidEnvName(name) {
			return nil, fmt.Errorf("invalid --env-allow name %q", part)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, errors.New("missing environment variable name for --env-allow")
	}
	return names, nil
}

func isValidEnvName(name string) bool {
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || (i > 0 && '0' <= c && c <= '9') {
			continue
		}
		return false
	}
	return true
}

type sandboxHTTPProxy struct {
	server *http.Server
	port   int
	url    string
}

type allowlistHTTPProxy struct {
	patterns  []string
	transport http.RoundTripper
	dialer    *net.Dialer
}

func parseHTTPAllowPatterns(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	patterns := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		pattern := strings.ToLower(strings.TrimSpace(part))
		if pattern == "" {
			continue
		}
		if _, err := path.Match(pattern, "example.com"); err != nil {
			return nil, fmt.Errorf("invalid --http-allow pattern %q: %w", part, err)
		}
		if seen[pattern] {
			continue
		}
		seen[pattern] = true
		patterns = append(patterns, pattern)
	}
	if len(patterns) == 0 {
		return nil, errors.New("missing hostname glob for --http-allow")
	}
	return patterns, nil
}

func parseLocalhostAllowPorts(raw string) ([]int, error) {
	parts := strings.Split(raw, ",")
	ports := make([]int, 0, len(parts))
	seen := map[int]bool{}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		port, err := strconv.Atoi(part)
		if err != nil {
			return nil, fmt.Errorf("invalid --localhost-allow port %q: %w", part, err)
		}
		if port < 1 || port > 65535 {
			return nil, fmt.Errorf("invalid --localhost-allow port %q: must be between 1 and 65535", part)
		}
		if seen[port] {
			continue
		}
		seen[port] = true
		ports = append(ports, port)
	}
	if len(ports) == 0 {
		return nil, errors.New("missing port for --localhost-allow")
	}
	return ports, nil
}

func startHTTPAllowlistProxy(patterns []string) (*sandboxHTTPProxy, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		_ = listener.Close()
		return nil, fmt.Errorf("unexpected listener address %T", listener.Addr())
	}
	dialer := buildProxyDialer()
	handler := &allowlistHTTPProxy{
		patterns: patterns,
		transport: &http.Transport{
			Proxy:       nil,
			DialContext: dialer.DialContext,
		},
		dialer: dialer,
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		err := server.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = listener.Close()
		}
	}()
	return &sandboxHTTPProxy{
		server: server,
		port:   addr.Port,
		url:    "http://127.0.0.1:" + strconv.Itoa(addr.Port),
	}, nil
}

func (p *sandboxHTTPProxy) Close() error {
	if p == nil || p.server == nil {
		return nil
	}
	return p.server.Close()
}

func mergeProxyEnv(base map[string]string, proxyURL, noProxy string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	out["HTTP_PROXY"] = proxyURL
	out["HTTPS_PROXY"] = proxyURL
	out["http_proxy"] = proxyURL
	out["https_proxy"] = proxyURL
	out["NO_PROXY"] = noProxy
	out["no_proxy"] = noProxy
	return out
}

func (p *allowlistHTTPProxy) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodConnect {
		p.handleConnect(w, req)
		return
	}
	targetHost := req.URL.Hostname()
	if targetHost == "" {
		targetHost = hostFromAddress(req.Host)
	}
	if !p.hostAllowed(targetHost) {
		http.Error(w, "blocked by --http-allow", http.StatusForbidden)
		return
	}

	upstream := req.Clone(req.Context())
	upstream.RequestURI = ""
	if upstream.URL.Scheme == "" {
		upstream.URL.Scheme = "http"
	}
	if upstream.URL.Host == "" {
		upstream.URL.Host = req.Host
	}
	stripHopByHopHeaders(upstream.Header)

	resp, err := p.transport.RoundTrip(upstream)
	if err != nil {
		var forbidden *forbiddenProxyAddrError
		if errors.As(err, &forbidden) {
			http.Error(w, "blocked by --http-allow: "+err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, "proxy upstream error: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	stripHopByHopHeaders(resp.Header)
	copyHeader(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *allowlistHTTPProxy) handleConnect(w http.ResponseWriter, req *http.Request) {
	targetAddr := req.Host
	if _, _, err := net.SplitHostPort(targetAddr); err != nil {
		targetAddr = net.JoinHostPort(targetAddr, "443")
	}
	if !p.hostAllowed(hostFromAddress(targetAddr)) {
		http.Error(w, "blocked by --http-allow", http.StatusForbidden)
		return
	}

	upstream, err := p.dialer.DialContext(req.Context(), "tcp", targetAddr)
	if err != nil {
		var forbidden *forbiddenProxyAddrError
		if errors.As(err, &forbidden) {
			http.Error(w, "blocked by --http-allow: "+err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, "proxy upstream error: "+err.Error(), http.StatusBadGateway)
		return
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "proxy does not support hijacking", http.StatusInternalServerError)
		return
	}
	clientConn, clientBuf, err := hijacker.Hijack()
	if err != nil {
		_ = upstream.Close()
		http.Error(w, "proxy hijack failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if _, err := clientBuf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = clientConn.Close()
		_ = upstream.Close()
		return
	}
	if err := clientBuf.Flush(); err != nil {
		_ = clientConn.Close()
		_ = upstream.Close()
		return
	}

	go proxyCopy(upstream, io.MultiReader(clientBuf.Reader, clientConn), clientConn)
	go proxyCopy(clientConn, upstream, upstream)
}

func proxyCopy(dst io.WriteCloser, src io.Reader, closeConn io.Closer) {
	_, _ = io.Copy(dst, src)
	_ = dst.Close()
	_ = closeConn.Close()
}

func (p *allowlistHTTPProxy) hostAllowed(host string) bool {
	host = normalizeProxyHost(host)
	if host == "" {
		return false
	}
	for _, pattern := range p.patterns {
		matched, err := path.Match(pattern, host)
		if err == nil && matched {
			return true
		}
	}
	return false
}

func normalizeProxyHost(host string) string {
	host = strings.TrimSpace(strings.ToLower(host))
	host = strings.TrimSuffix(host, ".")
	return host
}

func hostFromAddress(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err == nil {
		return normalizeProxyHost(host)
	}
	return normalizeProxyHost(addr)
}

func stripHopByHopHeaders(h http.Header) {
	for _, key := range []string{
		"Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Proxy-Connection",
		"Te",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
	} {
		h.Del(key)
	}
}

func copyHeader(dst, src http.Header) {
	for key, values := range src {
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}
