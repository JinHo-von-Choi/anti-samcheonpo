//go:build linux

package live

import (
	"net"
	"os"
)

// samePeerUser reports whether the process on the other end of a unix
// connection runs as this daemon's user.
func samePeerUser(c net.Conn) bool {
	uid, _, ok := linuxPeer(c)
	return ok && uid == os.Getuid()
}
