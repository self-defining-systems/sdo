// The postgres client of connflood: trust, cleartext and SCRAM-SHA-256 auth,
// eviction with pg_terminate_backend.
package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

type postgresProto struct{}

func (postgresProto) full(err error) bool {
	return err != nil && strings.Contains(err.Error(), "53300")
}

func (postgresProto) evict(control net.Conn) error {
	return pgSimpleQuery(control, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE backend_type='client backend' AND application_name <> '`+appName+`' AND pid <> pg_backend_pid()`)
}

func put32(b *bytes.Buffer, v int) { binary.Write(b, binary.BigEndian, int32(v)) }

func pgMsg(typ byte, body []byte) []byte {
	var b bytes.Buffer
	b.WriteByte(typ)
	put32(&b, len(body)+4)
	b.Write(body)
	return b.Bytes()
}

func pgReadMsg(c net.Conn) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint32(h[1:])) - 4
	if n < 0 || n > 1<<20 {
		return 0, nil, errors.New("bad message length")
	}
	body := make([]byte, n)
	_, err := io.ReadFull(c, body)
	return h[0], body, err
}

// pgError renders an ErrorResponse, always including the SQLSTATE code.
func pgError(body []byte) error {
	var code, text string
	for _, f := range bytes.Split(body, []byte{0}) {
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case 'C':
			code = string(f[1:])
		case 'M':
			text = string(f[1:])
		}
	}
	return fmt.Errorf("postgres error %s: %s", code, text)
}

// connect opens a connection and completes authentication.
func (postgresProto) connect(addr, user, db, password string) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	var body bytes.Buffer
	put32(&body, 196608)
	for _, kv := range [][2]string{{"user", user}, {"database", db}, {"application_name", appName}} {
		body.WriteString(kv[0] + "\x00" + kv[1] + "\x00")
	}
	body.WriteByte(0)
	var start bytes.Buffer
	put32(&start, body.Len()+4)
	start.Write(body.Bytes())
	if _, err := c.Write(start.Bytes()); err != nil {
		c.Close()
		return nil, err
	}
	var sc *scram
	for {
		typ, b, err := pgReadMsg(c)
		if err != nil {
			c.Close()
			return nil, err
		}
		switch typ {
		case 'E':
			c.Close()
			return nil, pgError(b)
		case 'Z':
			c.SetDeadline(time.Time{})
			return c, nil
		case 'R':
			code := int(binary.BigEndian.Uint32(b))
			switch code {
			case 0: // ok
			case 3:
				_, err = c.Write(pgMsg('p', append([]byte(password), 0)))
			case 10:
				sc = newScram(password)
				first := sc.first()
				var m bytes.Buffer
				m.WriteString("SCRAM-SHA-256\x00")
				put32(&m, len(first))
				m.WriteString(first)
				_, err = c.Write(pgMsg('p', m.Bytes()))
			case 11:
				if sc == nil {
					err = errors.New("unexpected SASL continue")
					break
				}
				var final string
				if final, err = sc.final(string(b[4:])); err == nil {
					_, err = c.Write(pgMsg('p', []byte(final)))
				}
			case 12:
			default:
				err = fmt.Errorf("unsupported auth method %d", code)
			}
			if err != nil {
				c.Close()
				return nil, err
			}
		}
	}
}

func pgSimpleQuery(c net.Conn, q string) error {
	c.SetDeadline(time.Now().Add(10 * time.Second))
	defer c.SetDeadline(time.Time{})
	if _, err := c.Write(pgMsg('Q', append([]byte(q), 0))); err != nil {
		return err
	}
	for {
		typ, b, err := pgReadMsg(c)
		if err != nil {
			return err
		}
		switch typ {
		case 'E':
			return pgError(b)
		case 'Z':
			return nil
		}
	}
}

type scram struct {
	password, nonce, firstBare, serverFirst, clientFinalNoProof string
	salted                                                      []byte
}

func newScram(password string) *scram {
	n := make([]byte, 18)
	rand.Read(n)
	return &scram{password: password, nonce: base64.StdEncoding.EncodeToString(n)}
}

func (s *scram) first() string {
	s.firstBare = "n=,r=" + s.nonce
	return "n,," + s.firstBare
}

func hm(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func (s *scram) final(serverFirst string) (string, error) {
	attrs := map[string]string{}
	for _, p := range strings.Split(serverFirst, ",") {
		if len(p) > 2 && p[1] == '=' {
			attrs[p[:1]] = p[2:]
		}
	}
	salt, err := base64.StdEncoding.DecodeString(attrs["s"])
	iter, err2 := strconv.Atoi(attrs["i"])
	if err != nil || err2 != nil || !strings.HasPrefix(attrs["r"], s.nonce) {
		return "", errors.New("bad SCRAM server-first message")
	}
	salted, err := pbkdf2.Key(sha256.New, s.password, salt, iter, 32)
	if err != nil {
		return "", err
	}
	clientKey := hm(salted, "Client Key")
	stored := sha256.Sum256(clientKey)
	noProof := "c=biws,r=" + attrs["r"]
	sig := hm(stored[:], s.firstBare+","+serverFirst+","+noProof)
	proof := make([]byte, len(clientKey))
	for i := range proof {
		proof[i] = clientKey[i] ^ sig[i]
	}
	return noProof + ",p=" + base64.StdEncoding.EncodeToString(proof), nil
}
