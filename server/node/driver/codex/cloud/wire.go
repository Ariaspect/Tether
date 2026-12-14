package cloud

import (
	"fmt"

	"google.golang.org/protobuf/encoding/protowire"
)

// ThreadService does not publish protobuf descriptors. The fields used here
// mirror the Cloud client in openai/codex, codex-rs/cloud-client, rust-v0.175.0.
type field struct {
	bytes []byte
	value uint64
}

type message map[protowire.Number][]field

func decode(data []byte) (message, error) {
	m := make(message)
	for len(data) != 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		data = data[n:]
		var f field
		switch typ {
		case protowire.BytesType:
			f.bytes, n = protowire.ConsumeBytes(data)
		case protowire.VarintType:
			f.value, n = protowire.ConsumeVarint(data)
		default:
			n = protowire.ConsumeFieldValue(num, typ, data)
		}
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		m[num] = append(m[num], f)
		data = data[n:]
	}
	return m, nil
}

func (m message) last(n protowire.Number) field {
	if list := m[n]; len(list) > 0 {
		return list[len(list)-1]
	}
	return field{}
}

func (m message) text(n protowire.Number) string  { return string(m.last(n).bytes) }
func (m message) number(n protowire.Number) int64 { return int64(m.last(n).value) }

func (m message) child(n protowire.Number) (message, error) {
	return decode(m.last(n).bytes)
}

func appendBytes(dst []byte, n protowire.Number, val []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(dst, n, protowire.BytesType), val)
}

func appendText(dst []byte, n protowire.Number, val string) []byte {
	return appendBytes(dst, n, []byte(val))
}

func appendNumber(dst []byte, n protowire.Number, val uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(dst, n, protowire.VarintType), val)
}

// collectPages reads each ordered page once; cursors are opaque to the client.
func collectPages(read func(cursor string) (message, error), row func(message) (bool, error)) error {
	seen := make(map[string]struct{})
	for cursor := ""; ; {
		page, err := read(cursor)
		if err != nil {
			return err
		}
		rows, err := page.child(1)
		if err != nil {
			return err
		}
		for _, raw := range rows[1] {
			item, err := decode(raw.bytes)
			if err != nil {
				return err
			}
			stop, err := row(item)
			if stop || err != nil {
				return err
			}
		}
		cursor = page.text(2)
		if cursor == "" {
			return nil
		}
		if _, exists := seen[cursor]; exists {
			return fmt.Errorf("Codex Cloud returned a repeated history cursor")
		}
		seen[cursor] = struct{}{}
	}
}
