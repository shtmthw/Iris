package keys

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// MaxDocBytes is the largest key document accepted (KEY-ROUTING.md 3).
const MaxDocBytes = 64 << 10

// MaxKeyBytes is the longest key accepted.
const MaxKeyBytes = 512

// Doc is a parsed key document. Keys holds, for every known service, the
// slots in order; an empty string is an empty slot.
type Doc struct {
	Keys map[Service][]string
}

// Warning is a problem with one part of the document that did not reject it.
// It names services and slots, never keys.
type Warning string

// Parse validates a format-v1 key document (KEY-ROUTING.md section 3).
// Errors reject the whole document; warnings drop only the part named.
func Parse(b []byte) (Doc, []Warning, error) {
	if len(b) > MaxDocBytes {
		return Doc{}, nil, fmt.Errorf("key document is larger than %d bytes", MaxDocBytes)
	}
	if !utf8.Valid(b) {
		return Doc{}, nil, errors.New("key document is not valid UTF-8")
	}
	var top struct {
		Version json.RawMessage            `json:"version"`
		Keys    map[string]json.RawMessage `json:"keys"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&top); err != nil {
		return Doc{}, nil, errors.New("key document is not a JSON object of the expected shape")
	}
	if dec.More() {
		return Doc{}, nil, errors.New("key document has data after the JSON object")
	}
	if strings.TrimSpace(string(top.Version)) != "1" {
		return Doc{}, nil, errors.New("key document version must be 1")
	}
	if top.Keys == nil {
		return Doc{}, nil, errors.New(`key document has no "keys" object`)
	}
	doc := Doc{Keys: map[Service][]string{}}
	var warns []Warning
	names := make([]string, 0, len(top.Keys))
	for n := range top.Keys {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		var vals []string
		if err := json.Unmarshal(top.Keys[name], &vals); err != nil {
			return Doc{}, nil, fmt.Errorf("keys.%s must be an array of strings", safeName(name))
		}
		svc := Service(name)
		if !Known(svc) {
			warns = append(warns, Warning(fmt.Sprintf("unknown service %q ignored", safeName(name))))
			continue
		}
		n := Slots[svc]
		if len(vals) > n {
			used := fmt.Sprintf("only the first %d are used", n)
			if n == 1 {
				used = "only the first is used"
			}
			warns = append(warns, Warning(fmt.Sprintf("%s: %d keys given, %s", svc, len(vals), used)))
			vals = vals[:n]
		}
		slots := make([]string, n)
		seen := map[string]bool{}
		for i, v := range vals {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if !validKey(v) {
				warns = append(warns, Warning(fmt.Sprintf("%s slot %d: not a valid key (at most %d printable ASCII characters, no spaces); slot left empty", svc, i+1, MaxKeyBytes)))
				continue
			}
			if seen[v] {
				warns = append(warns, Warning(fmt.Sprintf("%s slot %d: same key as an earlier slot; used once", svc, i+1)))
				continue
			}
			seen[v] = true
			slots[i] = v
		}
		doc.Keys[svc] = slots
	}
	for _, svc := range Services {
		if _, ok := doc.Keys[svc]; !ok {
			doc.Keys[svc] = make([]string, Slots[svc])
		}
	}
	return doc, warns, nil
}

func validKey(k string) bool {
	if len(k) > MaxKeyBytes {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] <= ' ' || k[i] > '~' {
			return false
		}
	}
	return true
}

// safeName shortens and cleans a service name taken from the document
// before it goes into a log line.
func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 40 {
			b.WriteString("...")
			break
		}
		if r < ' ' || r > '~' {
			r = '?'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Empty reports whether no service has a key.
func (d Doc) Empty() bool {
	for _, ks := range d.Keys {
		for _, k := range ks {
			if k != "" {
				return false
			}
		}
	}
	return true
}

// Template returns a format-v1 document with every slot empty, laid out
// one service per line like KEY-ROUTING.md section 3.
func Template() []byte {
	var b strings.Builder
	b.WriteString("{\n  \"version\": 1,\n  \"keys\": {\n")
	for i, svc := range Services {
		pad := strings.Repeat(" ", max(1, 11-len(svc)))
		b.WriteString(fmt.Sprintf("    %q:%s[%s]", string(svc), pad, strings.TrimSuffix(strings.Repeat(`"", `, Slots[svc]), ", ")))
		if i < len(Services)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("  }\n}\n")
	return []byte(b.String())
}

// Marshal writes d as a format-v1 document in Template's layout. Services
// d lacks get empty slots.
func Marshal(d Doc) []byte {
	var b strings.Builder
	b.WriteString("{\n  \"version\": 1,\n  \"keys\": {\n")
	for i, svc := range Services {
		slots := make([]string, Slots[svc])
		copy(slots, d.Keys[svc])
		vals := make([]string, len(slots))
		for j, k := range slots {
			q, _ := json.Marshal(k)
			vals[j] = string(q)
		}
		pad := strings.Repeat(" ", max(1, 11-len(svc)))
		b.WriteString(fmt.Sprintf("    %q:%s[%s]", string(svc), pad, strings.Join(vals, ", ")))
		if i < len(Services)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("  }\n}\n")
	return []byte(b.String())
}
