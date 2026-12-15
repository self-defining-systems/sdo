package targets

import "encoding/binary"

// Postgres SSLRequest: length 8, code 80877103. The server answers 'S' or 'N'.
var sslRequest = []byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f}

func init() {
	RegisterHandshake(Handshake{Name: "postgres-sslrequest", Order: 20, Payload: sslRequest, Protocol: ProtoPostgres, Datastore: true, Accept: func(r []byte) string {
		if isPostgresReply(r) {
			return ProtoPostgres
		}
		return ""
	}})
}

func isPostgresReply(r []byte) bool {
	if len(r) == 1 {
		return r[0] == 'S' || r[0] == 'N'
	}
	// ErrorResponse: 'E' + int32 length covering the length field and the body.
	return len(r) > 5 && r[0] == 'E' && int(binary.BigEndian.Uint32(r[1:5])) == len(r)-1
}
