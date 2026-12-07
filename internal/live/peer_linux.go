//go:build linux

package live

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
)

// hookPeerPID returns the process on the other end of a unix socket (0: unknown).
func hookPeerPID(c net.Conn) int {
	_, pid, _ := linuxPeer(c)
	return pid
}

func linuxPeer(c net.Conn) (uid, pid int, ok bool) {
	u, ok := c.(*net.UnixConn)
	if !ok {
		return 0, 0, false
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return 0, 0, false
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || credErr != nil || cred == nil {
		return 0, 0, false
	}
	return int(cred.Uid), int(cred.Pid), true
}

func ownedSocketDirectory(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&022 != 0 {
		return false
	}
	return fileUID(fi) == os.Getuid()
}

func fileUID(fi os.FileInfo) int {
	if info, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(info.Uid)
	}
	return -1
}

func ownedControlFile(path string) bool {
	fi, err := os.Lstat(path)
	return os.IsNotExist(err) ||
		err == nil && fi.Mode().IsRegular() && fileUID(fi) == os.Getuid() && fi.Mode().Perm()&022 == 0
}

func trustedDirectoryTree(path string, ownLeaf bool) bool {
	for {
		fi, err := os.Lstat(path)
		if err != nil || !fi.IsDir() {
			return false
		}
		uid := fileUID(fi)
		if (uid != 0 || ownLeaf) && uid != os.Getuid() {
			return false
		}
		// A trusted sticky parent permits shared writes without permitting
		// the agent to replace another account's directory entry.
		if fi.Mode().Perm()&022 != 0 && fi.Mode()&os.ModeSticky == 0 {
			return false
		}
		if parent := filepath.Dir(path); parent != path {
			path, ownLeaf = parent, false
		} else {
			return true
		}
	}
}
