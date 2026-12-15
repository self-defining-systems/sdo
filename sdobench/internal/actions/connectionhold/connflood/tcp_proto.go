// The tcp client of connflood: a plain TCP connection with no handshake, for a
// server that speaks no protocol the helper knows (a Thrift or gRPC service, a
// memcached). Each connection is held open and idle; the server is "full" when
// it stops accepting (a refusal or a connect that times out). Nothing can be
// evicted, so evict is a no-op.
package main

import (
	"net"
	"time"
)

type tcpProto struct{}

func (tcpProto) connect(addr, _, _, _ string) (net.Conn, error) {
	return net.DialTimeout("tcp", addr, 3*time.Second)
}

func (tcpProto) evict(net.Conn) error { return nil }

// full: any failure to open another connection means the server no longer
// accepts them (refused, reset, or the accept queue full and the connect timed out).
func (tcpProto) full(err error) bool { return err != nil }
