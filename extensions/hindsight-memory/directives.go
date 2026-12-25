package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var ruleKey = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,79}$`)
var bookSlug = regexp.MustCompile(`^(main-work|shared-work|leader-work|project-[a-z0-9][a-z0-9_-]{0,55})$`)

type directive struct {
	ID       string   `json:"id,omitempty"`
	Bank     string   `json:"bank_id,omitempty"`
	Name     string   `json:"name"`
	Content  string   `json:"content"`
	Priority int      `json:"priority"`
	Active   bool     `json:"is_active"`
	Tags     []string `json:"tags"`
}

func ruleTags(book, key string) []string {
	return []string{managedTag, "persona-rulebook:" + book, "persona-rule-key:" + key}
}

// A synthesis directive has the model's exact tag set. It never has a
// rulebook tag and cannot enter the conversation ledger.
func synthesisTags(target string) ([]string, error) {
	m := modelRecord{}
	switch {
	case target == "worker-pitfalls":
		m.Scope = scope{"global", "main"}
		m.Visibility = "shared_with_workers"
	case strings.HasPrefix(target, "project-status:") && modelProjectSlug.MatchString(strings.TrimPrefix(target, "project-status:")):
		m.Scope = scope{"project", strings.TrimPrefix(target, "project-status:")}
		m.Visibility = "assistant_only"
	default:
		return nil, errDenied
	}
	return m.tags(), nil
}

func (b *bank) directives(ctx context.Context, book, target string) (map[string]directive, error) {
	filter := "persona-rulebook:" + book
	var modelTags []string
	if target != "" {
		var err error
		modelTags, err = synthesisTags(target)
		if err != nil {
			return nil, err
		}
		filter = modelTags[1]
	} else if !bookSlug.MatchString(book) {
		return nil, errDenied
	}
	out := map[string]directive{}
	seen := map[string]bool{}
	total := -1
	for offset := 0; ; {
		var page struct {
			Items  []directive `json:"items"`
			Total  *int        `json:"total"`
			Offset int         `json:"offset"`
		}
		path := fmt.Sprintf("%s/directives?tags=%s&tags_match=all_strict&active_only=false&limit=100&offset=%d", b.path, url.QueryEscape(filter), offset)
		if err := b.client.request(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		if page.Total == nil || page.Offset != offset || page.Items == nil || total != -1 && total != *page.Total {
			return nil, errConflict
		}
		total = *page.Total
		for _, d := range page.Items {
			if d.Bank != b.id || !providerIDPattern.MatchString(d.ID) || seen[d.ID] {
				return nil, errConflict
			}
			seen[d.ID] = true
			var key string
			for _, tag := range d.Tags {
				if k, ok := strings.CutPrefix(tag, "persona-rule-key:"); ok {
					key = k
				}
			}
			tags := ruleTags(book, key)
			if target != "" {
				tags = modelTags
				key, _ = strings.CutPrefix(d.Name, target+".")
				if !strings.HasPrefix(d.Name, target+".") {
					continue
				}
			}
			if !ruleKey.MatchString(key) || len(d.Tags) != len(tags) || !hasTags(d.Tags, tags) {
				continue
			}
			if _, exists := out[key]; exists || d.Priority < 0 || d.Priority > 100 || strings.TrimSpace(d.Content) == "" {
				return nil, errConflict
			}
			d.Tags = tags
			out[key] = d
		}
		offset += len(page.Items)
		if offset == total {
			return out, nil
		}
		if offset > total || len(page.Items) == 0 {
			return nil, errConflict
		}
	}
}

func sameDirective(a, b directive) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Content == b.Content && a.Priority == b.Priority && a.Active == b.Active && slices.Equal(a.Tags, b.Tags)
}

// Read back through the same strict list filter even after a successful PATCH.
func (b *bank) putDirective(ctx context.Context, p ruleEdit, want directive) (directive, error) {
	method, path := http.MethodPost, b.path+"/directives"
	if want.ID != "" {
		method, path = http.MethodPatch, path+"/"+url.PathEscape(want.ID)
	}
	body := want
	body.ID, body.Bank = "", ""
	var saved directive
	if err := b.client.request(ctx, method, path, body, &saved); err != nil {
		return directive{}, err
	}
	if want.ID == "" {
		want.ID = saved.ID
	}
	rows, err := b.directives(ctx, p.Book, p.Target)
	if err != nil {
		return directive{}, err
	}
	if want.ID == "" || !sameDirective(rows[p.Key], want) {
		return directive{}, errConflict
	}
	return rows[p.Key], nil
}
