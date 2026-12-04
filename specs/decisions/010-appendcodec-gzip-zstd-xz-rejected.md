# ADR-010: Append-safe codec writers — gzip and zstd, xz rejected

## Status

Accepted

> **Moved to fl1nt.** This decision shapes a primitive owned by the fl1nt module, so its canonical record now lives in the fl1nt decision log: [fl1nt ADR-010](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/010-appendcodec-gzip-zstd-xz-rejected.md). The text below is retained as the sp4rk-side historical origin; its file references resolve inside this repository. Do not extend or amend this copy — update the canonical record instead.

## Context

Rotation-style logs need to append compressed records to a file that stays
decodable while it is being written: a reader must see every acknowledged
record before the writer closes, and a writer that dies before Close must
leave the file a decodable prefix rather than garbage. A codec is usable here
only if its encoder can flush the encoding of every completed `Write` to the
file without terminating the stream, and if appending to an existing file of
the same codec yields one continuous, decodable stream (gzip multi-member /
zstd multi-frame). Additionally, the open path must be link-safe and
TOCTOU-free: the existing content is inspected through the same descriptor
that is later appended through, and symlinks and non-regular files are
refused (via `safeio.OpenFileNoFollow`). The link-safety half — the refusal
of a final-component symlink — holds on both platforms: unix via
`O_NOFOLLOW` (ELOOP), Windows via `FILE_FLAG_OPEN_REPARSE_POINT` and the
post-open reparse-point classification (the same ELOOP contract). The
TOCTOU closure — inspection through the same
descriptor that is appended through — holds on both platforms.

Candidate encoder libraries: the standard library's `compress/gzip`,
`github.com/klauspost/compress/zstd`, and `github.com/ulikunitz/xz`.

## Decision

The new `appendcodec` package supports exactly three codecs:

- `CodecNone` — plain pass-through bytes; the compatibility codec: opens
  take no advisory lock and return independent handles, so concurrent
  writers append side by side exactly as they did before this package
  existed.
- `CodecGzip` — standard library `compress/gzip` (default level).
- `CodecZstd` — `github.com/klauspost/compress` **v1.20.3** (pinned direct
  dependency), encoder built with `WithEncoderConcurrency(1)` and an optional
  `WithWindowSize(1<<windowLog)` clamped to `[MinWindowLog, MaxWindowLog]`
  (klauspost `MinWindowSize` 1 KiB … `MaxWindowSize` 512 MiB).

`OpenAppend` guarantees the append contract by running the encoder's `Flush`
after every `Write` (gzip flushes the pending deflate blocks; klauspost zstd
dispatches complete non-final blocks — the frame epilogue is written only by
`Close`, which is where the footer lands), and by serializing `Write`/`Flush`
and `Close` behind a mutex so concurrent goroutines cannot interleave
records. For the compressed codecs one path has exactly one live *encoder*,
enforced: `OpenAppend` takes an exclusive advisory lock on the file for the
lifetime of its descriptor — `flock(2)` on unix; on Windows a beyond-EOF
`LockFileEx` range, because Windows region locks are mandatory for other
handles and the range therefore sits 2^63 ≈ 8 EiB into the file, where no
content byte can ever land, so rotation readers and content writes stay
unblocked. Within one process the one-encoder rule is invisible: a second
`OpenAppend` for the same path does not fail — it returns an independent,
refcounted handle whose records queue through the one live encoder (never a
second encoder), and the last handle's `Close` writes the footer and
releases the lock. Opening the live path with a different codec fails with
an error matching `ErrMagicMismatch`. `ErrLocked` covers every open that
cannot share the live stream (compressed codecs only): the usual case is
another process holding the path — records cannot be merged across process
boundaries, so the open fails instead of queueing — but a same-process open
whose path normalizes to a different registry key (symlinked parent, hardlink,
Windows 8.3 short-name alias) reaches the same error, so it is not a
cross-process-only signal. A Windows case alias is *not* such a case: the key
is lower-cased there, so case variants of one path hit one entry — see the
case-sensitive-directory caveat below. The lock dies with the descriptor (a
last Close or a crash releases it). On Windows the same-process registry
keys on the lower-cased path — correct for default (case-insensitive)
directories, where the fold prevents spurious `ErrLocked` between
case-variant aliases of one file. The known caveat: on a case-sensitive
directory (`fsutil file setCaseSensitiveInfo`, WSL interop) two case-variant
paths are distinct files that share one registry entry, so the second
`OpenAppend` queues through the first file's encoder instead of erroring —
rare configuration, accepted for now; keying the registry by file identity
(volume serial + file index via `GetFileInformationByHandle`) would fix it
and 8.3-short-name aliases together if it ever matters. `CodecNone` is
deliberately outside
this machinery: the compatibility codec takes no lock and consults no
registry — every open returns an independent plain `O_APPEND` handle, and
any number of writers, in this process or others, may append side by side
(each `write(2)` lands atomically at the end of file), preserving the
pre-appendcodec multi-writer behavior. Only the magic sniff survives:
plain bytes on a gzip/zstd file still fail with `ErrMagicMismatch`,
best-effort because nothing serializes the check.
`DetectMagic` sniffs the first bytes of a file through
`safeio.OpenFileNoFollow`: gzip magic `1f 8b`, zstd magic `28 b5 2f fd`,
text content (JSON or otherwise) → `CodecNone`, anything binary and
unrecognised → `CodecNone` plus one Warn record on the supplied
`*slog.Logger`. A file consisting of exactly the magic bytes is not
recognised as that codec — no sequential decoder can read a magic-only
head — so appending the codec onto it fails with `*MagicMismatchError`
instead of writing members no decoder can reach.

**xz is NOT included.** `github.com/ulikunitz/xz` was rejected by the
operator for the rotation wrapper: its xz writer has no usable `Flush` on the
write path — the xz container cannot emit a decodable prefix mid-stream — so
it cannot honour the append contract this package exists for. This decision
is recorded here so the rejection is not re-litigated by accident; the
`Codec` enum intentionally has no `CodecXz`, and `ParseCodec("xz")` reports
`ErrUnknownCodec`.

## Consequences

- Every record acknowledged by `OpenAppend`'s writer is decodable
  immediately — before `Close`, and after a crash that never reaches `Close`
  (the decoder recovers all flushed records and stops with a truncation
  error at the tail).
- Appends compose: reopening the same path with the detected codec and
  appending produces a valid multi-member gzip / multi-frame zstd stream.
  `OpenAppend` verifies the existing magic against the requested codec on
  the same descriptor (refuses a mismatch with `*MagicMismatchError`
  matching `ErrMagicMismatch`) instead of producing undecodable files.
- For the compressed codecs one path has exactly one live encoder, enforced
  by the advisory `OpenAppend` lock: a second encoder cannot interleave
  frames into the stream. Same-process writers share the encoder through
  refcounted queued handles; a second open that cannot share the stream —
  another process holding the lock, or a same-process path alias that misses
  the registry — fails with `ErrLocked`. Sequential reopen-after-Close (the
  rotation flow) is unaffected. `CodecNone` keeps the pre-appendcodec semantics — no lock, no
  queue: concurrent writers append side by side, each `write(2)` atomic at
  the end of file (compatibility with hosts that already fan plain JSONL
  logs out over several writers); only the best-effort magic sniff is
  retained.
- The same-process join matches by **normalized path string, not file identity**:
  the registry is keyed on that string, and a join neither re-runs the magic
  sniff nor compares the live descriptor with what the path names now. A
  rename-style rotator that overlaps a still-open writer therefore keeps
  appending into the renamed inode (which the rotator then deletes) while the
  new file at the path stays empty — silently. Close every handle on a path
  before renaming or replacing the file under it; a future identity check
  (dev/ino, volume serial + file index) would close the gap.
- Release is by `Close` only (no finalizer): a compressed-codec handle dropped
  without `Close` holds the descriptor, the advisory lock and the registry
  entry until process death. In-process the leak stays invisible — the next
  same-path `OpenAppend` silently joins the leaked stream — while every other
  process's `OpenAppend` on that path gets `ErrLocked` for the rest of this
  process's lifetime. Hosts must track handles and `defer Close`
  (orchestration's `StepDumpTracker.CloseAll` is the reference shape).
- The one-encoder guarantee rests on advisory locks being reliable: it holds
  on local filesystems and on network shares with a functioning lock
  manager. On NFS mounts without a working lock manager (classic NFSv3
  without lockd) an advisory lock may silently succeed for BOTH processes,
  and two encoders could then interleave frames — keep appendcodec logs on
  local volumes or properly locked shares.
- Appending to a crash-truncated file is NOT a recovery path: the truncated
  member/frame head never becomes decodable, so a sequential decoder stops
  there with a truncation error and never reaches the records appended after
  it — they sit in the file, unreachable. A flow that reopens a crashed file
  must recover it first (scan to the last decodable boundary and truncate
  there) or accept that post-crash appends are unreadable; no recovery helper
  ships yet.
- The codec surface is closed: adding a codec means an ADR superseding this
  one. klauspost/compress becomes a pinned direct dependency of the module
  (v1.20.3; upgrades are normal dependency maintenance, the pin records the
  version the append behaviour was verified against).
- Memory for zstd is bounded by the caller-chosen window (`windowLog`);
  `Concurrency(1)` keeps the encoder single-goroutine and deterministic.
- DetectMagic's text heuristic classifies plain/UTF-8 text as known-uncompressed
  (no warning); only binary non-magic content warns. A binary blob that
  happens to start with six printable bytes is classified as text — an
  accepted limitation for a log-file sniffer.

## Alternatives Considered

- **xz (`github.com/ulikunitz/xz`)** — rejected: no usable `Flush` on the
  write path; a rotation wrapper built on it could not make records visible
  before `Close` (operator decision; see Context).
- **Brotli, lz4** — rejected for now: no consumer demand for the rotation
  wrapper; the closed `Codec` enum keeps the surface minimal until one
  exists.
- **Detect-open-append as two separate opens (detect, then reopen)** —
  rejected: a local adversary could swap the file between the two opens
  (TOCTOU); the shipped design reads the magic from the descriptor it
  appends through.
- **Advisory lock for CodecNone too** — rejected: plain records need no
  encoder to serialize (each `write(2)` is already atomic at the end of
  file), and locking would break hosts that fan plain JSONL logs out over
  several writers — across processes the second open would fail with
  `ErrLocked` where it previously just appended. Hence the codec-scoped
  contract: locks and queues for gzip/zstd, compatibility append for none.
- **Buffer writes and flush on a timer** — rejected: the contract is that
  every acknowledged record is decodable; a timer leaves an unbounded window
  of acknowledged-but-not-decodable records before a crash.

## Related

- [`safeio`](https://github.com/v0lka/fl1nt/tree/main/safeio/) — `OpenFileNoFollow` (link-safe, non-blocking
  opens with fstat-verified regularity) used by both `DetectMagic` and
  `OpenAppend`.
