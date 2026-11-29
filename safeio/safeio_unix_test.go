//go:build unix

package safeio

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestReadFile_RefusesFifoWithoutBlocking is the core regression guard: a FIFO
// at a read path must be refused promptly, never awaited. Before the
// O_NONBLOCK+fstat open, a read-open of a FIFO blocks inside open(2) until a
// writer appears — uninterruptible — and hangs the caller forever. A watchdog
// turns a regression into a test failure instead of a hung CI job.
func TestReadFile_RefusesFifoWithoutBlocking(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := ReadFile(fifo)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("ReadFile(FIFO) succeeded, want a non-regular refusal")
		}
		if !errors.Is(err, ErrNotRegular) || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("ReadFile(FIFO) err = %v, want ErrNotRegular", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ReadFile hung on a FIFO (blocking open)")
	}
}

// TestOpen_RefusesCharacterDevice proves the guard also covers a device node:
// the O_NONBLOCK open succeeds, and only the post-open fstat refuses it.
func TestOpen_RefusesCharacterDevice(t *testing.T) {
	if _, err := os.Stat("/dev/null"); err != nil {
		t.Skip("/dev/null unavailable")
	}
	f, err := Open("/dev/null")
	if err == nil {
		_ = f.Close()
		t.Fatal("Open(/dev/null) succeeded, want a non-regular refusal")
	}
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("Open(/dev/null) err = %v, want ErrNotRegular", err)
	}
}

// TestOpenFileNoFollow_AppendCreateDoesNotWriteThroughLink pins the
// write-open shape the append codec uses: O_RDWR|O_CREATE|O_APPEND against a
// planted symlink must refuse, and the link's target must keep its exact
// bytes — write_unix_test.go pins the refusal itself; this one pins that
// nothing reached the victim through the refused open.
func TestOpenFileNoFollow_AppendCreateDoesNotWriteThroughLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "victim")
	if err := os.WriteFile(target, []byte("original"), 0o644); err != nil {
		t.Fatalf("seed victim: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("plant symlink: %v", err)
	}

	f, err := OpenFileNoFollow(link, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err == nil {
		_ = f.Close()
		t.Fatal("append-create open followed a final symlink, want an ELOOP refusal")
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("OpenFileNoFollow err = %v, want a *fs.PathError wrapping syscall.ELOOP", err)
	}

	data, rerr := os.ReadFile(target)
	if rerr != nil || string(data) != "original" {
		t.Fatalf("victim was written through the link: %q, %v", data, rerr)
	}
}

// TestOpenFileNoFollow_CreateRefusesDanglingLinkWithoutCreatingTarget pins
// that O_CREATE against a DANGLING symlink refuses and leaves the link's
// target uncreated — an O_NOFOLLOW open must never materialize the
// destination.
func TestOpenFileNoFollow_CreateRefusesDanglingLinkWithoutCreatingTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "victim")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("plant symlink: %v", err)
	}

	f, err := OpenFileNoFollow(link, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err == nil {
		_ = f.Close()
		t.Fatal("create open followed a dangling symlink, want an ELOOP refusal")
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("OpenFileNoFollow err = %v, want a *fs.PathError wrapping syscall.ELOOP", err)
	}
	if _, serr := os.Stat(target); !os.IsNotExist(serr) {
		t.Fatalf("dangling link's target must stay uncreated: %v", serr)
	}
}

// TestIsRegular_FifoDoesNotBlock mirrors the same guarantee through IsRegular.
func TestIsRegular_FifoDoesNotBlock(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	done := make(chan bool, 1)
	go func() {
		ok, err := IsRegular(fifo)
		done <- ok && err == nil
	}()
	select {
	case regular := <-done:
		if regular {
			t.Fatal("IsRegular(FIFO) = true, want false")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("IsRegular hung on a FIFO (blocking open)")
	}
}

// TestOpenFile_RefusesFifoWithoutBlocking proves a write-open of a FIFO is
// refused promptly even with no reader: a FIFO open(W) with no reader blocks
// inside open(2) until a reader appears, so before the O_NONBLOCK+fstat guard
// this hung the caller forever. With O_NONBLOCK the open fails fast (ENXIO),
// and the watchdog turns any regression into a failure rather than a hung job.
func TestOpenFile_RefusesFifoWithoutBlocking(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		f, err := OpenFile(fifo, os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("OpenFile(FIFO, O_WRONLY) succeeded, want a refusal")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("OpenFile hung on a FIFO (blocking write-open)")
	}
}

// TestOpenFile_RefusesFifoViaFstat forces the post-open guard: with a reader
// already holding the FIFO, the O_NONBLOCK write-open succeeds, so only the
// fstat on the open descriptor can refuse it — the property a plain Stat→Open
// pair cannot provide against a racing swap.
func TestOpenFile_RefusesFifoViaFstat(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	// Hold the read end without blocking (a blocking read-open of a FIFO waits
	// for a writer), so the subsequent write-open has a reader and returns.
	reader, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer func() { _ = reader.Close() }()

	f, err := OpenFile(fifo, os.O_WRONLY, 0o644)
	if err == nil {
		_ = f.Close()
		t.Fatal("OpenFile(FIFO, O_WRONLY) with a reader succeeded, want a non-regular refusal")
	}
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("OpenFile(FIFO) err = %v, want errors.Is(err, ErrNotRegular)", err)
	}
	if !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("OpenFile(FIFO) err = %v, want it to mention a non-regular file", err)
	}
}

// TestReadFileNoFollow_RefusesSymlinkAndReadsRegular pins the read-side
// no-follow contract: a final-component symlink is refused at the open
// (kernel-side, no Lstat→ReadFile swap window), a regular file reads with the
// same error contract as ReadFile, and a missing file still reports
// fs.ErrNotExist.
func TestReadFileNoFollow_RefusesSymlinkAndReadsRegular(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	if err := os.WriteFile(target, []byte("payload"), 0o644); err != nil {
		t.Fatalf("seed real file: %v", err)
	}
	link := filepath.Join(dir, "tool-link.png")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("plant symlink: %v", err)
	}

	data, err := ReadFileNoFollow(link)
	if err == nil {
		t.Fatalf("ReadFileNoFollow followed a final symlink, got %d bytes", len(data))
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("ReadFileNoFollow err = %v, want a refusal wrapping syscall.ELOOP", err)
	}

	got, err := ReadFileNoFollow(target)
	if err != nil || string(got) != "payload" {
		t.Fatalf("regular file read = %q, %v, want \"payload\", nil", got, err)
	}

	if _, err := ReadFileNoFollow(filepath.Join(dir, "absent")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file err = %v, want fs.ErrNotExist", err)
	}
}
