# Safe File I/O

> **Moved to fl1nt**: the implementation this document describes lives in the [fl1nt](https://github.com/v0lka/fl1nt) module (package `github.com/v0lka/fl1nt/safeio`) since the fl1nt-extraction release window №1; sp4rk requires the published module and keeps only a temporary source-compatibility bridge for the historical spellings. **The canonical spec lives in the fl1nt spec system** since release window №3 (the spec split): [fl1nt/specs/domains/safeio.md](https://github.com/v0lka/fl1nt/blob/main/specs/domains/safeio.md). This document is retained as the sp4rk-side pointer and historical origin. File paths in this document are relative to the fl1nt module root.

## Purpose

Hardened, non-blocking filesystem I/O primitives: every open of a fixed, user- or workspace-controlled path is confirmed to be a regular file before — or while — it is used, so a FIFO, socket, or device planted at a path is refused instead of hanging the caller inside `open(2)`. The package also provides atomic file publication and real-directory creation that refuse symlink redirection where a real directory was required. It is consumed by the `skills` and `agents` discovery scanners, the `ignore` resolver, the `appendcodec` append-log codecs, the `proxy` TLS-certificate loader, and the `tools/builtins` file tools; any host that logs through `appendcodec.OpenAppend` inherits its `OpenFileNoFollow`-backed opens.

## Key Files

- `safeio/safeio.go` - package contract, the refusal error taxonomy, and capped reads (`ReadFile`, `ReadFileLimited`, `ReadFileNoFollow`, `ReadFileNoFollowLimited`, `IsRegular`)
- `safeio/write.go` - hardened and atomic writes (`WriteFile`, `WriteFileAtomic`) plus real-directory creation (`MkdirAllReal`, `CheckRealDirsBelow`, `MkdirAllRealWithin`)
- `safeio/open_unix.go` - unix safe-open (`//go:build unix`): `syscall.Open` with `O_NONBLOCK|O_CLOEXEC`, regularity by fstat on the open descriptor, `O_NOFOLLOW` in `OpenFileNoFollow`
- `safeio/open_windows.go` - Windows safe-open (`//go:build windows`): `os.Open`/`os.OpenFile` with a handle-based regularity check; `OpenFileNoFollow` carries `FILE_FLAG_OPEN_REPARSE_POINT` and refuses a final reparse point with `syscall.ELOOP`

## Core Types

```go
// safeio.go — refusal taxonomy
var ErrNotRegular = errors.New("not a regular file")
var ErrTooLarge   = errors.New("file too large")

type NotRegularError struct{ Path string }             // Error(); Is() → matches ErrNotRegular
type TooLargeError struct{ Path string; Limit int64 } // Error(); Is() → matches ErrTooLarge

const DefaultMaxFileSize = int64(10 << 20) // 10 MiB — the read cap ReadFile enforces

func ReadFile(path string) ([]byte, error)                      // ReadFileLimited(path, DefaultMaxFileSize)
func ReadFileLimited(path string, limit int64) ([]byte, error)
func ReadFileNoFollow(path string) ([]byte, error)              // ReadFileNoFollowLimited(path, DefaultMaxFileSize)
func ReadFileNoFollowLimited(path string, limit int64) ([]byte, error)
func IsRegular(path string) (bool, error)
```

```go
// write.go — directory guarantees
var ErrSymlink      = errors.New("symlink in path")
var ErrNotDirectory = errors.New("not a directory")

type SymlinkError struct{ Path string } // Error(); Is() → matches ErrSymlink

func WriteFile(path string, data []byte, perm fs.FileMode) error
func WriteFileAtomic(path string, data []byte, perm fs.FileMode) error
func MkdirAllReal(path string, perm fs.FileMode) error
func CheckRealDirsBelow(from, path string) error
func MkdirAllRealWithin(root, dir string, perm fs.FileMode) error
```

```go
// open_unix.go / open_windows.go — identical exported signatures on both platforms
func Open(path string) (*os.File, error)
func OpenFile(path string, flag int, perm fs.FileMode) (*os.File, error)
func OpenFileNoFollow(path string, flag int, perm fs.FileMode) (*os.File, error)
```

## Flow

Every open funnels through the shared guard; writes and directory creation build on it:

```
        Open / OpenFile / OpenFileNoFollow
        unix: syscall.Open(flags | O_NONBLOCK | O_CLOEXEC)   (never blocks in open(2))
        windows: os.Open / os.OpenFile   (named pipes cannot sit at a filesystem path)
                        │
                        ▼
        regularity check on the ALREADY-OPEN descriptor (fstat / handle Stat)
                │                           │
        regular │                 non-regular (FIFO, socket, device, directory)
                ▼                           ▼
        caller proceeds              *NotRegularError (errors.Is → ErrNotRegular)
        write-open of a readerless FIFO (unix):    OpenFileNoFollow:
        O_NONBLOCK makes the open fail fast          unix: +O_NOFOLLOW —
        with ENXIO (*fs.PathError)                   final symlink → ELOOP
        OpenFileNoFollow (windows): +FILE_FLAG_OPEN_REPARSE_POINT — the
        reparse point opens as itself and the post-open fstat refuses it
        → ELOOP (same errors.Is(syscall.ELOOP) contract as unix)

  reads:  ReadFileLimited / ReadFileNoFollowLimited read at most limit+1 bytes;
          over the cap → *TooLargeError (errors.Is → ErrTooLarge)
          the NoFollow variants open via OpenFileNoFollow(O_RDONLY), so a
          final-component symlink fails with ELOOP instead of being followed

  writes: WriteFile        → OpenFileNoFollow(O_WRONLY|O_CREATE|O_TRUNC)
          WriteFileAtomic  → CreateTemp(dir, base+".tmp*") → Chmod(perm) → Write
                             → Sync → Close → Rename over path (atomic replace)
```

Directory creation (`MkdirAllReal`, extended by `MkdirAllRealWithin`):

1. Resolve each pre-existing symlink component once to its real target (operator intent: macOS `/var`, a symlinked agent directory); each resolved target must be a real directory.
2. A dangling or looping link returns `*SymlinkError`; any other pre-existing non-directory component returns an `ErrNotDirectory`-wrapped `*fs.PathError`.
3. Create the missing tail component by component; an `EEXIST` from a swap-in (including a symlink) triggers a re-check that refuses whatever appeared.
4. `MkdirAllRealWithin` additionally verifies — before creating anything and again after — that the fully resolved tree lands inside the resolved `root` boundary, failing with `*SymlinkError`. The pre-check (on `ResolveExistingPrefix(dir)`) runs before any `Mkdir`, so a boundary violation it sees is refused with nothing created. The post-check (`filepath.EvalSymlinks(dir)` after `MkdirAllReal`) catches a link swapped into the tree during creation; by then the tail has already been created (and the swap may have redirected part of it), so the post-check guarantees that no out-of-boundary tree is *accepted*, not that a failed call leaves the filesystem untouched. Path-based APIs cannot pin intermediate directories without `openat`; `MkdirAllReal`'s per-component `EEXIST` re-check narrows the same window (see `safeio/write.go` `MkdirAllReal`'s doc comment).

## Invariants

- Every open performed by the package returns or fails without waiting: a FIFO at a probed path is refused, never awaited.
- Regularity is always decided on the already-open descriptor, so the file that is checked is exactly the file that is read or written — there is no Stat→Open window.
- Every read funnels through a guarded open: `ReadFile`/`ReadFileLimited` use `Open`, and `ReadFileNoFollow`/`ReadFileNoFollowLimited` use `OpenFileNoFollow`, which refuses a symlink at the final path component (`ELOOP`) instead of dereferencing it.
- `ReadFile` always bounds a single read at `DefaultMaxFileSize` bytes and `ReadFileLimited` at `limit` bytes; a file of exactly the cap reads in full, and a file over it is refused with `ErrTooLarge` instead of being read into memory.
- Every refusal class is distinguishable with `errors.Is`: `ErrNotRegular`, `ErrTooLarge`, `ErrSymlink`, `ErrNotDirectory`, and (final symlink at an open target, both platforms) `syscall.ELOOP`.
- A missing file always surfaces the underlying open error (testable with `errors.Is(err, fs.ErrNotExist)`).
- `WriteFileAtomic` always publishes by rename: a reader of the target sees either the complete old or the complete new contents, and on any failure the target keeps its old contents and the temporary file is removed.
- `WriteFileAtomic` applies `perm` exactly via fchmod, independent of the process umask; `WriteFile` and `MkdirAllReal` pass `perm` through `open(2)`/`mkdir(2)`, which apply the umask.
- `MkdirAllReal` always resolves pre-existing symlinks before creating anything and always re-checks a component whose `Mkdir` failed with `EEXIST`.
- `MkdirAllRealWithin` always checks containment against the fully resolved root both before and after creation; a violation the pre-check catches fails with nothing created, and a swap only the post-check catches fails with `*SymlinkError` after the in-boundary (possibly redirected) tail was created — no out-of-boundary tree is ever accepted, but a failed post-check is not an "empty filesystem" guarantee.
- On Windows, `checkRealDirInfo` refuses a directory junction exactly like a symlink (`os.Lstat` reports it `ModeIrregular` there).
- The package imports only the standard library and `pathutil`; it never imports a higher-level package from this module.

## Configuration

| Parameter | Default / behavior |
| --------- | ------------------ |
| `DefaultMaxFileSize` | `int64(10 << 20)` — 10 MiB read cap enforced by `ReadFile` |
| `ReadFileLimited` `limit` | any cap; a negative limit is treated as zero; exactly `limit` bytes reads in full |
| `perm` arguments | `WriteFile`: umask-filtered by `open(2)`; `WriteFileAtomic`: exact bits via fchmod; `MkdirAllReal`/`MkdirAllRealWithin`: umask-filtered by `mkdir(2)`; on Windows modes map onto the read-only attribute only |
| `OpenFile`/`OpenFileNoFollow` `flag` | caller's `os` flags; on unix `O_NONBLOCK|O_CLOEXEC` (plus `O_NOFOLLOW` in `OpenFileNoFollow`) are OR-ed in — on a regular file `O_NONBLOCK` has no effect |

## Extension Points

- New hardened read or write operations route through `Open`, `OpenFile`, or `OpenFileNoFollow` so the regularity guard and refusal taxonomy apply uniformly; direct use of `os.Open`/`os.ReadFile`/`os.WriteFile` on fixed or workspace-controlled paths is the anti-pattern this package exists to replace.
- New directory-tree operations build on `MkdirAllReal`, pairing it with `CheckRealDirsBelow` (content-controlled subtrees) or `MkdirAllRealWithin` (containment boundaries).
- Platform divergence in the open path stays confined to `open_unix.go` and `open_windows.go` behind identical exported signatures; behavior differences are documented in the platform files' doc comments (with the nofollow contract itself unified at `errors.Is(err, syscall.ELOOP)` on both). The one platform branch outside those files is the `runtime.GOOS == "windows"` check in `write.go`'s `checkRealDirInfo`, which refuses a directory junction exactly like a symlink.

## Related Specs

- [Skills](skills.md) - skill discovery reads SKILL.md and skill resources through safeio's capped, non-blocking reads
- [Subagent Profiles](agents.md) - AGENT.md discovery reads profiles through safeio's capped, non-blocking reads
