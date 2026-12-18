package live

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

func pingDaemon(t testing.TB, d *Daemon, request []byte) {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	go d.serve(server)
	if _, err := client.Write(request); err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.NewDecoder(client).Decode(&resp); err != nil || resp.Text != "pong" || resp.Error != "" {
		t.Fatalf("ping response %+v, err %v", resp, err)
	}
}

func pingRequest(n int) []byte {
	return []byte(`{"v":1,"payload":"` + strings.Repeat("x", n) + `","event":"Ping"}` + "\n")
}

func TestDaemonReadsEventAfterLargePayload(t *testing.T) {
	d := &Daemon{}
	pingDaemon(t, d, pingRequest((1<<20)+100))
	pingDaemon(t, d, pingRequest(1))
}

func BenchmarkDaemonPing(b *testing.B) {
	d := &Daemon{}
	for _, tc := range []struct {
		name string
		size int
	}{{"short", 256}, {"large", 128 << 10}, {"long", 768 << 10}} {
		b.Run(tc.name, func(b *testing.B) {
			req := pingRequest(tc.size)
			b.ReportAllocs()
			for b.Loop() {
				pingDaemon(b, d, req)
			}
		})
	}
}
