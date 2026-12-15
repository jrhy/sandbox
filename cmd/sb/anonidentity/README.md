# Anonymous macOS identity interposer

`libanonidentity.dylib` is embedded into `sb` and loaded into sandboxed
children. It maps the process's real UID/GID to the fixed `sandbox` identity,
returns no other accounts, and makes `gethostname(3)` return `sandbox` so
OpenSSH's default key comment cannot include the host name. Exec/spawn
interposition redirects the small set of identity- and shell-related system
binaries to `sb`'s per-run shims, keeping the identity across nested shells and
absolute-path grandchildren.

The sandbox profile still denies Open Directory. If dyld ignores or cannot load
this library, account lookups therefore fail closed rather than reaching the
host directory.

Rebuild the universal library from this directory with:

```sh
MACOSX_DEPLOYMENT_TARGET=11.0 clang -Os -dynamiclib \
  -arch arm64 -arch arm64e -arch x86_64 \
  -install_name @rpath/libanonidentity.dylib \
  -Wl,-dead_strip interpose.c -o libanonidentity.dylib
strip -x libanonidentity.dylib
```
