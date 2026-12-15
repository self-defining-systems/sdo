package targets

import (
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Protocol names returned by handshakes.
const (
	ProtoPostgres  = "postgres"
	ProtoRedis     = "redis"
	ProtoMySQL     = "mysql"
	ProtoMongo     = "mongo"
	ProtoMemcached = "memcached"
	ProtoHTTP      = "http"
	ProtoTCP       = "tcp"
)

// Handshake is one dependency-kind plugin: a payload sent to an unknown port
// and a test of the reply. Handshakes run in Order; the first that recognises
// a reply names the protocol. Each lives in its own file (handshake_*.go) and
// registers itself from init().
type Handshake struct {
	Name  string
	Order int
	// Payload is sent after connecting; nil waits for the server to speak first.
	Payload []byte
	// Accept returns the protocol for a reply, or "".
	Accept func(reply []byte) string
	// Protocol is what Accept returns; Datastore marks it as a data store (its
	// port is a dependency even when no link to it was seen).
	Protocol  string
	Datastore bool
}

var handshakes []Handshake

// RegisterHandshake adds a handshake plugin.
func RegisterHandshake(h Handshake) {
	for _, x := range handshakes {
		if x.Name == h.Name {
			panic("targets: duplicate handshake " + h.Name)
		}
	}
	handshakes = append(handshakes, h)
	sort.SliceStable(handshakes, func(i, j int) bool { return handshakes[i].Order < handshakes[j].Order })
}

// Handshakes returns the registered handshakes in order.
func Handshakes() []Handshake { return append([]Handshake(nil), handshakes...) }

func isDatastore(proto string) bool {
	for _, h := range handshakes {
		if h.Protocol == proto && h.Datastore {
			return true
		}
	}
	return false
}

func isHTTPReply(r []byte) bool { return strings.HasPrefix(string(r), "HTTP/") }

// classify runs the sequence of handshakes against one address through
// send(payload) and returns the first protocol recognised, plus the
// handshake name and the reply bytes (hex) as evidence. send returns an error
// when the connection cannot be made.
func classify(send func(payload []byte) ([]byte, error)) (proto, via, replyHex string, err error) {
	connected := false
	for _, p := range handshakes {
		reply, e := send(p.Payload)
		if e != nil {
			if !connected {
				return "", "", "", e
			}
			continue
		}
		connected = true
		if len(reply) == 0 {
			continue
		}
		if isHTTPReply(reply) {
			return ProtoHTTP, p.Name, hexPrefix(reply), nil
		}
		if pr := p.Accept(reply); pr != "" {
			return pr, p.Name, hexPrefix(reply), nil
		}
	}
	return ProtoTCP, "no-known-handshake", "", nil
}

func hexPrefix(b []byte) string {
	if len(b) > 24 {
		b = b[:24]
	}
	return hex.EncodeToString(b)
}

// nodeSender returns a send function that connects from the node's own
// network namespace (bash /dev/tcp) to ip:port, writes the payload and reads
// one chunk of reply, printed by od as hex.
func nodeSender(ctx context.Context, e env.Env, node, ip string, port int) func([]byte) ([]byte, error) {
	const script = `exec 3<>/dev/tcp/$1/$2 || exit 3; [ -n "$3" ] && printf '%b' "$3" >&3; timeout 1 dd bs=256 count=1 <&3 2>/dev/null | od -An -v -tx1`
	return func(payload []byte) ([]byte, error) {
		var esc strings.Builder
		for _, b := range payload {
			fmt.Fprintf(&esc, `\x%02x`, b)
		}
		out, err := e.NodeExec(ctx, node, "timeout", "5", "bash", "-c", script, "probe", ip, fmt.Sprint(port), esc.String())
		if err != nil {
			return nil, err
		}
		return parseHexDump(string(out)), nil
	}
}

func parseHexDump(s string) []byte {
	var b []byte
	for _, f := range strings.Fields(s) {
		v, err := hex.DecodeString(f)
		if err != nil || len(v) != 1 {
			return b
		}
		b = append(b, v[0])
	}
	return b
}
