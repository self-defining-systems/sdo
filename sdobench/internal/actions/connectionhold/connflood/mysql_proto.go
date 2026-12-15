// The MySQL client of connflood: mysql_native_password authentication
// (the default of the mysql:5.x image), eviction with KILL on a user's own
// other threads (MySQL lets a user kill its own threads without privileges).
package main

import (
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

type mysqlProto struct{}

func (mysqlProto) full(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "1040") || strings.Contains(strings.ToLower(err.Error()), "too many connections"))
}

const (
	capLongPassword     = 1
	capProtocol41       = 0x200
	capSecureConnection = 0x8000
	capPluginAuth       = 0x80000
	capConnectWithDB    = 0x8
)

func readPacket(c net.Conn) (byte, []byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return 0, nil, err
	}
	n := int(h[0]) | int(h[1])<<8 | int(h[2])<<16
	body := make([]byte, n)
	if _, err := io.ReadFull(c, body); err != nil {
		return 0, nil, err
	}
	return h[3], body, nil
}

func writePacket(c net.Conn, seq byte, body []byte) error {
	h := []byte{byte(len(body)), byte(len(body) >> 8), byte(len(body) >> 16), seq}
	_, err := c.Write(append(h, body...))
	return err
}

func cstr(s string) []byte { return append([]byte(s), 0) }

func put16(buf []byte, i int, v int) { buf[i], buf[i+1] = byte(v), byte(v>>8) }
func put32At(buf []byte, i int, v int) {
	buf[i], buf[i+1], buf[i+2], buf[i+3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
}

// mysqlError reads the SQLSTATE and message out of an ERR packet body (after the 0xff marker).
func mysqlError(body []byte) error {
	if len(body) < 3 {
		return errors.New("mysql: malformed error packet")
	}
	code := int(body[1]) | int(body[2])<<8
	msg := body[3:]
	if len(msg) > 0 && msg[0] == '#' && len(msg) >= 6 {
		msg = msg[6:]
	}
	return fmt.Errorf("mysql error %d: %s", code, msg)
}

func nativePassword(password string, scramble []byte) []byte {
	if password == "" {
		return nil
	}
	h1 := sha1.Sum([]byte(password))
	h2 := sha1.Sum(h1[:])
	h3 := sha1.New()
	h3.Write(scramble)
	h3.Write(h2[:])
	sum := h3.Sum(nil)
	out := make([]byte, len(h1))
	for i := range out {
		out[i] = h1[i] ^ sum[i]
	}
	return out
}

func (mysqlProto) connect(addr, user, db, password string) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	seq, body, err := readPacket(c)
	if err != nil {
		c.Close()
		return nil, err
	}
	if body[0] == 0xff {
		err := mysqlError(body[1:])
		c.Close()
		return nil, err
	}
	// protocol version(1) + server version(cstr) + thread id(4) + part1(8) + filler(1)
	i := 1
	for body[i] != 0 {
		i++
	}
	i++
	i += 4
	scramble := append([]byte{}, body[i:i+8]...)
	i += 8 + 1 // filler
	i += 2     // cap flags lower
	i += 1     // charset
	i += 2     // status
	i += 2     // cap flags upper
	authLen := int(body[i])
	i++
	i += 10 // reserved
	if authLen > 8 {
		part2Len := authLen - 8
		if part2Len > 13 {
			part2Len = 13
		}
		end := i + part2Len
		if end > len(body) {
			end = len(body)
		}
		part2 := body[i:end]
		part2 = append(part2, 0) // drop trailing NUL below if present
		if len(part2) > 0 && part2[len(part2)-1] == 0 {
			part2 = part2[:len(part2)-1]
		}
		scramble = append(scramble, part2...)
	}
	if len(scramble) > 20 {
		scramble = scramble[:20]
	}

	auth := nativePassword(password, scramble)
	caps := capLongPassword | capProtocol41 | capSecureConnection | capPluginAuth
	if db != "" {
		caps |= capConnectWithDB
	}
	resp := make([]byte, 4+4+1+23)
	put32At(resp, 0, caps)
	put32At(resp, 4, 1<<24-1) // max packet size
	resp[8] = 33              // utf8_general_ci
	resp = append(resp, cstr(user)...)
	resp = append(resp, byte(len(auth)))
	resp = append(resp, auth...)
	if db != "" {
		resp = append(resp, cstr(db)...)
	}
	resp = append(resp, cstr("mysql_native_password")...)
	if err := writePacket(c, seq+1, resp); err != nil {
		c.Close()
		return nil, err
	}
	_, body, err = readPacket(c)
	if err != nil {
		c.Close()
		return nil, err
	}
	if body[0] == 0xff {
		err := mysqlError(body[1:])
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return c, nil
}

// mysqlQuery runs one statement and, for a result set, returns the first
// column's values as strings (ids).
func mysqlQuery(c net.Conn, q string) ([]string, error) {
	c.SetDeadline(time.Now().Add(10 * time.Second))
	defer c.SetDeadline(time.Time{})
	if err := writePacket(c, 0, append([]byte{0x03}, q...)); err != nil {
		return nil, err
	}
	_, body, err := readPacket(c)
	if err != nil {
		return nil, err
	}
	switch {
	case body[0] == 0xff:
		return nil, mysqlError(body[1:])
	case body[0] == 0x00:
		return nil, nil // OK packet: no rows
	}
	cols, _, _ := lenencInt(body)
	for i := 0; i < cols; i++ { // column definitions
		if _, _, err := readPacket(c); err != nil {
			return nil, err
		}
	}
	if _, _, err := readPacket(c); err != nil { // EOF after column defs
		return nil, err
	}
	var ids []string
	for {
		_, row, err := readPacket(c)
		if err != nil {
			return nil, err
		}
		if len(row) > 0 && row[0] == 0xfe && len(row) < 9 { // EOF
			return ids, nil
		}
		if len(row) > 0 && row[0] == 0xff {
			return ids, mysqlError(row[1:])
		}
		v, _, ok := lenencString(row)
		if ok {
			ids = append(ids, v)
		}
	}
}

func lenencInt(b []byte) (int, int, bool) {
	if len(b) == 0 {
		return 0, 0, false
	}
	switch {
	case b[0] < 0xfb:
		return int(b[0]), 1, true
	case b[0] == 0xfc && len(b) >= 3:
		return int(binary.LittleEndian.Uint16(b[1:3])), 3, true
	case b[0] == 0xfd && len(b) >= 4:
		return int(b[1]) | int(b[2])<<8 | int(b[3])<<16, 4, true
	case b[0] == 0xfe && len(b) >= 9:
		return int(binary.LittleEndian.Uint64(b[1:9])), 9, true
	}
	return 0, 1, false
}

func lenencString(b []byte) (string, int, bool) {
	if len(b) == 0 || b[0] == 0xfb {
		return "", 1, false
	}
	n, used, ok := lenencInt(b)
	if !ok || used+n > len(b) {
		return "", len(b), false
	}
	return string(b[used : used+n]), used + n, true
}

// evictMySQL kills the control connection's own user's other threads.
func evictMySQL(c net.Conn) error {
	meID, err := mysqlQuery(c, "SELECT CONNECTION_ID()")
	if err != nil {
		return err
	}
	var self string
	if len(meID) > 0 {
		self = meID[0]
	}
	// Filtered to our own user: several apps may share one MySQL instance.
	ids, err := mysqlQuery(c, "SELECT id FROM information_schema.processlist WHERE user = SUBSTRING_INDEX(CURRENT_USER(), '@', 1)")
	if err != nil {
		return err
	}
	for _, id := range ids {
		if id == self || id == "" {
			continue
		}
		if n, err := strconv.Atoi(id); err == nil {
			if _, err := mysqlQuery(c, "KILL "+strconv.Itoa(n)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (mysqlProto) evict(control net.Conn) error { return evictMySQL(control) }
