// Package plist is a small, dependency-free XML property list encoder/decoder for
// MDM command payloads and results. It supports the value types MDM uses:
// dict, array, string, integer, real, true/false, data and date (as string).
package plist

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Dict is an ordered dictionary, so generated payloads are deterministic and readable.
type Dict []KV

// KV is one dictionary entry.
type KV struct {
	Key   string
	Value any
}

const header = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
`

// Marshal encodes v as an XML property list document.
// Supported: Dict, map[string]any (sorted keys), []any, []Dict, string, bool, int, int64, uint64, float64, []byte.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(header)
	if err := encode(&b, v, 0); err != nil {
		return nil, err
	}
	b.WriteString("</plist>\n")
	return b.Bytes(), nil
}

func indent(b *bytes.Buffer, n int) { b.WriteString(strings.Repeat("\t", n)) }

func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func encode(b *bytes.Buffer, v any, lvl int) error {
	indent(b, lvl)
	switch t := v.(type) {
	case Dict:
		b.WriteString("<dict>\n")
		for _, kv := range t {
			indent(b, lvl+1)
			b.WriteString("<key>" + escape(kv.Key) + "</key>\n")
			if err := encode(b, kv.Value, lvl+1); err != nil {
				return fmt.Errorf("%s: %w", kv.Key, err)
			}
		}
		indent(b, lvl)
		b.WriteString("</dict>\n")
		return nil
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		d := make(Dict, 0, len(keys))
		for _, k := range keys {
			d = append(d, KV{k, t[k]})
		}
		b.Truncate(b.Len() - lvl) // undo indent, encode() indents again
		return encode(b, d, lvl)
	case []Dict:
		arr := make([]any, len(t))
		for i := range t {
			arr[i] = t[i]
		}
		b.Truncate(b.Len() - lvl)
		return encode(b, arr, lvl)
	case []any:
		b.WriteString("<array>\n")
		for i, e := range t {
			if err := encode(b, e, lvl+1); err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
		}
		indent(b, lvl)
		b.WriteString("</array>\n")
		return nil
	case string:
		b.WriteString("<string>" + escape(t) + "</string>\n")
	case bool:
		if t {
			b.WriteString("<true/>\n")
		} else {
			b.WriteString("<false/>\n")
		}
	case int:
		b.WriteString("<integer>" + strconv.Itoa(t) + "</integer>\n")
	case int64:
		b.WriteString("<integer>" + strconv.FormatInt(t, 10) + "</integer>\n")
	case uint64:
		b.WriteString("<integer>" + strconv.FormatUint(t, 10) + "</integer>\n")
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return fmt.Errorf("unsupported real value %v", t)
		}
		b.WriteString("<real>" + strconv.FormatFloat(t, 'g', -1, 64) + "</real>\n")
	case []byte:
		b.WriteString("<data>" + base64.StdEncoding.EncodeToString(t) + "</data>\n")
	default:
		return fmt.Errorf("unsupported plist type %T", v)
	}
	return nil
}

// Unmarshal decodes an XML property list into Go values:
// dict → map[string]any, array → []any, string/date → string, integer → int64,
// real → float64, true/false → bool, data → []byte.
func Unmarshal(data []byte) (any, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = true
	for {
		tok, err := d.Token()
		if err != nil {
			if err == io.EOF {
				return nil, fmt.Errorf("plist: no <plist> element")
			}
			return nil, fmt.Errorf("plist: %w", err)
		}
		if se, ok := tok.(xml.StartElement); ok {
			if se.Name.Local != "plist" {
				return nil, fmt.Errorf("plist: unexpected root <%s>", se.Name.Local)
			}
			v, err := decodeNext(d)
			if err != nil {
				return nil, err
			}
			return v, nil
		}
	}
}

// decodeNext reads the next value element.
func decodeNext(d *xml.Decoder) (any, error) {
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("plist: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			return decodeValue(d, t)
		case xml.EndElement:
			return nil, errEnd
		}
	}
}

var errEnd = fmt.Errorf("plist: end of container")

func decodeValue(d *xml.Decoder, se xml.StartElement) (any, error) {
	switch se.Name.Local {
	case "dict":
		m := map[string]any{}
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, fmt.Errorf("plist dict: %w", err)
			}
			switch t := tok.(type) {
			case xml.EndElement:
				return m, nil
			case xml.StartElement:
				if t.Name.Local != "key" {
					return nil, fmt.Errorf("plist dict: expected <key>, got <%s>", t.Name.Local)
				}
				var key string
				if err := d.DecodeElement(&key, &t); err != nil {
					return nil, err
				}
				v, err := decodeNext(d)
				if err != nil {
					return nil, fmt.Errorf("plist dict key %q: %w", key, err)
				}
				m[key] = v
			}
		}
	case "array":
		arr := []any{}
		for {
			v, err := decodeNext(d)
			if err == errEnd {
				return arr, nil
			}
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
	case "true", "false":
		if err := d.Skip(); err != nil {
			return nil, err
		}
		return se.Name.Local == "true", nil
	}
	var text string
	if err := d.DecodeElement(&text, &se); err != nil {
		return nil, err
	}
	text = strings.TrimSpace(text)
	switch se.Name.Local {
	case "string", "date":
		return text, nil
	case "integer":
		return strconv.ParseInt(text, 10, 64)
	case "real":
		return strconv.ParseFloat(text, 64)
	case "data":
		return base64.StdEncoding.DecodeString(strings.Join(strings.Fields(text), ""))
	}
	return nil, fmt.Errorf("plist: unsupported element <%s>", se.Name.Local)
}
