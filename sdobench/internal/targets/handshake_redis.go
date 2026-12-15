package targets

import "strings"

func init() {
	RegisterHandshake(Handshake{Name: "redis-ping", Order: 30, Payload: []byte("PING\r\n"), Protocol: ProtoRedis, Datastore: true, Accept: func(r []byte) string {
		if isRedisReply(r) {
			return ProtoRedis
		}
		return ""
	}})
}

func isRedisReply(r []byte) bool {
	s := string(r)
	if strings.HasPrefix(s, "+PONG") {
		return true
	}
	for _, p := range []string{"-NOAUTH", "-ERR", "-DENIED", "-WRONGPASS", "-LOADING"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
