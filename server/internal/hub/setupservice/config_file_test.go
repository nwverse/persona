package setupservice

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

func TestFillMissing(t *testing.T) {
	dst, _ := httpauth.ParseJSONObject([]byte(`{"a":1,"admin":{"access":"lan"},"machines":[{"id":"x"}],"n":null}`))
	src, _ := httpauth.ParseJSONObject([]byte(`{"a":2,"admin":{"access":"any","first_setup":"code"},"machines":[],"b":3,"n":{"x":1}}`))
	if err := FillMissing(dst, src); err != nil {
		t.Fatal(err)
	}
	got, _ := dst.Indented()
	var v map[string]any
	_ = json.Unmarshal(got, &v)
	admin := v["admin"].(map[string]any)
	if v["a"] != float64(1) || v["b"] != float64(3) || admin["access"] != "lan" || admin["first_setup"] != "code" || len(v["machines"].([]any)) != 1 || v["n"] != nil {
		t.Fatalf("%s", got)
	}
}
