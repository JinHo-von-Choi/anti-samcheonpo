//go:build !linux

package live

import "net"

// hookPeerPID is not implemented outside Linux, where process ownership is not
// scanned either.
func hookPeerPID(net.Conn) int { return 0 }

func linuxPeer(net.Conn) (int, int, bool) { return 0, 0, false }

func ownedSocketDirectory(string) bool { return false }

func ownedControlFile(string) bool { return false }

func trustedDirectoryTree(string, bool) bool { return false }
