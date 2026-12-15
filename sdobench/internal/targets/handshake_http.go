package targets

// An HTTP request last: any probe whose reply starts with "HTTP/" is HTTP
// (classify checks that for every reply), this one just makes an HTTP server
// answer.
func init() {
	RegisterHandshake(Handshake{Name: "http-get", Order: 90, Payload: []byte("GET / HTTP/1.0\r\n\r\n"), Protocol: ProtoHTTP,
		Accept: func([]byte) string { return "" }})
}
