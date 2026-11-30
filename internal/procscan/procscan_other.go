//go:build !linux

package procscan

import "time"

// Leftover is not implemented outside Linux: it reports nothing.
func Leftover(root string, windows []Window, exclude map[int]bool, host int, deadline time.Time) []Proc {
	return nil
}

// HostPID is not implemented outside Linux: it reports nothing.
func HostPID(hook int) int { return 0 }

// StartOf is not implemented outside Linux: the start is unknown.
func StartOf(pid int) (int64, bool) { return 0, false }

// Gone is not implemented outside Linux: a process is never known to have
// ended.
func Gone(pid int, start int64) bool { return false }
