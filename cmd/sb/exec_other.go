//go:build !darwin

package main

import (
	"fmt"
	"os"
)

func init() {
	funcs["exec"] = subcommand{
		`[--minimal-fs] [--gpu] [--no-user] [--allow-read path]... [--allow-write path]... [--home dir] [--home-clone path]... [--env-allow name[,name...]]...
   [--network | [--http-allow host-glob[,host-glob...]] [--localhost-allow port[,port...]] [--localhost-listen-allow port[,port...]]]
     <command> [args...]
    --minimal-fs       restrict access to cwd plus temp dirs, with minimal system/runtime reads (tuned for Go)
    --network          allow all inbound and outbound network access, including connecting to and listening on localhost ports
    --gpu              allow Apple Silicon Metal GPU/IOSurface access and Metal shader caches
    --http-allow       allow HTTP(S) only through a localhost proxy, filtered by hostname glob
    --localhost-allow  allow direct TCP connections only to selected localhost ports
    --localhost-listen-allow allow binding and accepting connections on selected localhost TCP ports
    --no-user          deny ALL access under /Users; no cwd access; PATH entries under /Users are removed
    --allow-read       allow reading an existing file or directory tree (repeatable)
    --allow-write      allow reading and writing an existing file or directory tree (repeatable)
    --home             use an existing directory as HOME (read-write) instead of a throwaway temp dir
    --home-clone      copy-on-write clone an existing file or directory into the throwaway home
                      a requested symlink becomes a relative link to its cloned target
                      (repeatable); writes to clones stay in the sandbox and vanish at exit
    --env-allow        pass through named environment variables from the parent (comma-separated, repeatable);
                       all others are withheld; the child gets OS defaults for PATH, LANG, TERM`,
		"Run a command under a macOS sandbox profile",
		func(a []string) int {
			if len(a) == 0 || (len(a) == 1 && (a[0] == "-h" || a[0] == "--help")) {
				return exitSubcommandUsage
			}
			fmt.Fprintln(os.Stderr, "sb exec is TODO on this platform (possible future: bwrap/firejail)")
			return exitError
		},
	}
}
