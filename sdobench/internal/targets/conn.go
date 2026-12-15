package targets

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// conn is an established TCP connection seen in a pod's network namespace.
type conn struct {
	LocalIP, RemoteIP     string
	LocalPort, RemotePort int
}

// parseProcNetTCP parses the concatenated content of /proc/net/tcp and
// /proc/net/tcp6. It returns established outgoing connections (local port is
// not a listening port of the same namespace) and the set of listening ports.
func parseProcNetTCP(out string) (conns []conn, listening map[int]bool) {
	listening = map[int]bool{}
	type row struct {
		c     conn
		state string
	}
	var rows []row
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[0] == "sl" {
			continue
		}
		lip, lp, err1 := parseHexAddr(f[1])
		rip, rp, err2 := parseHexAddr(f[2])
		if err1 != nil || err2 != nil {
			continue
		}
		rows = append(rows, row{conn{lip, rip, lp, rp}, f[3]})
		if f[3] == "0A" {
			listening[lp] = true
		}
	}
	for _, r := range rows {
		if r.state == "01" && !listening[r.c.LocalPort] {
			conns = append(conns, r.c)
		}
	}
	return conns, listening
}

// parseHexAddr parses "0100007F:1F90" (IPv4) or a 32-digit IPv6 form.
func parseHexAddr(s string) (string, int, error) {
	i := strings.IndexByte(s, ':')
	if i < 0 {
		return "", 0, fmt.Errorf("bad address %q", s)
	}
	port, err := strconv.ParseUint(s[i+1:], 16, 16)
	if err != nil {
		return "", 0, err
	}
	h := s[:i]
	var b []byte
	switch len(h) {
	case 8, 32:
		for j := 0; j < len(h); j += 8 {
			w, err := strconv.ParseUint(h[j:j+8], 16, 32)
			if err != nil {
				return "", 0, err
			}
			// each 32-bit word is little endian
			b = append(b, byte(w), byte(w>>8), byte(w>>16), byte(w>>24))
		}
	default:
		return "", 0, fmt.Errorf("bad address %q", s)
	}
	ip := net.IP(b)
	if len(b) == 16 {
		if v4 := ip.To4(); v4 != nil {
			ip = v4
		}
	}
	return ip.String(), int(port), nil
}
