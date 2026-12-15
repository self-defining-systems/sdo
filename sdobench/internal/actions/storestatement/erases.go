package storestatement

import (
	"regexp"
	"slices"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// Erases reports whether running statement later against a key-value store
// (memcached, redis) can erase a key that the statement check reads: it names
// the erasing command. A key the same statement sets again afterwards is not
// erased. A check that reads no key (`echo 1`) is never affected; one whose
// keys are built at run time may read any key. Other protocols: no.
//
// `fault lint` uses it: Undo runs the restoring statement only while the check
// holds, so a later step that erases what an earlier check reads leaves the
// earlier step's damage in place.
func Erases(protocol string, check, later any) (string, bool) {
	var parse func(any) []keyOp
	switch protocol {
	case targets.ProtoMemcached:
		parse = memcachedOps
	case targets.ProtoRedis:
		parse = redisOps
	default:
		return "", false
	}
	var reads []string
	for _, op := range parse(check) {
		if op.verb == opRead {
			reads = append(reads, op.key)
		}
	}
	if len(reads) == 0 {
		return "", false
	}
	// gone holds the read keys erased and not set again, with the command.
	gone := map[string]string{}
	for _, op := range parse(later) {
		for _, k := range reads {
			switch {
			case op.verb == opErase && (op.key == anyKey || k == anyKey || op.key == k):
				gone[k] = op.cmd
			case op.verb == opWrite && op.key == k:
				delete(gone, k)
			}
		}
	}
	for _, k := range reads {
		if cmd, ok := gone[k]; ok {
			return cmd, true
		}
	}
	return "", false
}

type opVerb int

const (
	opRead opVerb = iota
	opWrite
	opErase
)

// anyKey stands for every key (a flush) or a key only known at run time.
const anyKey = "*"

type keyOp struct {
	verb opVerb
	key  string
	cmd  string // as written, for the message
}

func newOp(verb opVerb, key, cmd string) keyOp {
	if strings.ContainsAny(key, "$`") {
		key = anyKey
	}
	return keyOp{verb, key, strings.TrimSpace(cmd)}
}

// memcachedRE finds the text-protocol commands in a memcached shell script,
// with their arguments up to the end of the quoted line or shell command.
var memcachedRE = regexp.MustCompile(`\b(flush_all|delete|set|add|replace|get|gets|gat|gats)\b([^"';|&<>\n]*)`)

func memcachedOps(v any) []keyOp {
	statements, err := parseStatements(v)
	if err != nil {
		return nil // Entry.Validate reports it
	}
	var out []keyOp
	for _, st := range statements {
		script := st.Text
		if st.Argv != nil {
			script = strings.Join(st.Argv, " ")
		}
		for _, m := range memcachedRE.FindAllStringSubmatch(script, -1) {
			verb, args := m[1], strings.Fields(m[2])
			if verb == "flush_all" {
				out = append(out, newOp(opErase, anyKey, m[0]))
				continue
			}
			if len(args) == 0 {
				continue
			}
			switch verb {
			case "delete":
				out = append(out, newOp(opErase, args[0], m[0]))
			case "set", "add", "replace":
				out = append(out, newOp(opWrite, args[0], m[0]))
			default:
				if verb == "gat" || verb == "gats" {
					args = args[1:] // the new expiry time
				}
				if strings.Contains(m[2], "$") || strings.Contains(m[2], "`") {
					args = []string{anyKey}
				}
				for _, k := range args {
					out = append(out, newOp(opRead, k, m[0]))
				}
			}
		}
	}
	return out
}

var (
	redisReads = []string{"GET", "EXISTS", "MGET", "STRLEN", "TYPE", "TTL", "PTTL", "DUMP", "HGET", "HGETALL", "HLEN", "HEXISTS", "HKEYS",
		"LLEN", "LRANGE", "LINDEX", "SCARD", "SMEMBERS", "SISMEMBER", "ZCARD", "ZSCORE", "ZRANGE", "ZCOUNT", "XLEN"}
	// redisAnyReads read keys their arguments do not name.
	redisAnyReads = []string{"EVAL", "EVALSHA", "KEYS", "SCAN", "DBSIZE", "RANDOMKEY"}
	redisWrites   = []string{"SET", "SETEX", "PSETEX", "SETNX", "HSET", "LPUSH", "RPUSH", "SADD", "ZADD", "RESTORE"}
)

func redisOps(v any) []keyOp {
	statements, err := parseStatements(v)
	if err != nil {
		return nil
	}
	var out []keyOp
	for _, st := range statements {
		toks := st.Argv
		if toks == nil {
			toks = strings.Fields(st.Text)
		}
		if len(toks) == 0 {
			continue
		}
		verb, args, cmd := strings.ToUpper(toks[0]), toks[1:], strings.Join(toks, " ")
		switch {
		case verb == "FLUSHALL" || verb == "FLUSHDB":
			out = append(out, newOp(opErase, anyKey, cmd))
		case slices.Contains(redisAnyReads, verb):
			out = append(out, newOp(opRead, anyKey, cmd))
		case len(args) == 0:
		case verb == "DEL" || verb == "UNLINK":
			for _, k := range args {
				out = append(out, newOp(opErase, k, cmd))
			}
		case verb == "GETDEL" || verb == "RENAME" || verb == "EXPIRE" || verb == "PEXPIRE":
			out = append(out, newOp(opErase, args[0], cmd))
		case verb == "MGET" || verb == "EXISTS":
			for _, k := range args {
				out = append(out, newOp(opRead, k, cmd))
			}
		case slices.Contains(redisReads, verb):
			out = append(out, newOp(opRead, args[0], cmd))
		case slices.Contains(redisWrites, verb):
			out = append(out, newOp(opWrite, args[0], cmd))
		}
	}
	return out
}
