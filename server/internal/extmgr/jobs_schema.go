package extmgr

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/santhosh-tekuri/jsonschema/v5"
)

// Compile only the installed schema. Neither remote nor local external
// references may cause I/O on behalf of a supervised job.
func validStatusArgs(schema, args []byte) bool {
	if len(args) > 2048 || !json.Valid(args) || !json.Valid(schema) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var obj map[string]any
	if dec.Decode(&obj) != nil || obj == nil {
		return false
	}
	c := jsonschema.NewCompiler()
	c.LoadURL = func(string) (io.ReadCloser, error) { return nil, errJobArgs }
	const name = "https://example.invalid/status.json"
	if c.AddResource(name, bytes.NewReader(schema)) != nil {
		return false
	}
	compiled, err := c.Compile(name)
	return err == nil && compiled.Validate(obj) == nil
}
