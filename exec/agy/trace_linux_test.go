//go:build linux

package agy_test

import (
	"syscall"
	"testing"
	"unsafe"
)

// watchOpens starts an inotify file-access trace on dirs and returns a
// function that reports whether any file in them, or a directory itself, was
// opened or read since the call.
func watchOpens(t *testing.T, dirs ...string) func() bool {
	t.Helper()
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatalf("inotify: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	for _, dir := range dirs {
		if _, err := syscall.InotifyAddWatch(fd, dir, syscall.IN_OPEN|syscall.IN_ACCESS); err != nil {
			t.Fatalf("inotify watch %s: %v", dir, err)
		}
	}
	return func() bool {
		buf := make([]byte, 64*(syscall.SizeofInotifyEvent+syscall.NAME_MAX+1))
		n, err := syscall.Read(fd, buf)
		if err != nil || n < syscall.SizeofInotifyEvent {
			return false
		}
		ev := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[0]))
		return ev.Mask&(syscall.IN_OPEN|syscall.IN_ACCESS) != 0
	}
}
