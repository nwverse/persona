package writeprofile

import (
	"reflect"
	"testing"
)

func TestApply(t *testing.T) {
	t.Run("verified off sends false plus generation when supported", func(t *testing.T) {
		params := map[string]any{}
		Apply(params, New(false, true, 42, nil), true)
		if params["assistant_write_boundary"] != false {
			t.Fatalf("boundary = %v, want false", params["assistant_write_boundary"])
		}
		if params["assistant_write_generation"] != int64(42) {
			t.Fatalf("generation = %v, want 42", params["assistant_write_generation"])
		}
	})

	t.Run("unverified or zero generation never carries authority generation", func(t *testing.T) {
		for _, p := range []Profile{New(false, false, 42, nil), New(false, true, 0, nil)} {
			params := map[string]any{}
			Apply(params, p, true)
			if _, ok := params["assistant_write_generation"]; ok {
				t.Fatalf("profile %+v leaked a generation: %v", p, params)
			}
		}
	})

	t.Run("runtime without profile caps omits only generation", func(t *testing.T) {
		params := map[string]any{}
		roots := []string{"/tmp/root"}
		Apply(params, New(true, true, 7, roots), false)
		if params["assistant_write_boundary"] != true {
			t.Fatalf("boundary = %v, want true", params["assistant_write_boundary"])
		}
		if _, ok := params["assistant_write_generation"]; ok {
			t.Fatal("generation sent to a runtime without profile caps")
		}
		if got := params["assistant_sandbox"]; !reflect.DeepEqual(got, roots) {
			t.Fatalf("sandbox = %#v, want %#v (old boundary cap still carries it)", got, roots)
		}
	})

	t.Run("active profile carries sandbox", func(t *testing.T) {
		params := map[string]any{}
		roots := []string{"/a", "/b"}
		Apply(params, New(true, true, 9, roots), true)
		if got := params["assistant_sandbox"]; !reflect.DeepEqual(got, roots) {
			t.Fatalf("sandbox = %#v, want %#v", got, roots)
		}
	})
}
