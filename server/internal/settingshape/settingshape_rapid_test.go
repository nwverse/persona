package settingshape

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// Self-contained property tests (no clock, network, or goroutines); properties hold for every generated input and failures reproduce via -rapid.seed.

func genCaseVariant(t *rapid.T, label, base string) string {
	var b strings.Builder
	for i := range len(base) {
		ch := base[i]
		if ch >= 'a' && ch <= 'z' && rapid.Bool().Draw(t, fmt.Sprintf("%s_upper_%d", label, i)) {
			ch -= 'a' - 'A'
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func TestRapidPreservingPointerValueParity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.StringMatching(`[a-z0-9_-]{0,16}`).Draw(t, "name")
		hasOne := rapid.Bool().Draw(t, "hasOne")
		oneVal := rapid.Bool().Draw(t, "oneVal")
		numUnknown := rapid.IntRange(0, 4).Draw(t, "numUnknown")

		obj := map[string]any{
			genCaseVariant(t, "nameKey", "name"): name,
		}
		if hasOne {
			obj[genCaseVariant(t, "oneKey", "one")] = oneVal
		}
		wantUnknown := make([]string, 0, numUnknown)
		for i := range numUnknown {
			k := fmt.Sprintf("future_%d", i)
			val := rapid.IntRange(-100, 100).Draw(t, k)
			obj[k] = val
			wantUnknown = append(wantUnknown, k)
		}
		slices.Sort(wantUnknown)

		raw, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}

		var pVal Preserving[segmentedSettings]
		var pPtr Preserving[*segmentedSettings]
		var pPtr2 Preserving[**segmentedSettings]
		if err := json.Unmarshal(raw, &pVal); err != nil {
			t.Fatalf("unmarshal value: %v", err)
		}
		if err := json.Unmarshal(raw, &pPtr); err != nil {
			t.Fatalf("unmarshal pointer: %v", err)
		}
		if err := json.Unmarshal(raw, &pPtr2); err != nil {
			t.Fatalf("unmarshal double pointer: %v", err)
		}

		if !slices.Equal(pVal.UnknownNames(), wantUnknown) {
			t.Fatalf("value UnknownNames = %v, want %v", pVal.UnknownNames(), wantUnknown)
		}
		if !slices.Equal(pPtr.UnknownNames(), wantUnknown) {
			t.Fatalf("pointer UnknownNames = %v, want %v", pPtr.UnknownNames(), wantUnknown)
		}
		if !slices.Equal(pPtr2.UnknownNames(), wantUnknown) {
			t.Fatalf("double pointer UnknownNames = %v, want %v", pPtr2.UnknownNames(), wantUnknown)
		}

		// Clearing the segment field via With must never resurrect "one" from unknown.
		nextName := rapid.StringMatching(`[a-z0-9]{1,12}`).Draw(t, "nextName")
		valOut, err := json.Marshal(pVal.With(segmentedSettings{Name: nextName}))
		if err != nil {
			t.Fatal(err)
		}
		ptrOut, err := json.Marshal(pPtr.With(&segmentedSettings{Name: nextName}))
		if err != nil {
			t.Fatal(err)
		}
		next := &segmentedSettings{Name: nextName}
		ptr2Out, err := json.Marshal(pPtr2.With(&next))
		if err != nil {
			t.Fatal(err)
		}
		if !sameJSON(valOut, ptrOut) || !sameJSON(valOut, ptr2Out) {
			t.Fatalf("marshal mismatch after clearing segment: val=%s ptr=%s ptr2=%s", valOut, ptrOut, ptr2Out)
		}
		var decoded map[string]json.RawMessage
		if err := json.Unmarshal(ptrOut, &decoded); err != nil {
			t.Fatal(err)
		}
		for k := range decoded {
			if strings.EqualFold(k, "one") {
				t.Fatalf("cleared segment key %q resurrected in %s", k, ptrOut)
			}
		}
	})
}

func TestRapidMarshalFlatCaseFoldHiding(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		omitField := rapid.Bool().Draw(t, "omitField")
		fieldVal := rapid.IntRange(1, 99).Draw(t, "fieldVal")
		segOneVal := rapid.Bool().Draw(t, "segOneVal")
		segExtraVal := rapid.IntRange(-50, 50).Draw(t, "segExtraVal")
		segOneKey := genCaseVariant(t, "segOneKey", "one")
		segExtraKey := genCaseVariant(t, "segExtraKey", "extra")
		segFirst := rapid.Bool().Draw(t, "segFirst")

		var rawSeg string
		if segFirst {
			rawSeg = fmt.Sprintf(`{%q:%t,%q:%d}`, segOneKey, segOneVal, segExtraKey, segExtraVal)
		} else {
			rawSeg = fmt.Sprintf(`{%q:%d,%q:%t}`, segExtraKey, segExtraVal, segOneKey, segOneVal)
		}
		seg := &rawSegment{
			keys: []string{"one", "extra"},
			raw:  rawSeg,
		}

		var out []byte
		var err error
		if omitField {
			fields := struct {
				One int `json:"ONE,omitempty"`
			}{}
			out, err = MarshalFlat(fields, []Segment{seg})
		} else {
			fields := struct {
				One int `json:"ONE"`
			}{One: fieldVal}
			out, err = MarshalFlat(fields, []Segment{seg})
		}
		if err != nil {
			t.Fatalf("MarshalFlat failed: %v", err)
		}
		if !json.Valid(out) {
			t.Fatalf("MarshalFlat emitted invalid JSON: %s", out)
		}

		var decoded map[string]any
		if err := json.Unmarshal(out, &decoded); err != nil {
			t.Fatalf("unmarshal output: %v", err)
		}
		for k := range decoded {
			if strings.EqualFold(k, "one") && (omitField || k != "ONE") {
				t.Fatalf("segment key %q leaked into %s (omitField=%v)", k, out, omitField)
			}
		}
		if !omitField {
			if got, ok := decoded["ONE"].(float64); !ok || int(got) != fieldVal {
				t.Fatalf("ONE = %v, want %d in %s", decoded["ONE"], fieldVal, out)
			}
		}
		if got, ok := decoded[segExtraKey].(float64); !ok || int(got) != segExtraVal {
			t.Fatalf("%s = %v, want %d in %s", segExtraKey, decoded[segExtraKey], segExtraVal, out)
		}
	})
}

func TestRapidDropMembersMatchesJSONValidity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(t, "members")
		var buf bytes.Buffer
		buf.WriteByte('{')
		type kv struct {
			key string
			val string
		}
		var kept []kv
		for i := range n {
			if i > 0 {
				buf.WriteByte(',')
			}
			dropIt := rapid.Bool().Draw(t, fmt.Sprintf("drop_%d", i))
			var k string
			if dropIt {
				k = genCaseVariant(t, fmt.Sprintf("h_%d", i), "hidden")
			} else {
				k = rapid.SampledFrom([]string{"alpha", "ALPHA", "beta", "gamma"}).Draw(t, fmt.Sprintf("k_%d", i))
			}
			v := fmt.Sprintf("%d", rapid.IntRange(-1000, 1000).Draw(t, fmt.Sprintf("v_%d", i)))
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			buf.WriteString(v)
			if !dropIt {
				kept = append(kept, kv{key: k, val: v})
			}
		}
		buf.WriteByte('}')
		validObj := buf.Bytes()

		drop := func(name string) bool { return strings.EqualFold(name, "hidden") }

		// Valid object (with arbitrary leading/trailing JSON whitespace) must succeed and preserve kept order.
		leadWS := rapid.SampledFrom([]string{"", " ", "\n\t"}).Draw(t, "leadWS")
		trailWS := rapid.SampledFrom([]string{"", " ", "\r\n "}).Draw(t, "trailWS")
		padded := []byte(leadWS + string(validObj) + trailWS)
		got, err := dropMembers(padded, drop)
		if err != nil {
			t.Fatalf("dropMembers(%q) failed: %v", padded, err)
		}
		if !json.Valid(got) {
			t.Fatalf("dropMembers(%q) emitted invalid JSON %q", padded, got)
		}
		var want bytes.Buffer
		want.WriteByte('{')
		for i, item := range kept {
			if i > 0 {
				want.WriteByte(',')
			}
			kb, _ := json.Marshal(item.key)
			want.Write(kb)
			want.WriteByte(':')
			want.WriteString(item.val)
		}
		want.WriteByte('}')
		if !bytes.Equal(got, want.Bytes()) {
			t.Fatalf("dropMembers(%q) = %s, want %s", padded, got, want.Bytes())
		}

		// Malformed mutations of the same object must fail closed just like json.Unmarshal.
		mutation := rapid.IntRange(0, 4).Draw(t, "mutation")
		var bad []byte
		switch mutation {
		case 0: // truncated before closing '}'
			bad = validObj[:len(validObj)-1]
		case 1: // mismatched closing ']'
			bad = append(slices.Clone(validObj[:len(validObj)-1]), ']')
		case 2: // trailing garbage token
			bad = append(slices.Clone(validObj), []byte(" junk")...)
		case 3: // trailing second JSON object
			bad = append(slices.Clone(validObj), []byte("{}")...)
		case 4: // trailing extra '}'
			bad = append(slices.Clone(validObj), '}')
		}
		if json.Valid(bad) {
			t.Fatalf("mutation %d unexpectedly valid JSON: %q", mutation, bad)
		}
		out, err := dropMembers(bad, drop)
		if err == nil {
			t.Fatalf("dropMembers(%q) succeeded with %q, want *json.SyntaxError", bad, out)
		}
		if errors.Is(err, io.EOF) {
			t.Fatalf("dropMembers(%q) returned bare io.EOF (%v), want *json.SyntaxError", bad, err)
		}
		var synErr *json.SyntaxError
		if !errors.As(err, &synErr) {
			t.Fatalf("dropMembers(%q) err = %T (%v), want *json.SyntaxError", bad, err, err)
		}
	})
}
