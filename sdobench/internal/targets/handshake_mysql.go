package targets

// MySQL speaks first: a greeting with protocol version 10.
func init() {
	RegisterHandshake(Handshake{Name: "passive", Order: 10, Protocol: ProtoMySQL, Datastore: true, Accept: func(r []byte) string {
		if isMySQLGreeting(r) {
			return ProtoMySQL
		}
		return ""
	}})
}

func isMySQLGreeting(r []byte) bool {
	// 3-byte length, sequence 0, protocol version 10, NUL-terminated printable version.
	if len(r) < 8 || r[3] != 0 || r[4] != 10 {
		return false
	}
	for _, c := range r[5:] {
		if c == 0 {
			return true
		}
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return false
}
