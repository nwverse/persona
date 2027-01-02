package settingshape

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type segA struct {
	v struct {
		One *bool `json:"one,omitempty"`
	}
}

func (s segA) MarshalJSON() ([]byte, error)  { return json.Marshal(s.v) }
func (s *segA) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &s.v) }
func (*segA) SegmentKeys() []string          { return []string{"one"} }

type twoSegments struct{ A, B segA }

func (v *twoSegments) SettingSegments() []Segment { return []Segment{&v.A, &v.B} }

type fieldAndSegment struct {
	One bool `json:"ONE"`
	A   segA `json:"-"`
}

func (v *fieldAndSegment) SettingSegments() []Segment { return []Segment{&v.A} }

func TestSegmentKeysAreClaimedOnce(t *testing.T) {
	for name, err := range map[string]error{
		"two segments":        CheckRoundTrip[twoSegments]([]byte(`{}`)),
		"a field, other case": CheckRoundTrip[fieldAndSegment]([]byte(`{}`)),
	} {
		if err == nil || !strings.Contains(err.Error(), "declared twice") {
			t.Errorf("%s: err = %v, want the shared member refused", name, err)
		}
	}
}

func TestDeclaredFieldHidesSegmentMember(t *testing.T) {
	stored := true
	seg := &segA{}
	seg.v.One = &stored
	for _, tc := range []struct {
		fields any
		want   string
	}{
		{struct {
			One int `json:"one"`
		}{7}, `{"one":7}`},
		{struct {
			One int `json:"one,omitempty"`
		}{}, `{}`},
		{struct {
			Two int `json:"two"`
		}{2}, `{"two":2,"one":true}`},
	} {
		if got, err := MarshalFlat(tc.fields, []Segment{seg}); err != nil || string(got) != tc.want {
			t.Errorf("MarshalFlat(%+v) = %s, %v; want %s", tc.fields, got, err, tc.want)
		}
	}
}

func TestDeclaredFieldKeepsItsMemberFromSegment(t *testing.T) {
	var request struct {
		One json.RawMessage `json:"one"`
	}
	seg := &segA{}
	if err := UnmarshalSegments([]byte(`{"ONE":"its own check refuses this","two":2}`), &request, []Segment{seg}); err != nil || seg.v.One != nil {
		t.Errorf("segment read a member the request declares: %v, %v", seg.v.One, err)
	}
	if err := UnmarshalSegments([]byte(`{"one":true}`), &struct{}{}, []Segment{seg}); err != nil || seg.v.One == nil || !*seg.v.One {
		t.Errorf("segment did not read its member: %v, %v", seg.v.One, err)
	}
}

// Leaving out a member the request declares must not change how the others decode: sent twice, in another case, or null.
func TestHiddenMemberLeavesRepeatsAsSent(t *testing.T) {
	type stored struct {
		One    *bool           `json:"one"`
		Number json.RawMessage `json:"number"`
		Hidden *bool           `json:"hidden"`
	}
	var request struct {
		Hidden json.RawMessage `json:"hidden"`
	}
	for _, data := range []string{
		`{"one":true,"ONE":false,"hidden":1}`,
		`{"ONE":false,"hidden":1,"one":true}`,
		`{"hidden":1,"one":1,"one":false}`,
		`{"one":false,"HIDDEN":1,"ONE":null}`,
		`{"Hidden":1,"\u006fne":true,"number":12345678901234567890}`,
		`{"hidden":1}`, `{}`, `null`, `[true]`,
	} {
		seg := &segOf[stored]{}
		err := UnmarshalSegments([]byte(data), &request, []Segment{seg})
		var want stored
		wantErr := json.Unmarshal([]byte(hiddenMember.ReplaceAllString(data, `"unknown":`)), &want)
		if (err == nil) != (wantErr == nil) || !reflect.DeepEqual(seg.v, want) {
			t.Errorf("%s: %+v, %v; want %+v, %v", data, seg.v, err, want, wantErr)
		}
	}
}

var hiddenMember = regexp.MustCompile(`(?i)"hidden":`)

type segOf[T any] struct{ v T }

func (s segOf[T]) MarshalJSON() ([]byte, error)  { return json.Marshal(s.v) }
func (s *segOf[T]) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &s.v) }
func (*segOf[T]) SegmentKeys() []string          { return Keys[T]() }

func TestWrongTypeLeavesOtherMembersDecoded(t *testing.T) {
	for _, data := range []string{`{"two":"x","one":true,"three":3}`, `{"two":2,"bad":0,"one":true,"three":3}`} {
		var fields struct {
			Two   int    `json:"two"`
			Bad   string `json:"bad"`
			Three int    `json:"three"`
		}
		seg := &segA{}
		if err := UnmarshalFlat([]byte(data), &fields, []Segment{seg}); err == nil || seg.v.One == nil || fields.Three != 3 {
			t.Errorf("%s: err = %v, segment %v, fields %+v; want an error and the rest decoded", data, err, seg.v.One, fields)
		}
	}
}

type segmentedSettings struct {
	Name string `json:"name"`
	A    segA   `json:"-"`
}

type segmentedSettingsFields struct {
	Name string `json:"name"`
}

func (s *segmentedSettings) SettingSegments() []Segment { return []Segment{&s.A} }

func (s segmentedSettings) MarshalJSON() ([]byte, error) {
	return MarshalFlat(segmentedSettingsFields{Name: s.Name}, s.SettingSegments())
}

func (s *segmentedSettings) UnmarshalJSON(data []byte) error {
	var f segmentedSettingsFields
	err := UnmarshalFlat(data, &f, s.SettingSegments())
	s.Name = f.Name
	return err
}

type valueSegmentedSettings struct {
	Name string `json:"name"`
	A    segA   `json:"-"`
}

func (s valueSegmentedSettings) SettingSegments() []Segment { return []Segment{&s.A} }

func (s valueSegmentedSettings) MarshalJSON() ([]byte, error) {
	return MarshalFlat(segmentedSettingsFields{Name: s.Name}, s.SettingSegments())
}

func (s *valueSegmentedSettings) UnmarshalJSON(data []byte) error {
	var f segmentedSettingsFields
	err := UnmarshalFlat(data, &f, []Segment{&s.A})
	s.Name = f.Name
	return err
}

type segLongS struct{}

func (segLongS) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }
func (*segLongS) UnmarshalJSON([]byte) error  { return nil }
func (*segLongS) SegmentKeys() []string       { return []string{"\u017f"} }

type unicodeFoldClash struct {
	S bool     `json:"s"`
	A segLongS `json:"-"`
}

func (v *unicodeFoldClash) SettingSegments() []Segment { return []Segment{&v.A} }

type rawSegment struct {
	keys []string
	raw  string
}

func (s rawSegment) MarshalJSON() ([]byte, error) { return []byte(s.raw), nil }
func (*rawSegment) UnmarshalJSON([]byte) error    { return nil }
func (s *rawSegment) SegmentKeys() []string       { return s.keys }

func TestPointerToSegmentedPreservesAndChecksRoundTrip(t *testing.T) {
	t.Run("Preserving pointer to Segmented does not resurrect cleared segment member", func(t *testing.T) {
		in := `{"name":"a","one":true,"future":42}`
		var p Preserving[*segmentedSettings]
		if err := json.Unmarshal([]byte(in), &p); err != nil {
			t.Fatal(err)
		}
		if p.Value() == nil || p.Value().Name != "a" || p.Value().A.v.One == nil || !*p.Value().A.v.One {
			t.Fatalf("decoded = %+v", p.Value())
		}
		if got := p.UnknownNames(); !slices.Equal(got, []string{"future"}) {
			t.Fatalf("UnknownNames() = %v, want [future]", got)
		}
		out, err := json.Marshal(p.With(&segmentedSettings{Name: "b"}))
		if err != nil {
			t.Fatal(err)
		}
		if !sameJSON(out, []byte(`{"name":"b","future":42}`)) {
			t.Fatalf("cleared segment key resurrected: %s", out)
		}
	})

	t.Run("Preserving pointer handles case-variant segment key", func(t *testing.T) {
		var p Preserving[*segmentedSettings]
		if err := json.Unmarshal([]byte(`{"name":"a","ONE":true,"future":1}`), &p); err != nil {
			t.Fatal(err)
		}
		if got := p.UnknownNames(); !slices.Equal(got, []string{"future"}) {
			t.Fatalf("UnknownNames() = %v, want [future]", got)
		}
	})

	t.Run("Preserving double pointer and value receiver Segmented", func(t *testing.T) {
		var pp Preserving[**segmentedSettings]
		if err := json.Unmarshal([]byte(`{"name":"a","one":true,"future":7}`), &pp); err != nil {
			t.Fatal(err)
		}
		if got := pp.UnknownNames(); !slices.Equal(got, []string{"future"}) {
			t.Fatalf("double pointer UnknownNames() = %v, want [future]", got)
		}

		var pv Preserving[*valueSegmentedSettings]
		if err := json.Unmarshal([]byte(`{"name":"a","one":true,"future":8}`), &pv); err != nil {
			t.Fatal(err)
		}
		if got := pv.UnknownNames(); !slices.Equal(got, []string{"future"}) {
			t.Fatalf("value receiver pointer UnknownNames() = %v, want [future]", got)
		}
	})

	t.Run("CheckRoundTrip pointer to Segmented enforces uniqueness and accepts valid fixture", func(t *testing.T) {
		if err := CheckRoundTrip[*segmentedSettings]([]byte(`{"name":"a","one":true}`)); err != nil {
			t.Fatalf("valid pointer CheckRoundTrip failed: %v", err)
		}
		if err := CheckRoundTrip[*valueSegmentedSettings]([]byte(`{"name":"a","one":true}`)); err != nil {
			t.Fatalf("valid value-receiver pointer CheckRoundTrip failed: %v", err)
		}
		for name, err := range map[string]error{
			"pointer two segments":        CheckRoundTrip[*twoSegments]([]byte(`{}`)),
			"double pointer two segments": CheckRoundTrip[**twoSegments]([]byte(`{}`)),
			"pointer field and segment":   CheckRoundTrip[*fieldAndSegment]([]byte(`{}`)),
			"unicode fold clash":          CheckRoundTrip[unicodeFoldClash]([]byte(`{}`)),
			"pointer unicode fold clash":  CheckRoundTrip[*unicodeFoldClash]([]byte(`{}`)),
		} {
			if err == nil || !strings.Contains(err.Error(), "declared twice") {
				t.Errorf("%s: err = %v, want duplicate member refused", name, err)
			}
		}
	})

	t.Run("segmentKeys handles typed nil pointer safely", func(t *testing.T) {
		if got := segmentKeys((*segmentedSettings)(nil)); !slices.Equal(got, []string{"one"}) {
			t.Fatalf("segmentKeys(typed nil) = %v, want [one]", got)
		}
		if got := segmentKeys(nil); got != nil {
			t.Fatalf("segmentKeys(nil) = %v, want nil", got)
		}
	})
}

func TestMarshalFlatHidesDeclaredFieldsCaseInsensitivelyAndValidatesObjects(t *testing.T) {
	stored := true
	seg := &segA{}
	seg.v.One = &stored

	multiSeg := &rawSegment{
		keys: []string{"one", "two", "three"},
		raw:  `{"two":2,"one":true,"three":3}`,
	}
	upperSeg := &rawSegment{
		keys: []string{"one"},
		raw:  `{"ONE":true,"keep":9}`,
	}

	for _, tc := range []struct {
		name     string
		fields   any
		segments []Segment
		want     string
	}{
		{
			name: "uppercase declared field hides lowercase segment member",
			fields: struct {
				One int `json:"ONE"`
			}{7},
			segments: []Segment{seg},
			want:     `{"ONE":7}`,
		},
		{
			name: "omitted uppercase declared field still hides lowercase segment member",
			fields: struct {
				One int `json:"ONE,omitempty"`
			}{},
			segments: []Segment{seg},
			want:     `{}`,
		},
		{
			name: "pointer to fields struct hides case-variant segment member",
			fields: &struct {
				One int `json:"ONE"`
			}{7},
			segments: []Segment{seg},
			want:     `{"ONE":7}`,
		},
		{
			name: "hiding preserves order of surviving segment members",
			fields: struct {
				One int `json:"ONE"`
			}{7},
			segments: []Segment{multiSeg},
			want:     `{"ONE":7,"two":2,"three":3}`,
		},
		{
			name: "lowercase declared field hides uppercase key emitted by segment",
			fields: struct {
				One int `json:"one"`
			}{7},
			segments: []Segment{upperSeg},
			want:     `{"one":7,"keep":9}`,
		},
		{
			name: "whitespace-padded segment output compacts cleanly",
			fields: struct {
				One int `json:"ONE"`
			}{7},
			segments: []Segment{
				&rawSegment{keys: []string{"one", "two"}, raw: " { \"one\" : true , \"two\" : 2 } "},
				&rawSegment{keys: []string{"empty"}, raw: " { } "},
			},
			want: `{"ONE":7,"two":2}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := MarshalFlat(tc.fields, tc.segments)
			if err != nil || string(got) != tc.want {
				t.Fatalf("MarshalFlat() = %s, %v; want %s", got, err, tc.want)
			}
		})
	}

	t.Run("non-object fields or segment rejected even on key overlap", func(t *testing.T) {
		var nilStruct *struct {
			One int `json:"one"`
		}
		if _, err := MarshalFlat(nilStruct, []Segment{seg}); err == nil || !strings.Contains(err.Error(), "does not encode to a JSON object") {
			t.Fatalf("nil fields pointer err = %v, want non-object error", err)
		}
		for name, badSeg := range map[string]Segment{
			"null segment":  &rawSegment{keys: []string{"one"}, raw: `null`},
			"array segment": &rawSegment{keys: []string{"one"}, raw: `[1]`},
			"nil segment":   nil,
		} {
			if _, err := MarshalFlat(struct {
				One int `json:"one"`
			}{1}, []Segment{badSeg}); err == nil || !strings.Contains(err.Error(), "does not encode to a JSON object") {
				t.Errorf("%s: err = %v, want non-object error", name, err)
			}
		}
	})
}

func TestUnmarshalSegmentsRejectsMalformedJSONWhenDroppingHidden(t *testing.T) {
	type stored struct {
		One    *bool `json:"one"`
		Hidden *bool `json:"hidden"`
	}
	var request struct {
		Hidden json.RawMessage `json:"hidden"`
	}

	for _, malformed := range []string{
		``,
		`  `,
		`{`,
		`{"hidden":1`,
		`{"hidden":1,"one":true`,
		`{"hidden":{"nested":[1,2]},"one":true`,
		`{"hidden":1,`,
		`{"hidden":1,}`,
		`{"hidden" 1}`,
		`{1:2}`,
		`{"hidden":1]`,
		`{"hidden":1,"one":true]`,
		`{"hidden":1,"one":true} trailing`,
		`{"hidden":1}{}`,
		`{"hidden":1} null`,
		`{"hidden":1},`,
		`{"hidden":1}}`,
		"{\"hidden\":1,\"one\":true}\x00",
		`null trailing`,
		`123 trailing`,
		`[1] trailing`,
	} {
		seg := &segOf[stored]{}
		err := UnmarshalSegments([]byte(malformed), &request, []Segment{seg})
		if err == nil {
			t.Errorf("UnmarshalSegments(%q) succeeded with %+v, want *json.SyntaxError", malformed, seg.v)
		} else {
			if errors.Is(err, io.EOF) {
				t.Errorf("UnmarshalSegments(%q) returned bare io.EOF (%v), want *json.SyntaxError", malformed, err)
			}
			var synErr *json.SyntaxError
			if !errors.As(err, &synErr) {
				t.Errorf("UnmarshalSegments(%q) err = %T (%v), want *json.SyntaxError", malformed, err, err)
			}
		}
		if seg.v.One != nil {
			t.Errorf("UnmarshalSegments(%q) mutated segment field to %v on error", malformed, *seg.v.One)
		}
	}

	// Valid object with surrounding whitespace still succeeds.
	seg := &segOf[stored]{}
	if err := UnmarshalSegments([]byte("  {\"hidden\":1,\"one\":true} \t\n "), &request, []Segment{seg}); err != nil {
		t.Fatalf("valid JSON with whitespace failed: %v", err)
	}
	if seg.v.One == nil || !*seg.v.One || seg.v.Hidden != nil {
		t.Fatalf("unexpected decoded segment = %+v", seg.v)
	}
}
