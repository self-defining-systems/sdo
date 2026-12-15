// Command connflood (built by the connection-hold action) holds idle
// connections to a dependency open until the server runs out of connection
// slots, as a misbehaving client leaking connections would. It is a
// standalone static helper that sdobench copies into a kind node and runs
// inside the dependency pod's network namespace, so nothing is created in the
// app namespace. Stdlib only. One file per protocol: postgres_proto.go,
// mysql_proto.go, redis_proto.go, tcp_proto.go (no handshake), each giving a
// protocol value below.
package main

import (
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// appName marks our own connections so eviction leaves them alone.
const appName = "sdobench-connflood"

// protocol is one dependency wire protocol's client.
type protocol interface {
	// connect opens one authenticated, idle connection.
	connect(addr, user, db, password string) (net.Conn, error)
	// evict ends every other client's session reachable from this control
	// connection (opened the same way as connect). full reports a connection
	// refusal that means "the server is out of slots" (vs. any other error).
	evict(control net.Conn) error
	full(err error) bool
}

func protocolFor(name string) protocol {
	switch name {
	case "postgres":
		return postgresProto{}
	case "mysql":
		return mysqlProto{}
	case "redis":
		return redisProto{}
	case "tcp":
		return tcpProto{}
	}
	fmt.Println("connflood: unknown protocol", name)
	os.Exit(2)
	return nil
}

func main() {
	proto := flag.String("protocol", "postgres", "postgres, mysql, redis or tcp")
	addr := flag.String("addr", "127.0.0.1:5432", "dependency address")
	user := flag.String("user", "", "user (mysql, postgres)")
	db := flag.String("db", "", "database (mysql, postgres; redis: database number)")
	max := flag.Int("max", 0, "connections to hold (0: until the server refuses)")
	evict := flag.Bool("evict", true, "also end other clients' sessions so their pools must reconnect into a full server")
	ttl := flag.Duration("ttl", 30*time.Minute, "exit after this long even if never undone")
	flag.Parse()
	password := os.Getenv("PGPASSWORD")
	if password == "" {
		password = os.Getenv("CONNFLOOD_PASSWORD")
	}
	p := protocolFor(*proto)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	deadline := time.After(*ttl)

	var held atomic.Int64
	var mu sync.Mutex
	var conns []net.Conn
	closeAll := func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	}
	defer closeAll()

	var control net.Conn
	lastEvict := time.Now()
	lastLog := time.Now()
	// Poll fast: when the app frees a slot we must take it before the app's pool reconnects.
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-deadline:
			return
		case <-tick.C:
		}
		if *evict && control == nil {
			// Opened before the server fills up: a full server would refuse it.
			control, _ = p.connect(*addr, *user, *db, password)
		}
		full := false
		for *max == 0 || int(held.Load()) < *max {
			c, err := p.connect(*addr, *user, *db, password)
			if err != nil {
				full = p.full(err)
				if !full && time.Since(lastLog) > 5*time.Second {
					fmt.Println("connect:", err)
				}
				break
			}
			held.Add(1)
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			go func() { // a reader notices when the server drops us
				io.Copy(io.Discard, c)
				c.Close()
				held.Add(-1)
			}()
		}
		if *evict && full && time.Since(lastEvict) > 2*time.Second {
			lastEvict = time.Now()
			if control != nil {
				if err := p.evict(control); err != nil {
					control.Close()
					control = nil
				}
			}
		}
		if time.Since(lastLog) > 5*time.Second {
			lastLog = time.Now()
			fmt.Printf("%s held=%d full=%v\n", time.Now().Format(time.RFC3339), held.Load(), full)
		}
	}
}
