//go:build linux

package live

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestIsolatedChannelRejectsPeerWithDifferentKernelUID(t *testing.T) {
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{agent: &AgentChannel{UID: os.Getuid() + 1}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.acceptConnections(ln, true)
	}()
	defer func() {
		ln.Close()
		<-done
		d.serving.Wait()
	}()
	c, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(c).Encode(Request{V: ProtocolVersion, Event: "Ping"}); err != nil {
		// The listener can close the connection before the request is sent.
		return
	}
	var response Response
	if err := json.NewDecoder(c).Decode(&response); err == nil {
		t.Fatalf("unapproved peer received a reply: %+v", response)
	}
}
