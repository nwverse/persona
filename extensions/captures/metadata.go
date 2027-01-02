package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxProjectBytes matches the knowledge base's bounded source identifiers. Its project slugs come from kb.Slug and
// keep letters and digits of every script, so the ASCII document-ID alphabet must not be reused here.
const maxProjectBytes = 120

// validKBProject reports whether a nonempty project value is one safe path component. Internal dot-dot sequences are
// rejected as well as exact traversal components. The knowledge base still resolves the slug when filing; this
// extension has no project read grant.
func validKBProject(project string) bool {
	if project == "" || len(project) > maxProjectBytes || !utf8.ValidString(project) ||
		strings.Contains(project, "..") || strings.ContainsAny(project, "/\\") {
		return false
	}
	first, _ := utf8.DecodeRuneInString(project)
	last, _ := utf8.DecodeLastRuneInString(project)
	if !projectWordRune(first) || !projectWordRune(last) {
		return false
	}
	for _, r := range project {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
		if projectWordRune(r) {
			continue
		}
		switch r {
		case '.', '_', '-', '@', '+':
		default:
			return false
		}
	}
	return true
}

func projectWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

// The empty string means that no project was supplied, both on create and as the unfiltered history query.
func validateProject(project string) error {
	if project != "" && !validKBProject(project) {
		return invalidCapture("project")
	}
	return nil
}

// normalizeTags validates document tags and removes exact duplicates in first-seen order. An empty array and an omitted
// array both normalize to nil, so the durable JSON and the writer see the same absent value.
func normalizeTags(tags []string) ([]string, error) {
	if len(tags) > 32 {
		return nil, invalidCapture("tags")
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		if tag == "" || strings.TrimSpace(tag) != tag || !utf8.ValidString(tag) ||
			utf8.RuneCountInString(tag) > 64 || strings.ContainsFunc(tag, unicode.IsControl) {
			return nil, invalidCapture("tags")
		}
		if _, duplicate := seen[tag]; duplicate {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func validateMetadata(project string, tags []string) error {
	if err := validateProject(project); err != nil {
		return err
	}
	_, err := normalizeTags(tags)
	return err
}

func (c Capture) validateMetadata() error {
	if c.AutoTag != nil && !*c.AutoTag && (c.Status == StatusNew || c.Classification.Tagged) {
		return invalidCapture("auto_tag")
	}
	return validateMetadata(c.Project, c.Tags)
}

func nonCanonicalMetadataKey(key string) bool {
	for _, name := range []string{"project", "tags", "auto_tag"} {
		if key != name && strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

// Check before unmarshaling into a struct. The default decoder accepts duplicate
// and case-folded field names and turns null into a zero value. Unknown fields
// remain readable across versions. The caller decodes the complete object next.
func validMetadataJSON(raw []byte) bool {
	if hasUnpairedUTF16Surrogate(raw) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for dec.More() {
		key, err := decodeStrictString(dec)
		folded := canonicalCaseFold(key)
		if err != nil || nonCanonicalMetadataKey(key) || seen[folded] {
			return false
		}
		seen[folded] = true
		switch key {
		case "project":
			project, err := decodeStrictString(dec)
			if err != nil || validateProject(project) != nil {
				return false
			}
		case "tags":
			tags, err := decodeStrictStringSlice(dec)
			if err != nil {
				return false
			}
			if _, err := normalizeTags(tags); err != nil {
				return false
			}
		case "auto_tag":
			if _, err := decodeStrictBool(dec); err != nil {
				return false
			}
		default:
			if skipStrictJSONValue(dec, 1) != nil {
				return false
			}
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	return true
}

// UI values are strings. Tags use a JSON array so punctuation stays unambiguous.
func saveMetadata(values map[string]string, in *CreateInput) error {
	in.Project = values["project"]
	if err := validateProject(in.Project); err != nil {
		return err
	}
	if raw, ok := values["auto_tag"]; ok {
		if raw != "true" && raw != "false" {
			return invalidCapture("auto_tag")
		}
		in.AutoTag = boolPointer(raw == "true")
	}
	if raw, ok := values["tags"]; ok {
		if !utf8.ValidString(raw) || hasUnpairedUTF16Surrogate([]byte(raw)) {
			return invalidCapture("tags")
		}
		dec := json.NewDecoder(strings.NewReader(raw))
		tags, err := decodeStrictStringSlice(dec)
		if err != nil {
			return invalidCapture("tags")
		}
		if _, err := dec.Token(); err != io.EOF {
			return invalidCapture("tags")
		}
		tags, err = normalizeTags(tags)
		if err != nil {
			return err
		}
		in.Tags = tags
	}
	return nil
}
