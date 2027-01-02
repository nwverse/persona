package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const (
	maxHTTPReviewJSONTokens = 4096
	maxToolArgsJSONTokens   = 4096
	maxReviewJSONTokens     = 8192
)

type jsonTokenBudget struct {
	used int
	max  int
}

func (b *jsonTokenBudget) spend() error {
	b.used++
	if b.max > 0 && b.used > b.max {
		return errors.New("JSON value count exceeds limit")
	}
	return nil
}

// validateJSONObjectTokens bounds the number of JSON tokens, nesting depth and
// named array sizes before a request or model reply is decoded into Go slices.
// It rejects payloads that would otherwise expand a small body into hundreds of
// thousands of decoded items while leaving ordinary payloads unchanged.
func validateJSONObjectTokens(raw []byte, maxTokens int, maxArrayItems map[string]int) error {
	return validateJSONObjectReader(bytes.NewReader(raw), maxTokens, maxArrayItems)
}

func validateJSONStringTokens(raw string, maxTokens int, maxArrayItems map[string]int) error {
	return validateJSONObjectReader(strings.NewReader(raw), maxTokens, maxArrayItems)
}

func validateJSONObjectReader(r io.Reader, maxTokens int, maxArrayItems map[string]int) error {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	budget := &jsonTokenBudget{max: maxTokens}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if err := budget.spend(); err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("JSON value must be an object")
	}
	if err := validateJSONObjectBody(dec, 1, budget, maxArrayItems); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON")
		}
		return err
	}
	return nil
}

func validateJSONObjectBody(dec *json.Decoder, depth int, budget *jsonTokenBudget, maxArrayItems map[string]int) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeds limit")
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if err := budget.spend(); err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("invalid JSON object key")
		}
		maxItems := 0
		for limitKey, limit := range maxArrayItems {
			if strings.EqualFold(limitKey, key) {
				maxItems = limit
				break
			}
		}
		if err := validateJSONValue(dec, depth+1, budget, maxArrayItems, maxItems); err != nil {
			return err
		}
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if err := budget.spend(); err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '}' {
		return errors.New("expected closing object delimiter")
	}
	return nil
}

func validateJSONValue(dec *json.Decoder, depth int, budget *jsonTokenBudget, maxArrayItems map[string]int, maxItems int) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeds limit")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if err := budget.spend(); err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return validateJSONObjectBody(dec, depth, budget, maxArrayItems)
	case '[':
		items := 0
		for dec.More() {
			items++
			if maxItems > 0 && items > maxItems {
				return errors.New("JSON collection exceeds limit")
			}
			if err := validateJSONValue(dec, depth+1, budget, nil, 0); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if err := budget.spend(); err != nil {
			return err
		}
		endDelim, ok := end.(json.Delim)
		if !ok || endDelim != ']' {
			return errors.New("expected closing array delimiter")
		}
		return nil
	default:
		return errors.New("unexpected JSON delimiter")
	}
}
