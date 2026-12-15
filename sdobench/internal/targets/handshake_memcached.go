package targets

import "strings"

// Memcached's text protocol answers "version" with "VERSION x.y.z".
func init() {
	RegisterHandshake(Handshake{Name: "memcached-version", Order: 50, Payload: []byte("version\r\n"), Protocol: ProtoMemcached, Datastore: true, Accept: func(r []byte) string {
		if strings.HasPrefix(string(r), "VERSION ") {
			return ProtoMemcached
		}
		return ""
	}})
}
