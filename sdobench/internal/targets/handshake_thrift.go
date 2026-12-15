package targets

// Thrift is not classified yet: a Thrift server never speaks first, and every
// payload is a call to a named method, so an unknown server stays silent or
// closes the connection. A plugin could send a framed binary-protocol call to
// a method that does not exist (for example "sdobench_probe", seqid 1) and
// accept a reply that is a framed message of type EXCEPTION (3) with the same
// seqid: that is a TApplicationException "Invalid method name", which every
// Thrift server sends. Buffered (unframed) servers need the same call without
// the 4-byte frame length. Until then Thrift ports are classified "tcp".
