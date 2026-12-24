//go:build darwin

package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExecLong_AnonymousIdentity(t *testing.T) {
	requireLongTest(t)
	hostAccount := filepath.Base(userHomeForTests(t))
	for _, tc := range []struct {
		name string
		opts sandboxProfileOptions
	}{
		{name: "default"},
		{name: "minimal-fs", opts: sandboxProfileOptions{MinimalFS: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseDir := userTempDir(t)
			var out bytes.Buffer
			script := `
set -e
[ "$USER" = sandbox ]
[ "$LOGNAME" = sandbox ]
[ "$SHELL" = /bin/sh ]
uid=$(id -u)
[ "$uid" = "$2" ]
[ "$(id -un)" = sandbox ]
[ "$(id -un sandbox)" = sandbox ]
[ "$(id -un "$uid")" = sandbox ]
[ "$(id -F)" = Sandbox ]
[ "$(id -Gn)" = sandbox ]
[ "$(whoami)" = sandbox ]
[ "$(hostname)" = sandbox ]
[ "$(logname)" = sandbox ]
[ "$(sh -c '/usr/bin/id -un')" = sandbox ]
if id -un "$1" >/dev/null 2>&1; then exit 20; fi
[ -z "$(/usr/bin/dscacheutil -q user -a uid "$uid")" ]
if /usr/bin/dscl . -read "/Users/$1" RealName >/dev/null 2>&1; then exit 21; fi
`
			code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", script, "sh", hostAccount, strconv.Itoa(os.Getuid())}, nil, tc.opts, bytes.NewReader(nil), &out, &out)
			if err != nil || code != 0 {
				t.Fatalf("anonymous identity checks failed (exit %d, err %v)", code, err)
			}

			var directOut bytes.Buffer
			code, err = runSandboxExecWithOptions(baseDir, []string{"/usr/bin/id", "-un"}, nil, tc.opts, bytes.NewReader(nil), &directOut, &directOut)
			if err != nil || code != 0 || strings.TrimSpace(directOut.String()) != anonymousUserName {
				t.Fatalf("direct /usr/bin/id failed (exit %d, err %v)", code, err)
			}
		})
	}
}

func TestExecLong_LoginSessionTools(t *testing.T) {
	requireLongTest(t)
	// who, w, and users read /private/var/run/utmpx and last reads the ASL
	// store; all four should fail closed rather than show other sessions.
	code, _, err := runSandboxExecTest(t.TempDir(), []string{"/bin/sh", "-c", `
		[ -z "$(/usr/bin/who)" ] || exit 1
		[ -z "$(/usr/bin/users)" ] || exit 2
		# w still prints its two header lines but must show zero users.
		wout=$(/usr/bin/w) || exit 3
		[ "$(printf '%s\n' "$wout" | grep -c '')" -eq 2 ] || exit 4
		printf '%s\n' "$wout" | head -n 1 | grep -q "0 users" || exit 5
		printf '%s\n' "$wout" | tail -n +3 | grep -q . && exit 6
		# last prints only its "wtmp begins" footer with current time.
		hist=$(/usr/bin/last | grep -v "^$")
		[ "$(printf '%s\n' "$hist" | grep -c '')" -eq 1 ] || exit 7
		printf '%s\n' "$hist" | grep -q "wtmp begins" || exit 8
	`, "sh"}, nil)
	if err != nil || code != 0 {
		t.Fatalf("sandbox login-session checks failed (exit %d, err %v)", code, err)
	}
}

func TestExecLong_AnonymousSSHConfig(t *testing.T) {
	requireLongTest(t)
	hostAccount := filepath.Base(userHomeForTests(t))
	for _, tc := range []struct {
		name string
		opts sandboxProfileOptions
	}{
		{name: "default"},
		{name: "minimal-fs", opts: sandboxProfileOptions{MinimalFS: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseDir := userTempDir(t)
			var stdout, stderr bytes.Buffer
			code, err := runSandboxExecWithOptions(baseDir, []string{"/usr/bin/ssh", "-G", "-F", "/dev/null", "-l", "sandbox", "localhost"}, nil, tc.opts, bytes.NewReader(nil), &stdout, &stderr)
			output := stdout.String() + stderr.String()
			if err != nil || code != 0 {
				t.Fatalf("ssh -G failed (exit %d, err %v)", code, err)
			}
			if !regexp.MustCompile(`(?m)^user sandbox$`).MatchString(output) {
				t.Fatal("ssh -G did not select the anonymous user")
			}
			if strings.Contains(output, hostAccount) || strings.Contains(output, "/Users/") {
				t.Fatal("ssh -G exposed the host account or home")
			}

			var homeOut bytes.Buffer
			script := `
set -e
home=$HOME
config=$(ssh -G -F /dev/null -l sandbox localhost)
printf '%s\n' "$config" | grep -F "user sandbox" >/dev/null
printf '%s\n' "$config" | grep -F "userknownhostsfile $home/.ssh/known_hosts $home/.ssh/known_hosts2" >/dev/null
printf '%s\n' "$config" | grep -F "identityfile ~/.ssh/id_ed25519" >/dev/null
`
			code, err = runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", script}, nil, tc.opts, bytes.NewReader(nil), &homeOut, &homeOut)
			if err != nil || code != 0 {
				t.Fatalf("ssh expanded-path checks failed (exit %d, err %v)", code, err)
			}
		})
	}
}

func TestExecLong_AnonymousPythonLookups(t *testing.T) {
	requireLongTest(t)
	if err := exec.Command("/usr/bin/python3", "-c", "pass").Run(); err != nil {
		t.Skipf("/usr/bin/python3 unavailable: %v", err)
	}
	hostAccount := filepath.Base(userHomeForTests(t))
	script := `
import os, pwd, sys
uid = os.getuid()
assert pwd.getpwuid(uid).pw_name == "sandbox"
assert pwd.getpwnam("sandbox").pw_uid == uid
try:
    pwd.getpwnam(sys.argv[1])
except KeyError:
    pass
else:
    raise AssertionError("host account resolved")
assert [entry.pw_name for entry in pwd.getpwall()] == ["sandbox"]
`
	for _, tc := range []struct {
		name string
		opts sandboxProfileOptions
	}{
		{name: "default"},
		{name: "minimal-fs", opts: sandboxProfileOptions{MinimalFS: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			code, err := runSandboxExecWithOptions(userTempDir(t), []string{"/usr/bin/python3", "-c", script, hostAccount}, nil, tc.opts, bytes.NewReader(nil), &out, &out)
			if err != nil || code != 0 {
				t.Fatalf("python identity lookup checks failed (exit %d, err %v)", code, err)
			}
		})
	}
}

func TestExecLong_AnonymousSSHKeygen(t *testing.T) {
	requireLongTest(t)
	for _, tc := range []struct {
		name string
		opts sandboxProfileOptions
	}{
		{name: "default"},
		{name: "minimal-fs", opts: sandboxProfileOptions{MinimalFS: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseDir := t.TempDir()
			keyPath := filepath.Join(baseDir, "test-key")
			var out bytes.Buffer
			code, err := runSandboxExecWithOptions(baseDir, []string{"/usr/bin/ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", keyPath}, nil, tc.opts, bytes.NewReader(nil), &out, &out)
			if err != nil || code != 0 {
				t.Fatalf("ssh-keygen failed (exit %d, err %v)", code, err)
			}
			publicKey, err := os.ReadFile(keyPath + ".pub")
			if err != nil {
				t.Fatal(err)
			}
			fields := strings.Fields(string(publicKey))
			if len(fields) < 3 || fields[0] != "ssh-ed25519" {
				t.Fatal("unexpected public key format")
			}
			comment := fields[len(fields)-1]
			if comment != "sandbox@sandbox" {
				t.Fatal("default public key comment exposed host identity")
			}
		})
	}
}

func TestExecLong_AnonymousIdentityFailsClosedWithoutShim(t *testing.T) {
	requireLongTest(t)
	baseDir := userTempDir(t)
	profile := buildProfileForTest(t, baseDir, nil)
	code, output, err := runSandboxExecWithProfile(baseDir, profile, []string{"/usr/bin/ssh", "-G", "-F", "/dev/null", "-l", "sandbox", "localhost"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if code == 0 {
		t.Fatal("ssh succeeded without the identity shim")
	}
	if strings.Contains(output, userHomeForTests(t)) || strings.Contains(output, "/Users/") {
		t.Fatal("failed lookup exposed host identity")
	}

	script := `
set -e
uid=$(/usr/bin/id -u)
if /usr/bin/id -un "$1" >/dev/null 2>&1; then exit 1; fi
if /usr/bin/id -un "$uid" >/dev/null 2>&1; then exit 2; fi
[ -z "$(/usr/bin/dscacheutil -q user -a uid "$uid")" ]
`
	code, output, err = runSandboxExecWithProfile(baseDir, profile, []string{"/bin/sh", "-c", script, "sh", filepath.Base(userHomeForTests(t))}, nil)
	if err != nil || code != 0 {
		t.Fatalf("account queries were not fail-closed without the shim (exit %d, err %v)", code, err)
	}
	if strings.Contains(output, userHomeForTests(t)) || strings.Contains(output, "/Users/") {
		t.Fatal("failed account query exposed host identity")
	}
}

func TestExecLong_AnonymousIdentityConcurrent(t *testing.T) {
	requireLongTest(t)
	const runs = 4
	type result struct {
		code int
		out  string
		err  error
	}
	results := make(chan result, runs)
	baseDirs := make([]string, runs)
	for i := range baseDirs {
		baseDirs[i] = userTempDir(t)
	}
	for i := 0; i < runs; i++ {
		go func(i int) {
			var stdout, stderr bytes.Buffer
			opts := sandboxProfileOptions{MinimalFS: i%2 == 1}
			code, err := runSandboxExecWithOptions(baseDirs[i], []string{"/bin/sh", "-c", `[ "$(id -un)" = sandbox ] && printf %s "$HOME"`}, nil, opts, bytes.NewReader(nil), &stdout, &stderr)
			results <- result{code: code, out: stdout.String(), err: err}
		}(i)
	}
	homes := map[string]bool{}
	for i := 0; i < runs; i++ {
		got := <-results
		if got.err != nil || got.code != 0 || !filepath.IsAbs(got.out) {
			t.Fatalf("concurrent run %d failed: code=%d err=%v out=%q", i, got.code, got.err, got.out)
		}
		if homes[got.out] {
			t.Fatalf("concurrent runs shared temporary home %q", got.out)
		}
		homes[got.out] = true
	}
}

func TestExecLong_AnonymousIdentityCleansUpOnCancel(t *testing.T) {
	requireLongTest(t)
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	baseDir := userTempDir(t)

	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		var out bytes.Buffer
		code, err := runSandboxExecWithOptionsContext(ctx, baseDir, []string{"/bin/sleep", "30"}, nil, sandboxProfileOptions{MinimalFS: true}, bytes.NewReader(nil), &out, &out)
		done <- result{code: code, err: err}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := os.ReadDir(tempRoot)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "sandbox-tmp.") {
				cancel()
				goto cancelled
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("sandbox did not create a temporary directory")
		}
		time.Sleep(10 * time.Millisecond)
	}

cancelled:
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled sandbox did not exit")
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		entries, err := os.ReadDir(tempRoot)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("temporary files remain after cancellation: %v", entries)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Long tests execute commands under sandbox-exec and are skipped by `go test -short`.
func TestExecLong_GPU(t *testing.T) {
	requireLongTest(t)
	if runtime.GOARCH != "arm64" {
		t.Skip("GPU allowances target Apple Silicon")
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang not available for Metal probe")
	}
	baseDir := userTempDir(t)
	sourcePath := filepath.Join(baseDir, "metal.m")
	binaryPath := filepath.Join(baseDir, "metal")
	// A device-only probe misses the IOSurface allowance needed for shared
	// events. Compile a fresh shader as well, so the test covers the compiler
	// helper's cache access without depending on MLX or model downloads.
	source := `#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#include <unistd.h>
int main(void) {
    @autoreleasepool {
        id<MTLDevice> device = MTLCreateSystemDefaultDevice();
        if (!device) return 77;
        id<MTLSharedEvent> event = [device newSharedEvent];
        id<MTLCommandQueue> queue = [device newCommandQueue];
        if (!event || !queue) return 2;
        // A unique name prevents an earlier run's shader cache masking denials.
        NSString *name = [NSString stringWithFormat:@"sb_gpu_%d", getpid()];
        NSString *shader = [NSString stringWithFormat:
            @"#include <metal_stdlib>\nusing namespace metal;\n"
             "kernel void %@(device uint *v [[buffer(0)]], uint i [[thread_position_in_grid]]) { v[i] = 42; }", name];
        NSError *error = nil;
        id<MTLLibrary> library = [device newLibraryWithSource:shader options:nil error:&error];
        if (!library) { fprintf(stderr, "%s\n", error.description.UTF8String); return 7; }
        id<MTLFunction> function = [library newFunctionWithName:name];
        if (!function) return 8;
        id<MTLComputePipelineState> pipeline = [device newComputePipelineStateWithFunction:function error:&error];
        if (!pipeline) { fprintf(stderr, "%s\n", error.description.UTF8String); return 9; }
        id<MTLBuffer> buffer = [device newBufferWithLength:16 options:MTLResourceStorageModeShared];
        if (!buffer) return 3;
        id<MTLCommandBuffer> command = [queue commandBuffer];
        id<MTLComputeCommandEncoder> compute = [command computeCommandEncoder];
        if (!command || !compute) return 4;
        [compute setComputePipelineState:pipeline];
        [compute setBuffer:buffer offset:0 atIndex:0];
        [compute dispatchThreads:MTLSizeMake(4, 1, 1) threadsPerThreadgroup:MTLSizeMake(4, 1, 1)];
        [compute endEncoding];
        [command commit];
        [command waitUntilCompleted];
        if (command.error) return 5;
        unsigned int *data = buffer.contents;
        for (int i = 0; i < 4; i++) if (data[i] != 42) return 6;
        puts("GPU compute succeeded");
    }
    return 0;
}
`
	if err := os.WriteFile(sourcePath, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	compileTimeoutSeconds := 60
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(compileTimeoutSeconds)*time.Second)
	defer cancel()
	compile := exec.CommandContext(ctx, clang, "-fobjc-arc", "-framework", "Foundation", "-framework", "Metal", sourcePath, "-o", binaryPath)
	if out, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("compile Metal probe: %v\n%s", err, out)
	}
	probeTimeoutSeconds := 15
	probeCtx, probeCancel := context.WithTimeout(context.Background(), time.Duration(probeTimeoutSeconds)*time.Second)
	defer probeCancel()
	if out, err := exec.CommandContext(probeCtx, binaryPath).CombinedOutput(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 77 {
			t.Skip("no Metal GPU in this session")
		}
		t.Fatalf("unsandboxed Metal probe: %v\n%s", err, out)
	}
	for _, allowGPU := range []bool{false, true} {
		t.Run(fmt.Sprintf("gpu=%t", allowGPU), func(t *testing.T) {
			var output bytes.Buffer
			code, err := runSandboxExecWithOptions(baseDir, []string{binaryPath}, nil,
				sandboxProfileOptions{AllowGPU: allowGPU}, bytes.NewReader(nil), &output, &output)
			if err != nil {
				t.Fatalf("sandbox probe: %v", err)
			}
			if allowGPU && (code != 0 || !strings.Contains(output.String(), "GPU compute succeeded")) {
				t.Fatalf("GPU-enabled probe failed: code=%d output=%s", code, output.String())
			}
			if !allowGPU && code == 0 {
				t.Fatal("GPU access unexpectedly allowed by default")
			}
		})
	}
}

func TestExecLong_PythonExample(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	copyFile(t, filepath.Join(repoRoot(t), "sandbox-exec-fun", "example.py"), filepath.Join(baseDir, "example.py"))

	python := findPython(t)
	code, out, err := runSandboxExecTest(baseDir, []string{
		python,
		"-S",
		filepath.Join(baseDir, "example.py"),
	}, map[string]string{
		"PYTHONDONTWRITEBYTECODE": "1",
		"PYTHONNOUSERSITE":        "1",
	})
	if err != nil || code != 0 {
		t.Fatalf("python example failed: code=%d err=%v out=%s", code, err, out)
	}
	if !strings.Contains(out, "expected failure") {
		t.Fatalf("python example output unexpected: %s", out)
	}
}

func TestExecLong_LsBlocked(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	code, _, err := runSandboxExecTest(baseDir, []string{"/bin/ls", ".."}, nil)
	if err != nil {
		t.Fatalf("ls failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("ls .. unexpectedly succeeded")
	}
}

func TestExecLong_ReadUsersBlocked(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	code, _, err := runSandboxExecTest(baseDir, []string{"/bin/cat", filepath.Join(userHomeForTests(t), ".CFUserTextEncoding")}, nil)
	if err != nil {
		t.Fatalf("cat failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("read from /Users unexpectedly succeeded")
	}
}

func TestExecLong_ReadCurrentDir(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	content := "hello"
	testFile := filepath.Join(baseDir, "note.txt")
	if err := os.WriteFile(testFile, []byte(content), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	code, out, err := runSandboxExecTest(baseDir, []string{"/bin/cat", testFile}, nil)
	if err != nil || code != 0 {
		t.Fatalf("cat failed: code=%d err=%v out=%s", code, err, out)
	}
	if strings.TrimSpace(out) != content {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestExecLong_WriteViaSymlinkedCwd(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	linkRoot := userTempDir(t)
	linkPath := filepath.Join(linkRoot, "cwd-link")
	if err := os.Symlink(baseDir, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	target := filepath.Join(linkPath, "note.txt")
	code, _, err := runSandboxExecTest(linkPath, []string{"/bin/sh", "-c", "echo ok > note.txt"}, nil)
	if err != nil || code != 0 {
		t.Fatalf("write via symlink failed: code=%d err=%v", code, err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("expected file not created: %v", err)
	}
}

func TestExecLong_PolicySensitivitySymlinkWriteDenied(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	linkRoot := userTempDir(t)
	linkPath := filepath.Join(linkRoot, "cwd-link")
	if err := os.Symlink(baseDir, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	profile := buildProfileForTest(t, linkPath, nil)
	profile = removeWriteRule(profile, filepath.Clean(baseDir))
	code, _, err := runSandboxExecWithProfile(linkPath, profile, []string{"/bin/sh", "-c", "echo ok > note.txt"}, nil)
	if err != nil {
		t.Fatalf("write failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("expected symlink write to fail without baseDirReal write allow")
	}
}

func TestExecLong_NetworkBlocked(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	cmd := "python3 -c \"import socket; socket.create_connection(('127.0.0.1', 80), timeout=1)\""
	code, _, err := runSandboxExecTest(baseDir, []string{"/bin/sh", "-c", cmd}, nil)
	if err != nil {
		t.Fatalf("network test failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("network unexpectedly succeeded")
	}
}

func TestExecLong_PathAllowlistUnderUsers(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	pathRoot := userTempDir(t)
	binDir := filepath.Join(pathRoot, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	prog := filepath.Join(binDir, "hello-path")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\necho hello from PATH\n"), 0755); err != nil {
		t.Fatalf("write: %v", err)
	}
	code, out, err := runSandboxExecTest(baseDir, []string{"hello-path"}, map[string]string{
		"PATH": fmt.Sprintf("%s:/usr/bin:/bin", binDir),
	})
	if err != nil || code != 0 {
		t.Fatalf("PATH allowlist failed: code=%d err=%v out=%s", code, err, out)
	}
	if strings.TrimSpace(out) != "hello from PATH" {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestExecLong_NonPathUsersBlocked(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	secretRoot := userTempDir(t)
	secretFile := filepath.Join(secretRoot, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("secret"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	code, _, err := runSandboxExecTest(baseDir, []string{"/bin/cat", secretFile}, nil)
	if err != nil {
		t.Fatalf("cat failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("non-PATH /Users read unexpectedly succeeded")
	}
}

func TestExecLong_GitOutsideBlocked(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	repoDir := userTempDir(t)
	if err := os.MkdirAll(repoDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := runGit(repoDir, "init"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hi"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := runGit(repoDir, "add", "README.md"); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if err := runGit(repoDir, "-c", "user.name=sandbox", "-c", "user.email=sandbox@example.invalid", "commit", "-m", "init"); err != nil {
		t.Fatalf("git commit: %v", err)
	}
	code, _, err := runSandboxExecTest(baseDir, []string{"/usr/bin/git", "-C", repoDir, "status", "-sb"}, nil)
	if err != nil {
		t.Fatalf("git status: %v", err)
	}
	if code == 0 {
		t.Fatalf("git outside unexpectedly succeeded")
	}
}

func TestExecLong_PolicySensitivityLsParent(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	parentDir := filepath.Dir(baseDir)
	profile := buildProfileForTest(t, baseDir, nil)
	profile = removeParentDenyRules(profile)
	profile = removeUsersDenyRules(profile)
	profile = addAllowReadSubpath(profile, parentDir)
	code, _, err := runSandboxExecWithProfile(baseDir, profile, []string{"/bin/ls", ".."}, nil)
	if err != nil || code != 0 {
		t.Fatalf("expected ls .. to succeed with parent denies removed: code=%d err=%v", code, err)
	}
}

func TestExecLong_PolicySensitivityUsersRead(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	secretRoot := userTempDir(t)
	secretFile := filepath.Join(secretRoot, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("secret"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	profile := buildProfileForTest(t, baseDir, nil)
	profile = removeUsersDenyRules(profile)
	profile = addAllowReadSubpath(profile, secretRoot)
	code, _, err := runSandboxExecWithProfile(baseDir, profile, []string{"/bin/cat", secretFile}, nil)
	if err != nil || code != 0 {
		t.Fatalf("expected /Users read to succeed without deny rules: code=%d err=%v", code, err)
	}
}

func TestExecLong_PolicySensitivityNetwork(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	profile := buildProfileForTest(t, baseDir, nil)
	profile = addAllowNetwork(profile)
	cmd := "python3 -c \"import socket; s=socket.socket(); print('ok')\""
	code, out, err := runSandboxExecWithProfile(baseDir, profile, []string{"/bin/sh", "-c", cmd}, nil)
	if err != nil || code != 0 {
		t.Fatalf("expected network socket creation to succeed with allow rule: code=%d err=%v out=%s", code, err, out)
	}
	if !strings.Contains(out, "ok") {
		t.Fatalf("unexpected output: %s", out)
	}
}

func TestExecLong_HTTPAllowSetsProxyEnv(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{"/usr/bin/env"},
		map[string]string{
			"HTTP_PROXY": "http://old:1",
			"NO_PROXY":   "localhost",
		},
		sandboxProfileOptions{HTTPAllowHosts: []string{"allowed.test"}},
		bytes.NewReader(nil),
		&stdout, &stderr,
	)
	out := stdout.String() + stderr.String()
	if err != nil || code != 0 {
		t.Fatalf("--http-allow env test failed: code=%d err=%v out=%s", code, err, out)
	}
	env := parseExecEnvOutput(out)
	wantProxy := env["HTTP_PROXY"]
	if wantProxy == "" || !strings.HasPrefix(wantProxy, "http://127.0.0.1:") {
		t.Fatalf("unexpected HTTP_PROXY: %q", wantProxy)
	}
	for _, key := range []string{"HTTPS_PROXY", "http_proxy", "https_proxy"} {
		if env[key] != wantProxy {
			t.Fatalf("%s=%q want %q", key, env[key], wantProxy)
		}
	}
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		if env[key] != "" {
			t.Fatalf("%s=%q want empty", key, env[key])
		}
	}
}

func TestExecLong_EnvSanitizedByDefault(t *testing.T) {
	requireLongTest(t)
	t.Setenv("SB_PARENT_SECRET", "hunter2")
	t.Setenv("LANG", "tr_TR.UTF-8")
	t.Setenv("PATH", "/opt/sb-parent-marker:/usr/bin:/bin")
	baseDir := userTempDir(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{"/usr/bin/env"},
		nil,
		sandboxProfileOptions{},
		bytes.NewReader(nil),
		&stdout, &stderr,
	)
	out := stdout.String() + stderr.String()
	if err != nil || code != 0 {
		t.Fatalf("env sanitization test failed: code=%d err=%v out=%s", code, err, out)
	}
	env := parseExecEnvOutput(out)
	if _, ok := env["SB_PARENT_SECRET"]; ok {
		t.Fatalf("SB_PARENT_SECRET leaked into sandbox: %q", env["SB_PARENT_SECRET"])
	}
	if env["LANG"] != "en_US.UTF-8" {
		t.Fatalf("LANG=%q want en_US.UTF-8", env["LANG"])
	}
	if strings.Contains(env["PATH"], "/opt/sb-parent-marker") {
		t.Fatalf("parent PATH leaked into sandbox: %q", env["PATH"])
	}
	if env["HOME"] == "" || env["TMPDIR"] == "" {
		t.Fatalf("sandbox-managed vars missing: HOME=%q TMPDIR=%q", env["HOME"], env["TMPDIR"])
	}
}

func TestExecLong_EnvAllowPassesNamedVars(t *testing.T) {
	requireLongTest(t)
	t.Setenv("SB_PARENT_SECRET", "hunter2")
	baseDir := userTempDir(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{"/usr/bin/env"},
		nil,
		sandboxProfileOptions{EnvAllow: []string{"SB_PARENT_SECRET"}},
		bytes.NewReader(nil),
		&stdout, &stderr,
	)
	out := stdout.String() + stderr.String()
	if err != nil || code != 0 {
		t.Fatalf("--env-allow test failed: code=%d err=%v out=%s", code, err, out)
	}
	env := parseExecEnvOutput(out)
	if env["SB_PARENT_SECRET"] != "hunter2" {
		t.Fatalf("SB_PARENT_SECRET=%q want hunter2", env["SB_PARENT_SECRET"])
	}
}

func TestExecLong_HTTPAllowWithLocalhostAllowSetsNoProxyEnv(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{"/usr/bin/env"},
		nil,
		sandboxProfileOptions{
			HTTPAllowHosts:      []string{"allowed.test"},
			LocalhostAllowPorts: []int{5432},
		},
		bytes.NewReader(nil),
		&stdout, &stderr,
	)
	out := stdout.String() + stderr.String()
	if err != nil || code != 0 {
		t.Fatalf("--http-allow + --localhost-allow env test failed: code=%d err=%v out=%s", code, err, out)
	}
	env := parseExecEnvOutput(out)
	wantProxy := env["HTTP_PROXY"]
	if wantProxy == "" || !strings.HasPrefix(wantProxy, "http://127.0.0.1:") {
		t.Fatalf("unexpected HTTP_PROXY: %q", wantProxy)
	}
	wantNoProxy := "localhost,127.0.0.1,::1"
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		if env[key] != wantNoProxy {
			t.Fatalf("%s=%q want %q", key, env[key], wantNoProxy)
		}
	}
}

func TestExecLong_LocalhostAllowAllowsSelectedPortAndBlocksAnother(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)

	allowedListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen allowed tcp4: %v", err)
	}
	defer allowedListener.Close()
	allowedPort := allowedListener.Addr().(*net.TCPAddr).Port

	blockedListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen blocked tcp4: %v", err)
	}
	defer blockedListener.Close()
	blockedPort := blockedListener.Addr().(*net.TCPAddr).Port

	opts := sandboxProfileOptions{LocalhostAllowPorts: []int{allowedPort}}

	for _, tc := range []struct {
		name string
		args []string
		port int
		want int
	}{
		{
			name: "localhost ipv4 host allowed port",
			args: []string{"/usr/bin/nc", "-4", "-G", "2", "-z", "localhost", fmt.Sprintf("%d", allowedPort)},
			port: allowedPort,
			want: 0,
		},
		{
			name: "ipv4 literal allowed port",
			args: []string{"/usr/bin/nc", "-G", "2", "-z", "127.0.0.1", fmt.Sprintf("%d", allowedPort)},
			port: allowedPort,
			want: 0,
		},
		{
			name: "ipv4 literal blocked port",
			args: []string{"/usr/bin/nc", "-G", "2", "-z", "127.0.0.1", fmt.Sprintf("%d", blockedPort)},
			port: blockedPort,
			want: 1,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code, err := runSandboxExecWithOptions(
				baseDir,
				tc.args,
				nil,
				opts,
				bytes.NewReader(nil),
				&stdout,
				&stderr,
			)
			out := stdout.String() + stderr.String()
			if err != nil {
				t.Fatalf("run failed: %v", err)
			}
			if code != tc.want {
				t.Fatalf("port=%d code=%d want=%d out=%s", tc.port, code, tc.want, out)
			}
		})
	}

	ipv6Listener, err := net.Listen("tcp6", "[::1]:0")
	if err == nil {
		defer ipv6Listener.Close()
		ipv6Port := ipv6Listener.Addr().(*net.TCPAddr).Port
		var stdout, stderr bytes.Buffer
		code, err := runSandboxExecWithOptions(
			baseDir,
			[]string{"/usr/bin/nc", "-6", "-G", "2", "-z", "::1", fmt.Sprintf("%d", ipv6Port)},
			nil,
			sandboxProfileOptions{LocalhostAllowPorts: []int{ipv6Port}},
			bytes.NewReader(nil),
			&stdout,
			&stderr,
		)
		out := stdout.String() + stderr.String()
		if err != nil {
			t.Fatalf("ipv6 run failed: %v", err)
		}
		if code != 0 {
			t.Fatalf("ipv6 localhost allow failed: code=%d out=%s", code, out)
		}
	}
}

func TestExecLong_HTTPAllowWithLocalhostAllowBypassesProxyForLocalhost(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	server := httptest.NewServer(httpTestHandler("allowed direct localhost"))
	defer server.Close()

	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse server port: %v", err)
	}

	python := findPython(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{
			python,
			"-S",
			"-c",
			`import sys, urllib.request
with urllib.request.urlopen(sys.argv[1], timeout=5) as resp:
    sys.stdout.write(resp.read().decode())`,
			server.URL,
		},
		map[string]string{"PYTHONDONTWRITEBYTECODE": "1"},
		sandboxProfileOptions{
			HTTPAllowHosts:      []string{"example.invalid"},
			LocalhostAllowPorts: []int{port},
		},
		bytes.NewReader(nil),
		&stdout,
		&stderr,
	)
	out := stdout.String() + stderr.String()
	if err != nil || code != 0 {
		t.Fatalf("--http-allow + --localhost-allow localhost fetch failed: code=%d err=%v out=%s", code, err, out)
	}
	if !strings.Contains(stdout.String(), "allowed direct localhost") {
		t.Fatalf("unexpected output: %q", stdout.String())
	}
}

// subnetTestServer uses only this machine. Some hosts cannot connect back to
// their own LAN addresses, so verify the fixture outside the sandbox first.
func subnetTestServer(t *testing.T, tls bool) *httptest.Server {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		ip, _, err := net.ParseCIDR(address.String())
		if err != nil || ip.To4() == nil || isForbiddenProxyIP(ip) {
			continue
		}
		listener, err := net.Listen("tcp4", net.JoinHostPort(ip.String(), "0"))
		if err != nil {
			continue
		}
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "upstream:%s%s", r.Host, r.URL.RequestURI())
		}))
		server.Listener.Close()
		server.Listener = listener
		if tls {
			server.StartTLS()
		} else {
			server.Start()
		}
		client := server.Client()
		client.Timeout = time.Second
		response, err := client.Get(server.URL)
		if err != nil {
			server.Close()
			continue
		}
		response.Body.Close()
		t.Cleanup(server.Close)
		return server
	}
	t.Skip("no usable local subnet address: unsandboxed fixture cannot bind or connect")
	return nil
}

func TestExecLong_HTTPAllowForwardsToSubnet(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			server := subnetTestServer(t, scheme == "https")
			u, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code, err := runSandboxExecWithOptions(userTempDir(t), []string{
				findPython(t), "-S", "-c",
				`import os, sys, ssl, urllib.request
proxy = urllib.request.ProxyHandler({'http': os.environ['HTTP_PROXY'], 'https': os.environ['HTTPS_PROXY']})
https = urllib.request.HTTPSHandler(context=ssl._create_unverified_context())
opener = urllib.request.build_opener(proxy, https)
with opener.open(sys.argv[1], timeout=5) as resp:
    sys.stdout.write(resp.read().decode())`,
				server.URL + "/forwarded?x=1",
			}, map[string]string{"PYTHONDONTWRITEBYTECODE": "1"},
				sandboxProfileOptions{HTTPAllowHosts: []string{u.Hostname()}},
				bytes.NewReader(nil), &stdout, &stderr)
			if err != nil || code != 0 {
				t.Fatalf("subnet %s fetch: code=%d err=%v out=%s", scheme, code, err, stdout.String()+stderr.String())
			}
			if got, want := stdout.String(), "upstream:"+u.Host+"/forwarded?x=1"; got != want {
				t.Fatalf("body=%q, want %q", got, want)
			}
		})
	}
}

func TestExecLong_HTTPAllowBlocksHTTPToDisallowedHost(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	server := httptest.NewServer(httpTestHandler("should not be reachable"))
	defer server.Close()

	python := findPython(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{
			python,
			"-S",
			"-c",
			`import os, sys, urllib.request, urllib.error
proxy = urllib.request.ProxyHandler({'http': os.environ['HTTP_PROXY']})
opener = urllib.request.build_opener(proxy)
try:
    opener.open(sys.argv[1], timeout=5)
    sys.exit(99)
except urllib.error.HTTPError as e:
    sys.stdout.write(e.read().decode())
    sys.exit(3)`,
			server.URL,
		},
		map[string]string{"PYTHONDONTWRITEBYTECODE": "1"},
		sandboxProfileOptions{HTTPAllowHosts: []string{"example.invalid"}},
		bytes.NewReader(nil),
		&stdout, &stderr,
	)
	out := stdout.String() + stderr.String()
	if err != nil {
		t.Fatalf("--http-allow blocked http failed unexpectedly: %v", err)
	}
	if code == 0 || code == 99 {
		t.Fatalf("--http-allow disallowed http unexpectedly succeeded: code=%d out=%s", code, out)
	}
	if !strings.Contains(out, "blocked by --http-allow") {
		t.Fatalf("expected explicit block message, got: %s", out)
	}
}

func TestExecLong_HTTPAllowStillBlocksRawNetwork(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	cmd := `python3 -c "import socket; socket.create_connection(('127.0.0.1', 80), timeout=1)"`
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{"/bin/sh", "-c", cmd},
		nil,
		sandboxProfileOptions{HTTPAllowHosts: []string{"127.0.0.1"}},
		bytes.NewReader(nil),
		&stdout, &stderr,
	)
	if err != nil {
		t.Fatalf("raw network test failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("raw network unexpectedly succeeded with --http-allow")
	}
}

func TestExecLong_HTTPAllowBlocksHTTPSConnectToDisallowedHost(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	server := httptest.NewTLSServer(httpTestHandler("should not be reachable over https"))
	defer server.Close()

	python := findPython(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{
			python,
			"-S",
			"-c",
			`import os, sys, ssl, urllib.request, urllib.error
proxy = urllib.request.ProxyHandler({'https': os.environ['HTTPS_PROXY']})
https = urllib.request.HTTPSHandler(context=ssl._create_unverified_context())
opener = urllib.request.build_opener(proxy, https)
try:
    opener.open(sys.argv[1], timeout=5)
    sys.exit(99)
except urllib.error.HTTPError as e:
    sys.stdout.write(e.read().decode())
    sys.exit(3)`,
			server.URL,
		},
		map[string]string{"PYTHONDONTWRITEBYTECODE": "1"},
		sandboxProfileOptions{HTTPAllowHosts: []string{"example.invalid"}},
		bytes.NewReader(nil),
		&stdout, &stderr,
	)
	out := stdout.String() + stderr.String()
	if err != nil {
		t.Fatalf("--http-allow blocked https failed unexpectedly: %v", err)
	}
	if code == 0 || code == 99 {
		t.Fatalf("--http-allow disallowed https unexpectedly succeeded: code=%d out=%s", code, out)
	}
	if !strings.Contains(out, "403 Forbidden") && !strings.Contains(out, "Tunnel connection failed") {
		t.Fatalf("expected explicit https CONNECT denial, got: %s", out)
	}
}

func TestExecLong_HTTPAllowOriginFormUsesReqHostFallback(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	python := findPython(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{
			python,
			"-S",
			"-c",
			`import os, sys, urllib.parse, http.client
proxy = urllib.parse.urlparse(os.environ['HTTP_PROXY'])
# Origin-form requests carry no host in the request target; the proxy must
# fall back to the Host header for the allowlist decision.
conn = http.client.HTTPConnection(proxy.hostname, proxy.port, timeout=5)
conn.request('GET', '/origin-form?x=1', headers={'Host': 'example.invalid'})
r1 = conn.getresponse()
r1.read()
conn.close()
conn = http.client.HTTPConnection(proxy.hostname, proxy.port, timeout=5)
conn.request('GET', '/origin-form?x=1', headers={'Host': 'blocked.invalid'})
r2 = conn.getresponse()
r2.read()
sys.stdout.write('allowed-host:%d blocked-host:%d' % (r1.status, r2.status))`,
		},
		map[string]string{"PYTHONDONTWRITEBYTECODE": "1"},
		sandboxProfileOptions{HTTPAllowHosts: []string{"example.invalid"}},
		bytes.NewReader(nil),
		&stdout, &stderr,
	)
	out := stdout.String() + stderr.String()
	if err != nil || code != 0 {
		t.Fatalf("--http-allow origin-form request failed: code=%d err=%v out=%s", code, err, out)
	}
	// Allowlisted Host header: the proxy dialed (and failed to resolve) the
	// reserved name — 502, not 403. Unlisted Host header: 403.
	if !strings.Contains(out, "allowed-host:502") {
		t.Fatalf("Host header fallback failed: allowlisted origin-form request was not dialed: %s", out)
	}
	if !strings.Contains(out, "blocked-host:403") {
		t.Fatalf("Host header fallback failed: unlisted origin-form request was not blocked: %s", out)
	}
}

func TestExecLong_HTTPAllowDistinguishesHostAndAddressDenials(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Host))
	}))
	defer server.Close()

	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	port := u.Port()
	localhostURL := "http://localhost:" + port + "/via-localhost"
	loopbackURL := "http://127.0.0.1:" + port + "/via-loopback"
	allowedURL := "http://example.invalid/allowed"
	blockedURL := "http://blocked.invalid/blocked"

	// Even when loopback names are explicitly allowlisted, the proxy must
	// refuse to dial them (DNS-rebinding defense): allowlisted loopback yields
	// 403 "forbidden address", an allowlisted unresolvable name
	// yields the 502 upstream dial error, and an unlisted host yields 403.
	python := findPython(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{
			python,
			"-S",
			"-c",
			`import os, sys, urllib.request, urllib.error
proxy = urllib.request.ProxyHandler({'http': os.environ['HTTP_PROXY']})
opener = urllib.request.build_opener(proxy)
for url in sys.argv[1:]:
    try:
        opener.open(url, timeout=5)
        print("unexpected-success:" + url)
    except urllib.error.HTTPError as e:
        print(url + ":%d %s" % (e.code, e.read().decode().strip()))`,
			localhostURL,
			loopbackURL,
			allowedURL,
			blockedURL,
		},
		map[string]string{"PYTHONDONTWRITEBYTECODE": "1"},
		sandboxProfileOptions{HTTPAllowHosts: []string{"127.0.0.1", "localhost", "example.invalid"}},
		bytes.NewReader(nil),
		&stdout, &stderr,
	)
	out := stdout.String() + stderr.String()
	if err != nil {
		t.Fatalf("--http-allow mixed allowlist failed unexpectedly: %v", err)
	}
	if code != 0 || strings.Contains(out, "unexpected-success") {
		t.Fatalf("--http-allow unexpectedly allowed a fetch: %s", out)
	}
	for _, url := range []string{localhostURL, loopbackURL} {
		if !strings.Contains(out, url+":403") {
			t.Fatalf("allowlisted loopback %s must still be blocked, got: %s", url, out)
		}
	}
	if !strings.Contains(out, "forbidden address 127.0.0.1") {
		t.Fatalf("loopback block must cite the forbidden resolved address, got: %s", out)
	}
	if !strings.Contains(out, allowedURL+":502 proxy upstream error") {
		t.Fatalf("allowlisted unresolvable host must yield upstream dial error, got: %s", out)
	}
	if !strings.Contains(out, blockedURL+":403 blocked by --http-allow") {
		t.Fatalf("unlisted host must yield explicit block, got: %s", out)
	}
}

func TestExecLong_MinimalFSOptionRunsCommand(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/usr/bin/true"}, nil, sandboxProfileOptions{MinimalFS: true}, bytes.NewReader(nil), &stdout, &stderr)
	if err != nil || code != 0 {
		t.Fatalf("minimal-fs mode command failed: code=%d err=%v out=%s", code, err, stdout.String()+stderr.String())
	}
}

func TestExecLong_MinimalFSCannotReadPersonalParentFile(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	parentDir := userTempDir(t)
	secretFile := filepath.Join(parentDir, "personal.txt")
	if err := os.WriteFile(secretFile, []byte("private"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/cat", secretFile}, nil, sandboxProfileOptions{MinimalFS: true}, bytes.NewReader(nil), &stdout, &stderr)
	if err != nil {
		t.Fatalf("cat failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("personal file outside cwd unexpectedly readable in minimal-fs mode: %s", stdout.String()+stderr.String())
	}
}

// --no-user tests

func TestExecLong_NoUserRunsCommand(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/usr/bin/true"}, nil, sandboxProfileOptions{NoUser: true}, bytes.NewReader(nil), &stdout, &stderr)
	if err != nil || code != 0 {
		t.Fatalf("--no-user command failed: code=%d err=%v out=%s", code, err, stdout.String()+stderr.String())
	}
}

func TestExecLong_NoUserBlocksReadingUsersDir(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	secretFile := filepath.Join(userHomeForTests(t), ".CFUserTextEncoding")
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/cat", secretFile}, nil, sandboxProfileOptions{NoUser: true}, bytes.NewReader(nil), &stdout, &stderr)
	if err != nil {
		t.Fatalf("cat failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("--no-user: reading file under /Users unexpectedly succeeded")
	}
}

func TestExecLong_NoUserBlocksAPFSFirmlinkToUsers(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	// /System/Volumes/Data/Users is the APFS firmlink that provides an
	// alternative path to /Users. Without an explicit deny, the broad
	// (allow file-read* (subpath "/System")) would grant access.
	home := userHomeForTests(t)
	username := strings.TrimPrefix(home, "/Users/")
	firmlinkPath := filepath.Join("/System/Volumes/Data/Users", username, ".CFUserTextEncoding")
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/cat", firmlinkPath}, nil, sandboxProfileOptions{NoUser: true}, bytes.NewReader(nil), &stdout, &stderr)
	if err != nil {
		t.Fatalf("cat failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("--no-user: reading via APFS firmlink /System/Volumes/Data/Users unexpectedly succeeded")
	}
}

func TestExecLong_NoUserBlocksReadingCwd(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	testFile := filepath.Join(baseDir, "note.txt")
	if err := os.WriteFile(testFile, []byte("hello"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/cat", testFile}, nil, sandboxProfileOptions{NoUser: true}, bytes.NewReader(nil), &stdout, &stderr)
	if err != nil {
		t.Fatalf("cat failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("--no-user: reading cwd file unexpectedly succeeded (cwd is under /Users)")
	}
}

func TestExecLong_NoUserPythonStdinStdout(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	python := findPython(t)
	baseDir := userTempDir(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(
		baseDir,
		[]string{python, "-IS", "-c", `import json,sys; data=json.load(sys.stdin); print(json.dumps({"n":len(data)}))`},
		map[string]string{"PYTHONDONTWRITEBYTECODE": "1"},
		sandboxProfileOptions{NoUser: true},
		strings.NewReader(`[1,2,3]`),
		&stdout, &stderr,
	)
	if err != nil || code != 0 {
		t.Fatalf("--no-user python stdin/stdout failed: code=%d err=%v out=%s", code, err, stdout.String()+stderr.String())
	}
	if !strings.Contains(stdout.String(), `"n": 3`) && !strings.Contains(stdout.String(), `"n":3`) {
		t.Fatalf("unexpected output: %s", stdout.String())
	}
}

func TestExecLong_NoUserBlocksNetwork(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	cmd := `python3 -c "import socket; socket.create_connection(('127.0.0.1', 80), timeout=1)"`
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", cmd}, nil, sandboxProfileOptions{NoUser: true}, bytes.NewReader(nil), &stdout, &stderr)
	if err != nil {
		t.Fatalf("network test failed: %v", err)
	}
	if code == 0 {
		t.Fatalf("--no-user: network unexpectedly succeeded")
	}
}

func TestExecLong_NoUserWithRuntimeRunsCommand(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	var stdout, stderr bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/usr/bin/true"}, nil, sandboxProfileOptions{NoUser: true, MinimalFS: true}, bytes.NewReader(nil), &stdout, &stderr)
	if err != nil || code != 0 {
		t.Fatalf("--runtime --no-user command failed: code=%d err=%v out=%s", code, err, stdout.String()+stderr.String())
	}
}

func parseExecEnvOutput(out string) map[string]string {
	env := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		env[parts[0]] = parts[1]
	}
	return env
}

func httpTestHandler(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}
}

func TestExecLong_AllowReadAndWriteOutsideCwd(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	roDir := userTempDir(t)
	rwDir := userTempDir(t)
	if err := os.WriteFile(filepath.Join(roDir, "f"), []byte("ro"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := sandboxProfileOptions{MinimalFS: true, AllowRead: []string{roDir}, AllowWrite: []string{rwDir}}
	run := func(script string) int {
		t.Helper()
		var out bytes.Buffer
		code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", script}, nil, opts, bytes.NewReader(nil), &out, &out)
		if err != nil {
			t.Fatalf("run %q: %v", script, err)
		}
		return code
	}
	if code := run("cat " + filepath.Join(roDir, "f")); code != 0 {
		t.Errorf("--allow-read path not readable (code %d)", code)
	}
	if code := run("echo x > " + filepath.Join(roDir, "g")); code == 0 {
		t.Errorf("--allow-read path unexpectedly writable")
	}
	if code := run("echo x > " + filepath.Join(rwDir, "g") + " && cat " + filepath.Join(rwDir, "g")); code != 0 {
		t.Errorf("--allow-write path not writable/readable (code %d)", code)
	}
	other := userTempDir(t)
	if code := run("echo x > " + filepath.Join(other, "g")); code == 0 {
		t.Errorf("path outside allow lists unexpectedly writable")
	}
}

func TestExecLong_NoUserRejectsAllowPathUnderUsers(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	var out bytes.Buffer
	_, err := runSandboxExecWithOptions(baseDir, []string{"/usr/bin/true"}, nil, sandboxProfileOptions{NoUser: true, AllowRead: []string{baseDir}}, bytes.NewReader(nil), &out, &out)
	if err == nil || !strings.Contains(err.Error(), "--no-user cannot be combined") {
		t.Fatalf("expected --no-user conflict error, got %v", err)
	}
}

func TestExecLong_WriteViaTMPDIR(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	for _, opts := range []sandboxProfileOptions{{}, {MinimalFS: true}, {NoUser: true}} {
		baseDir := userTempDir(t)
		var out bytes.Buffer
		code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", `echo x > "$TMPDIR/probe" && cat "$TMPDIR/probe"`}, nil, opts, bytes.NewReader(nil), &out, &out)
		if err != nil || code != 0 {
			t.Errorf("opts=%+v: writing through $TMPDIR failed: code=%d err=%v out=%s", opts, code, err, out.String())
		}
	}
}

func TestExecLong_MktempShimRedirectsToTMPDIR(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	for _, opts := range []sandboxProfileOptions{{}, {MinimalFS: true}, {NoUser: true}} {
		for _, env := range []map[string]string{nil, {"PATH": "/usr/bin:/bin"}} {
			baseDir := userTempDir(t)
			var out bytes.Buffer
			script := `
shim=$(command -v mktemp)
case "$shim" in
  "$TMPDIR/shims/mktemp") ;;
  *) echo "mktemp resolved to unexpected path: $shim"; exit 1 ;;
esac
check_mktemp() {
f=$(mktemp "$@") || exit 1
case "$f" in
  "$TMPDIR"/*) ;;
  *) echo "mktemp created outside TMPDIR: $f"; exit 1 ;;
esac
[ -e "$f" ] || { echo "mktemp did not create: $f"; exit 1; }
rm -rf "$f"
}
check_mktemp
check_mktemp -dt review
`
			code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", script}, env, opts, bytes.NewReader(nil), &out, &out)
			if err != nil || code != 0 {
				t.Errorf("opts=%+v env=%v: mktemp shim failed: code=%d err=%v out=%s", opts, env, code, err, out.String())
			}
		}
	}
}

func TestExecLong_MktempShimPreservesExplicitArgs(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	var out bytes.Buffer
	script := `
# Template only: must land in cwd, not $TMPDIR.
f=$(mktemp -- -localtest.XXXXXX) || exit 1
case "$f" in
  -localtest.*) ;;
  *) echo "template file landed wrong: $f"; exit 1 ;;
esac
[ -e "$f" ] || { echo "template file missing"; exit 1; }
rm -f -- "$f"

# Explicit -p: must be honored as-is.
d=$(mktemp -d explicitp.XXXXXX) || exit 1
g=$(mktemp -p "$d" file.XXXXXX) || exit 1
case "$g" in
  "$d"/*) ;;
  *) echo "-p ignored: $g"; exit 1 ;;
esac
rm -rf "$d"
`
	code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", script}, nil, sandboxProfileOptions{MinimalFS: true}, bytes.NewReader(nil), &out, &out)
	if err != nil || code != 0 {
		t.Fatalf("mktemp shim passthrough failed: code=%d err=%v out=%s", code, err, out.String())
	}
}

func TestExecLong_HomeDirPersistsAcrossRuns(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	home := userTempDir(t)
	run := func(script string) (int, string) {
		var out bytes.Buffer
		code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", script}, nil, sandboxProfileOptions{MinimalFS: true, HomeDir: home}, bytes.NewReader(nil), &out, &out)
		if err != nil {
			t.Fatalf("run %q: %v", script, err)
		}
		return code, out.String()
	}
	if code, out := run(`[ "$HOME" = "` + home + `" ] && mkdir -p "$HOME/.cache" && echo v1 > "$HOME/.cache/x"`); code != 0 {
		t.Fatalf("first run failed: %s", out)
	}
	if code, out := run(`cat "$HOME/.cache/x"`); code != 0 || strings.TrimSpace(out) != "v1" {
		t.Fatalf("home did not persist: code=%d out=%q", code, out)
	}
	other := userTempDir(t)
	if code, _ := run(`echo x > ` + other + `/y`); code == 0 {
		t.Fatalf("--home unexpectedly widened access beyond the home dir")
	}
}

func TestExecLong_NoUserRejectsHomeUnderUsers(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	var out bytes.Buffer
	_, err := runSandboxExecWithOptions(baseDir, []string{"/usr/bin/true"}, nil, sandboxProfileOptions{NoUser: true, HomeDir: baseDir}, bytes.NewReader(nil), &out, &out)
	if err == nil || !strings.Contains(err.Error(), "--no-user cannot be combined with --home") {
		t.Fatalf("expected --no-user/--home conflict, got %v", err)
	}
}

func TestExecLong_ProfileWithLongPATH(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	root := userTempDir(t)
	cwd := filepath.Join(root, `work.dir "quoted"\backslash`)
	tools := filepath.Join(root, "tools")
	sibling := tools + "-other"
	for _, dir := range []string{cwd, tools, sibling} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("readable"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{"/usr/bin", "/bin", tools}
	for i := range 80 {
		paths = append(paths, filepath.Join(root, fmt.Sprintf("toolchain-%03d/bin", i)))
	}
	env := map[string]string{"PATH": strings.Join(paths, ":")}
	for _, tc := range []struct {
		name, dir string
		allowed   bool
	}{
		{"cwd", cwd, true},
		{"path entry", tools, true},
		{"path sibling", sibling, false},
		{"cwd firmlink", "/System/Volumes/Data" + cwd, true},
		{"sibling firmlink", "/System/Volumes/Data" + sibling, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, err := runSandboxExecTest(cwd, []string{"/bin/cat", filepath.Join(tc.dir, "marker")}, env)
			if err != nil {
				t.Fatal(err)
			}
			if tc.allowed {
				if code != 0 || out != "readable" {
					t.Fatalf("allowed read: code=%d out=%s", code, out)
				}
			} else if code == 0 || !strings.Contains(out, "Operation not permitted") {
				t.Fatalf("expected filesystem denial: code=%d out=%s", code, out)
			}
		})
	}
}

func TestExecLong_LocalhostListenAllow(t *testing.T) {
	requireLongTest(t)
	python := findPython(t)
	baseDir := userTempDir(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		host    string
		opts    sandboxProfileOptions
		allowed bool
	}{
		{"selected loopback port", "127.0.0.1", sandboxProfileOptions{LocalhostListenPorts: []int{port}}, true},
		{"no listener permission", "127.0.0.1", sandboxProfileOptions{}, false},
		{"different port permission", "127.0.0.1", sandboxProfileOptions{LocalhostListenPorts: []int{1}}, false},
		// macOS permits wildcard binding; network-inbound still limits accepted connections.
		{"wildcard address", "0.0.0.0", sandboxProfileOptions{LocalhostListenPorts: []int{port}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := `import socket, sys
s = socket.socket()
try:
    s.bind((sys.argv[1], int(sys.argv[2])))
    s.listen(1)
except PermissionError:
    sys.exit(0 if sys.argv[3] == "false" else 1)
s.close()
sys.exit(0 if sys.argv[3] == "true" else 1)
`
			var stdout, stderr bytes.Buffer
			code, err := runSandboxExecWithOptions(baseDir,
				[]string{python, "-c", script, tc.host, strconv.Itoa(port), strconv.FormatBool(tc.allowed)},
				nil, tc.opts, bytes.NewReader(nil), &stdout, &stderr)
			if err != nil || code != 0 {
				t.Fatalf("listener policy: code=%d err=%v stdout=%s stderr=%s", code, err, stdout.String(), stderr.String())
			}
		})
	}
}

func TestExecLong_LocalhostListenAllowAcceptsOnlyLoopback(t *testing.T) {
	requireLongTest(t)
	python := findPython(t)
	baseDir := userTempDir(t)
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var externalIP string
	for _, address := range addresses {
		ip, _, err := net.ParseCIDR(address.String())
		if err == nil && ip.To4() != nil && !ip.IsLoopback() {
			externalIP = ip.String()
			break
		}
	}
	if externalIP == "" {
		t.Skip("no non-loopback IPv4 interface available")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	readyPath := filepath.Join(baseDir, "listener-ready")
	script := `import socket, sys
s = socket.socket()
s.settimeout(5)
s.bind(("0.0.0.0", int(sys.argv[1])))
s.listen(5)
open(sys.argv[2], "w").close()
c, _ = s.accept()
c.settimeout(5)
data = c.recv(64)
c.close()
s.close()
sys.exit(0 if data == b"loopback" else 1)
`
	done := make(chan error, 1)
	go func() {
		var stdout, stderr bytes.Buffer
		code, err := runSandboxExecWithOptions(baseDir,
			[]string{python, "-c", script, strconv.Itoa(port), readyPath}, nil,
			sandboxProfileOptions{LocalhostListenPorts: []int{port}},
			bytes.NewReader(nil), &stdout, &stderr)
		if err != nil || code != 0 {
			done <- fmt.Errorf("code=%d err=%v stdout=%s stderr=%s", code, err, stdout.String(), stderr.String())
			return
		}
		done <- nil
	}()
	const startupTimeout = 5 * time.Second
	deadline := time.Now().Add(startupTimeout)
	for {
		if _, err := os.Stat(readyPath); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("server exited before readiness: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("listener startup timed out: %v", <-done)
		}
		time.Sleep(10 * time.Millisecond)
	}
	const connectTimeout = time.Second
	if conn, err := net.DialTimeout("tcp4", net.JoinHostPort(externalIP, strconv.Itoa(port)), connectTimeout); err == nil {
		_, writeErr := conn.Write([]byte("external"))
		closeErr := conn.Close()
		if writeErr != nil || closeErr != nil {
			t.Logf("non-loopback connection interrupted: write=%v close=%v", writeErr, closeErr)
		}
	}
	conn, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), connectTimeout)
	if err != nil {
		t.Fatalf("loopback dial: %v (server: %v)", err, <-done)
	}
	_, writeErr := conn.Write([]byte("loopback"))
	closeErr := conn.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if writeErr != nil || closeErr != nil {
		t.Fatalf("loopback exchange: write=%v close=%v", writeErr, closeErr)
	}
}

func TestExecLong_InaccessiblePATHEntryDoesNotBlockLookup(t *testing.T) {
	requireLongTest(t)
	const nixPath = "/nix/var/nix/profiles/default/bin"
	if info, err := os.Stat(nixPath); err != nil || !info.IsDir() {
		t.Skip("Nix profile unavailable")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	nodeReal, err := filepath.EvalSymlinks(node)
	if err != nil {
		t.Fatal(err)
	}
	nodeRoot := filepath.Dir(filepath.Dir(nodeReal))
	if strings.HasPrefix(nodeReal, "/opt/homebrew/") {
		nodeRoot = "/opt/homebrew"
	}
	baseDir := userTempDir(t)
	path := nixPath + ":/usr/bin:/bin"
	var out bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{nodeReal, "-e", `const r=require("node:child_process").spawnSync("sh",["-c","true"]); if (r.error || r.status !== 0) { console.error(r.error); process.exit(1) }`}, map[string]string{"PATH": path}, sandboxProfileOptions{MinimalFS: true, AllowRead: []string{nodeRoot}}, nil, &out, &out)
	if err != nil || code != 0 {
		t.Fatalf("PATH lookup failed: code=%d err=%v output=%s", code, err, out.String())
	}
}

func TestExecLong_PATHPreservesAllowedRelativeAndMissingEntries(t *testing.T) {
	requireLongTest(t)
	baseDir := userTempDir(t)
	value := "relative::/usr/bin:/does-not-exist-sb-path:/bin:/usr/bin"
	var out bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", `printf %s "$PATH"`}, map[string]string{"PATH": value}, sandboxProfileOptions{MinimalFS: true}, nil, &out, &out)
	if err != nil || code != 0 {
		t.Fatalf("exit %d: %v: %s", code, err, out.String())
	}
	if !strings.HasSuffix(out.String(), ":"+value) {
		t.Fatalf("PATH not preserved: %q", out.String())
	}
}

func TestExecLong_HomeCloneSeedsThrowawayHome(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	seedDir := userTempDir(t)
	configDir := filepath.Join(seedDir, ".codex")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	configPath := filepath.Join(configDir, "config.toml")
	if err := os.WriteFile(configPath, []byte("v1\n"), 0600); err != nil {
		t.Fatalf("write seed: %v", err)
	}

	homeRel, ok := strings.CutPrefix(configPath, userHomeForTests(t)+string(filepath.Separator))
	if !ok {
		t.Fatalf("seed not under home: %s", configPath)
	}
	script := fmt.Sprintf(`echo "HOME=$HOME"; cat "$HOME/%s"; echo v2 > "$HOME/%s"; echo fresh > "$HOME/%s"`, homeRel, homeRel, homeRel)
	var out bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", script}, nil,
		sandboxProfileOptions{MinimalFS: true, HomeClone: []string{configPath}}, bytes.NewReader(nil), &out, &out)
	if err != nil || code != 0 {
		t.Fatalf("home clone failed: code=%d err=%v out=%s", code, err, out.String())
	}
	if !strings.Contains(out.String(), "v1\n") {
		t.Fatalf("seeded content missing: %s", out.String())
	}
	homePath := ""
	for _, line := range strings.Split(out.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, "HOME="); ok {
			homePath = rest
		}
	}
	if homePath == "" {
		t.Fatalf("no HOME line in output: %s", out.String())
	}
	if _, err := os.Stat(homePath); !os.IsNotExist(err) {
		t.Fatalf("throwaway home survived exit: %s (stat err=%v)", homePath, err)
	}
	original, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read original: %v", err)
	}
	if string(original) != "v1\n" {
		t.Fatalf("original modified: %q", string(original))
	}
	entries, err := os.ReadDir(configDir)
	if err != nil {
		t.Fatalf("read seed dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.toml" {
		t.Fatalf("unexpected files in seed dir: %v", entries)
	}
}

func TestExecLong_HomeCloneWithNoUser(t *testing.T) {
	requireLongTest(t)
	t.Parallel()
	baseDir := userTempDir(t)
	seedDir := userTempDir(t)
	seedFile := filepath.Join(seedDir, "seed.txt")
	if err := os.WriteFile(seedFile, []byte("seeded\n"), 0600); err != nil {
		t.Fatalf("write seed: %v", err)
	}

	homeRel, ok := strings.CutPrefix(seedFile, userHomeForTests(t)+string(filepath.Separator))
	if !ok {
		t.Fatalf("seed not under home: %s", seedFile)
	}
	script := fmt.Sprintf(`cat "$HOME/%s"; echo x >> "$HOME/%s"`, homeRel, homeRel)
	var out bytes.Buffer
	code, err := runSandboxExecWithOptions(baseDir, []string{"/bin/sh", "-c", script}, nil,
		sandboxProfileOptions{NoUser: true, HomeClone: []string{seedFile}}, bytes.NewReader(nil), &out, &out)
	if err != nil || code != 0 {
		t.Fatalf("home clone with --no-user failed: code=%d err=%v out=%s", code, err, out.String())
	}
	if !strings.Contains(out.String(), "seeded") {
		t.Fatalf("seeded content missing: %s", out.String())
	}
	original, err := os.ReadFile(seedFile)
	if err != nil {
		t.Fatalf("read original: %v", err)
	}
	if string(original) != "seeded\n" {
		t.Fatalf("original modified: %q", string(original))
	}
}

// TestExecLong_PersistentTmpDir covers W-0025: a caller-prescribed persistent
// $TMPDIR that survives across sb exec invocations, is created when missing,
// is granted profile access, routes mktemp inside itself, tolerates concurrent
// users, and is never removed by sb. sb's own scratch stays in a private
// per-run directory outside the prescribed path.
func TestExecLong_PersistentTmpDir(t *testing.T) {
	requireLongTest(t)
	parent := userTempDir(t)
	persistent := filepath.Join(parent, "prescribed", "tmp") // must not exist yet

	if _, err := os.Stat(persistent); !os.IsNotExist(err) {
		t.Fatalf("precondition: %s should not exist: %v", persistent, err)
	}
	opts := sandboxProfileOptions{TmpDir: persistent}
	run := func(script string, extraArgs ...string) (int, string) {
		var out bytes.Buffer
		args := append([]string{"/bin/sh", "-c", script}, extraArgs...)
		code, err := runSandboxExecWithOptions(parent, args, nil, opts, bytes.NewReader(nil), &out, &out)
		if err != nil {
			t.Fatalf("sb exec: %v (output: %s)", err, out.String())
		}
		return code, out.String()
	}

	// 1) Created recursively; $TMPDIR and $TMP equal the prescribed path exactly.
	if code, out := run(`[ "$TMPDIR" = "$1" ] || { echo "TMPDIR=$TMPDIR want $1"; exit 1; }
[ "$TMP" = "$1" ] || { echo "TMP=$TMP want $1"; exit 1; }`, "sh", persistent); code != 0 {
		t.Fatalf("prescribed TMPDIR not exact: exit %d, %s", code, out)
	}

	// 2) A file written in one invocation is readable in the next.
	if code, out := run(`echo staged-artifact > "$TMPDIR/probe"`, "sh", persistent); code != 0 {
		t.Fatalf("write failed: exit %d, %s", code, out)
	}
	if code, out := run(`[ "$(cat "$TMPDIR/probe")" = staged-artifact ] || { echo "probe missing or wrong"; exit 1; }`, "sh", persistent); code != 0 {
		t.Fatalf("cross-invocation read failed: exit %d, %s", code, out)
	}

	// 3) mktemp routes inside the prescribed dir.
	if code, out := run(`f=$(mktemp "$TMPDIR/mk.XXXXXX") || exit 1
case "$f" in "$1"/*) ;; *) echo "mktemp outside TMPDIR: $f"; exit 1 ;; esac
rm -f "$f"`, "sh", persistent); code != 0 {
		t.Fatalf("mktemp routing failed: exit %d, %s", code, out)
	}

	// 4) Concurrent invocations sharing the dir complete without cross-talk.
	var wg sync.WaitGroup
	codes := make([]int, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var out bytes.Buffer
			script := fmt.Sprintf(`echo run%d > "$TMPDIR/concurrent-%d" && cat "$TMPDIR/concurrent-%d" >/dev/null`, i, i, i)
			code, err := runSandboxExecWithOptions(parent, []string{"/bin/sh", "-c", script}, nil, opts, bytes.NewReader(nil), &out, &out)
			if err != nil {
				t.Errorf("concurrent run %d: %v (%s)", i, err, out.String())
			}
			codes[i] = code
		}(i)
	}
	wg.Wait()
	for i, code := range codes {
		if code != 0 {
			t.Errorf("concurrent run %d exited %d", i, code)
		}
	}
	for i := 0; i < 3; i++ {
		if _, err := os.Stat(filepath.Join(persistent, fmt.Sprintf("concurrent-%d", i))); err != nil {
			t.Errorf("concurrent artifact %d missing: %v", i, err)
		}
	}

	// 5) sb kept the prescribed dir and its caller files, and left no
	// scratch of its own inside it.
	if _, err := os.Stat(filepath.Join(persistent, "probe")); err != nil {
		t.Errorf("prescribed dir was modified/removed by sb: %v", err)
	}
	entries, err := os.ReadDir(persistent)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	want := map[string]bool{"probe": true}
	for i := 0; i < 3; i++ {
		want[fmt.Sprintf("concurrent-%d", i)] = true
	}
	for _, e := range entries {
		if !want[e.Name()] {
			t.Errorf("unexpected entry in prescribed dir (sb scratch?): %s", e.Name())
		}
		delete(want, e.Name())
	}
	for name := range want {
		t.Errorf("expected caller file missing from prescribed dir: %s", name)
	}

	// 6) An uncreatable prescribed path fails clearly, naming the path.
	var out bytes.Buffer
	bad := sandboxProfileOptions{TmpDir: "/SystemLibStubW0025/tmp"}
	code, err := runSandboxExecWithOptions(parent, []string{"/bin/true"}, nil, bad, bytes.NewReader(nil), &out, &out)
	if err == nil || !strings.Contains(err.Error(), "/SystemLibStubW0025/tmp") {
		t.Fatalf("uncreatable tmp path: code=%d err=%v out=%s", code, err, out.String())
	}
}

// TestExecLong_PersistentTmpDirScratchIsolated covers the review follow-up:
// with a shared --tmp-dir, one run's child must not be able to read another
// run's private scratch (shims, profile, identity), even when it learns the
// exact path from the shared directory. Run A publishes its mktemp shim path
// (which lives in A's private scratch) into the shared dir and stays alive;
// run B cats that path and must be denied.
func TestExecLong_PersistentTmpDirScratchIsolated(t *testing.T) {
	requireLongTest(t)
	parent := userTempDir(t)
	persistent := filepath.Join(parent, "shared-tmp")
	opts := sandboxProfileOptions{TmpDir: persistent}

	scriptA := `
mk=$(command -v mktemp) || exit 1
echo "$mk" > "$TMPDIR/coord-a"
i=0
while [ ! -f "$TMPDIR/go-b" ] && [ $i -lt 60 ]; do sleep 1; i=$((i+1)); done
[ -f "$TMPDIR/go-b" ] || { echo "go-b never appeared"; exit 1; }
`
	scriptB := `
i=0
while [ ! -f "$TMPDIR/coord-a" ] && [ $i -lt 60 ]; do sleep 1; i=$((i+1)); done
[ -f "$TMPDIR/coord-a" ] || { echo "coord-a never appeared"; exit 1; }
p=$(cat "$TMPDIR/coord-a")
if cat "$p" >/dev/null 2>&1; then echo TAMPERED; else echo BLOCKED; fi
touch "$TMPDIR/go-b"
`
	var outA, outB bytes.Buffer
	doneB := make(chan struct{})
	go func() {
		defer close(doneB)
		code, err := runSandboxExecWithOptions(parent, []string{"/bin/sh", "-c", scriptB}, nil, opts, bytes.NewReader(nil), &outB, &outB)
		if err != nil || code != 0 {
			t.Errorf("run B: code=%d err=%v out=%s", code, err, outB.String())
		}
	}()
	code, err := runSandboxExecWithOptions(parent, []string{"/bin/sh", "-c", scriptA}, nil, opts, bytes.NewReader(nil), &outA, &outA)
	if err != nil || code != 0 {
		t.Errorf("run A: code=%d err=%v out=%s", code, err, outA.String())
	}
	<-doneB
	if !strings.Contains(outB.String(), "BLOCKED") {
		t.Errorf("run B could read another run's scratch: out=%s", outB.String())
	}
}
