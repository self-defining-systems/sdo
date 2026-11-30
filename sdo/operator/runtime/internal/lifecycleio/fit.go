package lifecycleio

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"sdo.dev/operator/contracts/wire"
)

// fitFloor is the shortest string or bytes value fitDocument shortens. Identifiers, enums and other
// constrained short values are far below it, so a fitted document of a valid one stays valid.
const fitFloor = 1 << 10

// maxElisions caps how many elided paths a fit reports.
const maxElisions = 16

// fitDocument returns a copy of message whose canonical encoding is at most limit bytes, and the paths it
// shortened with their original sizes, with its canonical encoding. It does not validate: the caller decides
// what a fitted copy that breaks its contract becomes. It repeatedly cuts the largest shortenable field anywhere in the
// document by what is still over: a string or bytes value over fitFloor keeps a prefix and, for strings, a
// marker naming what was elided; a list or map keeps its first elements. Every field of every message is
// covered by reflection, so a field added later is bounded without code here. The caller keeps the full
// document elsewhere (the evidence store) when it must stay recoverable.
func fitDocument(message proto.Message, limit int) (proto.Message, []byte, []string, error) {
	fitted := proto.Clone(message)
	elided := map[string]int{}
	for {
		payload, err := wire.CanonicalUnvalidated(fitted)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(payload) <= limit {
			return fitted, payload, elisionList(elided), nil
		}
		// Cut by the binary encoding, which is cheap to measure; canonical JSON is
		// larger by a roughly constant factor, so aim below the limit by it.
		size := proto.Size(fitted)
		target := int(float64(size) * float64(limit) / float64(len(payload)) * 0.95)
		for size > target {
			candidate := largestShortenable(fitted.ProtoReflect())
			if candidate == nil {
				return nil, nil, nil, fmt.Errorf("document is %d bytes and has no field left to shorten under the %d byte budget", len(payload), limit)
			}
			if _, seen := elided[candidate.path]; !seen {
				elided[candidate.path] = candidate.size
			}
			candidate.shorten(size - target)
			size = proto.Size(fitted)
		}
	}
}

func elisionList(elided map[string]int) []string {
	paths := make([]string, 0, len(elided))
	for path := range elided {
		paths = append(paths, path)
	}
	sort.Slice(paths, func(i, j int) bool {
		if elided[paths[i]] != elided[paths[j]] {
			return elided[paths[i]] > elided[paths[j]]
		}
		return paths[i] < paths[j]
	})
	out := []string{}
	for _, path := range paths[:min(len(paths), maxElisions)] {
		out = append(out, fmt.Sprintf("%s=%d", path, elided[path]))
	}
	if len(paths) > maxElisions {
		out = append(out, fmt.Sprintf("and %d more", len(paths)-maxElisions))
	}
	return out
}

// shortenable is a field fitDocument may cut; shorten removes about excess bytes from it, never all of a
// value it can shorten instead.
type shortenable struct {
	path    string
	size    int
	shorten func(excess int)
}

// largestShortenable finds the biggest field fitDocument may halve, by encoded size, ties broken by path so
// the fit is deterministic.
func largestShortenable(root protoreflect.Message) *shortenable {
	var best *shortenable
	consider := func(candidate shortenable) {
		if best == nil || candidate.size > best.size || candidate.size == best.size && candidate.path < best.path {
			copy := candidate
			best = &copy
		}
	}
	var visit func(prefix string, message protoreflect.Message)
	visit = func(prefix string, message protoreflect.Message) {
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			path := prefix + string(field.Name())
			switch {
			case field.IsList():
				list := value.List()
				consider(shortenable{path: path, size: collectionSize(message, field, list.Len()), shorten: func(excess int) { list.Truncate(keep(list.Len(), collectionSize(message, field, list.Len()), excess)) }})
				for i := 0; i < list.Len(); i++ {
					element := list.Get(i)
					switch field.Kind() {
					case protoreflect.MessageKind, protoreflect.GroupKind:
						visit(fmt.Sprintf("%s[%d].", path, i), element.Message())
					case protoreflect.StringKind, protoreflect.BytesKind:
						index := i
						if candidate, ok := scalarCandidate(fmt.Sprintf("%s[%d]", path, i), field.Kind(), element, func(v protoreflect.Value) { list.Set(index, v) }); ok {
							consider(candidate)
						}
					}
				}
			case field.IsMap():
				entries := value.Map()
				consider(shortenable{path: path, size: collectionSize(message, field, entries.Len()), shorten: func(excess int) {
					trimMap(entries, keep(entries.Len(), collectionSize(message, field, entries.Len()), excess))
				}})
				if field.MapValue().Kind() == protoreflect.MessageKind {
					entries.Range(func(key protoreflect.MapKey, entry protoreflect.Value) bool {
						visit(fmt.Sprintf("%s[%s].", path, key.String()), entry.Message())
						return true
					})
				}
			case field.Kind() == protoreflect.MessageKind || field.Kind() == protoreflect.GroupKind:
				visit(path+".", value.Message())
			case field.Kind() == protoreflect.StringKind || field.Kind() == protoreflect.BytesKind:
				if candidate, ok := scalarCandidate(path, field.Kind(), value, func(v protoreflect.Value) { message.Set(field, v) }); ok {
					consider(candidate)
				}
			}
			return true
		})
	}
	visit("", root)
	return best
}

// collectionSize ranks a list or map by its encoded size. One element is dropped only when nothing else
// can be shortened: its own large values are shortened first.
func collectionSize(message protoreflect.Message, field protoreflect.FieldDescriptor, length int) int {
	if length < 2 {
		return 0
	}
	return fieldSize(message, field)
}

func fieldSize(message protoreflect.Message, field protoreflect.FieldDescriptor) int {
	single := message.Type().New()
	single.Set(field, message.Get(field))
	return proto.Size(single.Interface())
}

// keep is how many of length elements, size bytes in all, to keep so that about excess bytes go: at least
// one of several, so their own values are shortened before the last is dropped.
func keep(length int, size int, excess int) int {
	if length < 2 || size == 0 {
		return 0
	}
	drop := (excess*length + size - 1) / size
	return min(max(length-drop, 1), length-1)
}

// prefixLength is how many of length bytes to keep so that about excess go, never below half of fitFloor.
func prefixLength(length int, excess int) int {
	return min(max(length-excess, fitFloor/2), length/2)
}

func scalarCandidate(path string, kind protoreflect.Kind, value protoreflect.Value, set func(protoreflect.Value)) (shortenable, bool) {
	if kind == protoreflect.BytesKind {
		raw := value.Bytes()
		if len(raw) <= fitFloor {
			return shortenable{}, false
		}
		return shortenable{path: path, size: len(raw), shorten: func(excess int) {
			set(protoreflect.ValueOfBytes(append([]byte(nil), raw[:prefixLength(len(raw), excess)]...)))
		}}, true
	}
	text := value.String()
	if len(text) <= fitFloor {
		return shortenable{}, false
	}
	return shortenable{path: path, size: len(text), shorten: func(excess int) { set(protoreflect.ValueOfString(shortenText(text, excess))) }}, true
}

// elisionMarker ends a shortened string. A string shortened again keeps one marker with the total elided.
const elisionMarker = " …[elided by the controller state budget: "

// shortenText keeps a prefix of text on a UTF-8 boundary, dropping about excess bytes and at least half, and
// says how many bytes it dropped in all.
func shortenText(text string, excess int) string {
	elided := 0
	if at := strings.LastIndex(text, elisionMarker); at >= 0 {
		if _, err := fmt.Sscanf(text[at+len(elisionMarker):], "%d bytes]", &elided); err == nil {
			text = text[:at]
		} else {
			elided = 0
		}
	}
	cut := prefixLength(len(text), excess)
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	elided += len(text) - cut
	return text[:cut] + fmt.Sprintf("%s%d bytes]", elisionMarker, elided)
}

// trimMap keeps the n entries whose keys sort first.
func trimMap(entries protoreflect.Map, n int) {
	var keys []protoreflect.MapKey
	entries.Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
		keys = append(keys, key)
		return true
	})
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	for _, key := range keys[n:] {
		entries.Clear(key)
	}
}
