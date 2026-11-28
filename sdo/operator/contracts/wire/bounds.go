package wire

import (
	"fmt"
	"unicode/utf8"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// TruncationMark ends a string SDO shortened to fit its field's bound.
const TruncationMark = "..."

// StringBound is the length bound the field's protovalidate rules put on each
// string value it holds: the field itself, each item of a repeated field, or
// each value of a map. maxRunes is max_len (characters) and maxBytes is
// max_bytes (UTF-8 bytes); zero means that bound is absent.
func StringBound(field protoreflect.FieldDescriptor) (maxRunes, maxBytes uint64) {
	rules, _ := proto.GetExtension(field.Options(), validate.E_Field).(*validate.FieldRules)
	var text *validate.StringRules
	switch {
	case field.IsMap():
		text = rules.GetMap().GetValues().GetString()
	case field.IsList():
		text = rules.GetRepeated().GetItems().GetString()
	default:
		text = rules.GetString()
	}
	return text.GetMaxLen(), text.GetMaxBytes()
}

// FitString returns value within the field's declared length bound (see
// StringBound), cut at a character boundary and ended with TruncationMark, and
// whether it had to be cut. A value already within the bound is returned
// unchanged. Text SDO rewrites after the contract validated it (a logical
// memory reference is longer than the path it replaces) goes through here, so
// the rewrite can never make a valid message invalid.
func FitString(field protoreflect.FieldDescriptor, value string) (string, bool) {
	maxRunes, maxBytes := StringBound(field)
	return fitString(value, maxRunes, maxBytes)
}

func fitString(value string, maxRunes, maxBytes uint64) (string, bool) {
	fits := func(text string) bool {
		return (maxRunes == 0 || uint64(utf8.RuneCountInString(text)) <= maxRunes) && (maxBytes == 0 || uint64(len(text)) <= maxBytes)
	}
	if fits(value) {
		return value, false
	}
	runes := []rune(value)
	mark := TruncationMark
	if (maxRunes != 0 && maxRunes <= uint64(len(mark))) || (maxBytes != 0 && maxBytes <= uint64(len(mark))) {
		mark = ""
	}
	keep := len(runes)
	if maxRunes != 0 {
		keep = min(keep, int(maxRunes)-utf8.RuneCountInString(mark))
	}
	for keep > 0 && !fits(string(runes[:keep])+mark) {
		keep--
	}
	return string(runes[:keep]) + mark, true
}

// FitStrings fits, in place, every string message holds (nested messages, list
// items and map values included) to its field's declared length bound, and
// returns the paths of the strings it cut.
func FitStrings(message proto.Message) []string {
	if message == nil {
		return nil
	}
	return fitMessage(message.ProtoReflect(), "")
}

func fitMessage(message protoreflect.Message, prefix string) []string {
	if !message.IsValid() {
		return nil
	}
	// Collected first: a message, list or map must not change while ranged.
	var fields []protoreflect.FieldDescriptor
	message.Range(func(field protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		fields = append(fields, field)
		return true
	})
	var cut []string
	for _, field := range fields {
		path := prefix + string(field.Name())
		switch {
		case field.IsList():
			list := message.Mutable(field).List()
			for i := range list.Len() {
				item := fmt.Sprintf("%s[%d]", path, i)
				if isMessage(field) {
					cut = append(cut, fitMessage(list.Get(i).Message(), item+".")...)
				} else if field.Kind() == protoreflect.StringKind {
					if fitted, changed := FitString(field, list.Get(i).String()); changed {
						list.Set(i, protoreflect.ValueOfString(fitted))
						cut = append(cut, item)
					}
				}
			}
		case field.IsMap():
			entries := message.Mutable(field).Map()
			var keys []protoreflect.MapKey
			entries.Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
				keys = append(keys, key)
				return true
			})
			for _, key := range keys {
				entry := fmt.Sprintf("%s[%v]", path, key.Interface())
				if isMessage(field.MapValue()) {
					cut = append(cut, fitMessage(entries.Get(key).Message(), entry+".")...)
				} else if field.MapValue().Kind() == protoreflect.StringKind {
					if fitted, changed := FitString(field, entries.Get(key).String()); changed {
						entries.Set(key, protoreflect.ValueOfString(fitted))
						cut = append(cut, entry)
					}
				}
			}
		case isMessage(field):
			cut = append(cut, fitMessage(message.Mutable(field).Message(), path+".")...)
		case field.Kind() == protoreflect.StringKind:
			if fitted, changed := FitString(field, message.Get(field).String()); changed {
				message.Set(field, protoreflect.ValueOfString(fitted))
				cut = append(cut, path)
			}
		}
	}
	return cut
}

func isMessage(field protoreflect.FieldDescriptor) bool {
	return field.Kind() == protoreflect.MessageKind || field.Kind() == protoreflect.GroupKind
}
