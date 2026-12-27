package ovpn

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

func TestServiceSessionExitClosesChannelsWithoutPanic(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	served := make(chan struct{})
	go func() {
		defer close(served)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var job serviceproto.Job
		if err := json.NewDecoder(conn).Decode(&job); err != nil {
			return
		}
		// Closing the service connection makes the GUI side finish the
		// session; before the done channel was initialized this panicked
		// with "close of nil channel" and killed the whole app on
		// Disconnect.
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	_, err = Start(ctx, Spec{
		Config: "client\ndev tun\n",
		Helper: HelperInfo{
			ServiceAddr:  ln.Addr().String(),
			ServiceToken: "test-token",
		},
	})
	if err == nil {
		t.Fatal("Start succeeded without a management interface")
	}
	<-served
}
