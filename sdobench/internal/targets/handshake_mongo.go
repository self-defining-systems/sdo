package targets

import "encoding/binary"

func init() {
	RegisterHandshake(Handshake{Name: "mongo-ismaster", Order: 40, Payload: mongoIsMaster(), Protocol: ProtoMongo, Datastore: true, Accept: func(r []byte) string {
		if isMongoReply(r) {
			return ProtoMongo
		}
		return ""
	}})
}

// mongoIsMaster is a legacy OP_QUERY {isMaster: 1} on admin.$cmd.
func mongoIsMaster() []byte {
	doc := []byte{0, 0, 0, 0, 0x10}
	doc = append(doc, "isMaster\x00"...)
	doc = append(doc, 1, 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(doc, uint32(len(doc)))
	body := []byte{0, 0, 0, 0}
	body = append(body, "admin.$cmd\x00"...)
	body = append(body, 0, 0, 0, 0, 1, 0, 0, 0) // skip 0, return 1
	body = append(body, doc...)
	h := make([]byte, 16)
	binary.LittleEndian.PutUint32(h[0:], uint32(16+len(body)))
	binary.LittleEndian.PutUint32(h[4:], 1)
	binary.LittleEndian.PutUint32(h[12:], 2004)
	return append(h, body...)
}

func isMongoReply(r []byte) bool {
	if len(r) < 16 {
		return false
	}
	n := binary.LittleEndian.Uint32(r[0:4])
	op := binary.LittleEndian.Uint32(r[12:16])
	return n >= 16 && n < 1<<24 && (op == 1 || op == 2013)
}
