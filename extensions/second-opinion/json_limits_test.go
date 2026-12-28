package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

func TestValidateJSONObjectTokensBoundaries(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		maxTokens int
		limits    map[string]int
		wantErr   bool
	}{
		{"empty object", `{}`, 64, nil, false},
		{"object within budget", `{"kind":"plan","files":[]}`, 64, map[string]int{"files": 8}, false},
		{"large single string within token budget", `{"text":"` + strings.Repeat("a", 200000) + `"}`, 64, nil, false},
		{"non-object array", `[]`, 64, nil, true},
		{"null root", `null`, 64, nil, true},
		{"string root", `"x"`, 64, nil, true},
		{"number root", `1`, 64, nil, true},
		{"trailing object", `{}{}`, 64, nil, true},
		{"trailing number", `{} 1`, 64, nil, true},
		{"malformed JSON", `{"a":`, 64, nil, true},
		{"token limit exceeded", `{"a":[1,2,3]}`, 5, nil, true},
		{"collection at limit", `{"files":[{},{},{},{}]}`, 64, map[string]int{"files": 4}, false},
		{"collection over limit", `{"files":[{},{},{},{},{}]}`, 64, map[string]int{"files": 4}, true},
		{"nested collection over limit", `{"result":{"snapshot":{"files":[{},{},{},{},{}]}}}`, 64, map[string]int{"files": 4}, true},
		{"nested collection within limit", `{"result":{"snapshot":{"files":[{},{}]}}}`, 64, map[string]int{"files": 2}, false},
		{"depth at limit", `{"a":` + strings.Repeat("[", maxJSONDepth-2) + "0" + strings.Repeat("]", maxJSONDepth-2) + `}`, 4096, nil, false},
		{"depth over limit", `{"a":` + strings.Repeat("[", maxJSONDepth-1) + "0" + strings.Repeat("]", maxJSONDepth-1) + `}`, 4096, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateJSONObjectTokens([]byte(tc.raw), tc.maxTokens, tc.limits)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateJSONObjectTokens error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateJSONObjectTokensSeededProperties(t *testing.T) {
	var accepted, collectionRejected, tokenAccepted, tokenRejected, rootRejected, trailingRejected, depthAccepted, depthRejected int
	for seed := uint64(1); seed <= 16; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		for step := 0; step < 24; step++ {
			limit := 1 + rng.IntN(8)
			count := rng.IntN(limit + 4)
			var b strings.Builder
			b.WriteString(`{"kind":"plan","pad":"` + strings.Repeat("p", rng.IntN(64)) + `","result":{"snapshot":{"files":[`)
			for i := 0; i < count; i++ {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteString("{}")
			}
			b.WriteString(`]}}}`)
			err := validateJSONObjectTokens([]byte(b.String()), 4096, map[string]int{"files": limit})
			if count <= limit {
				if err != nil {
					t.Fatalf("seed %d step %d: rejected %d files with limit %d: %v", seed, step, count, limit, err)
				}
				accepted++
			} else {
				if err == nil {
					t.Fatalf("seed %d step %d: accepted %d files with limit %d", seed, step, count, limit)
				}
				collectionRejected++
			}

			// {"a":[0,...]} has 5+n tokens (root, key, array delimiters, n numbers).
			n := rng.IntN(9)
			budget := 3 + rng.IntN(12)
			raw := `{"a":[` + strings.TrimSuffix(strings.Repeat("0,", n), ",") + `]}`
			err = validateJSONObjectTokens([]byte(raw), budget, nil)
			if 5+n <= budget {
				if err != nil {
					t.Fatalf("seed %d step %d: rejected %d tokens with budget %d: %v", seed, step, 5+n, budget, err)
				}
				tokenAccepted++
			} else {
				if err == nil {
					t.Fatalf("seed %d step %d: accepted %d tokens with budget %d", seed, step, 5+n, budget)
				}
				tokenRejected++
			}

			root := []string{`[]`, `null`, `"x"`, `42`, `true`}[rng.IntN(5)]
			if err := validateJSONObjectTokens([]byte(root), 64, nil); err == nil {
				t.Fatalf("seed %d step %d: accepted non-object root %s", seed, step, root)
			}
			rootRejected++

			if err := validateJSONObjectTokens([]byte(`{} `+root), 64, nil); err == nil {
				t.Fatalf("seed %d step %d: accepted trailing %s", seed, step, root)
			}
			trailingRejected++

			depth := 1 + rng.IntN(maxJSONDepth)
			nested := `{"a":` + strings.Repeat("[", depth) + "0" + strings.Repeat("]", depth) + `}`
			err = validateJSONObjectTokens([]byte(nested), 4096, nil)
			if depth+2 <= maxJSONDepth {
				if err != nil {
					t.Fatalf("seed %d step %d: rejected depth %d: %v", seed, step, depth, err)
				}
				depthAccepted++
			} else {
				if err == nil {
					t.Fatalf("seed %d step %d: accepted depth %d", seed, step, depth)
				}
				depthRejected++
			}
		}
	}
	if accepted == 0 || collectionRejected == 0 || tokenAccepted == 0 || tokenRejected == 0 ||
		rootRejected == 0 || trailingRejected == 0 || depthAccepted == 0 || depthRejected == 0 {
		t.Fatalf("vacuous property run: accepted=%d collectionRejected=%d tokenAccepted=%d tokenRejected=%d rootRejected=%d trailingRejected=%d depthAccepted=%d depthRejected=%d",
			accepted, collectionRejected, tokenAccepted, tokenRejected, rootRejected, trailingRejected, depthAccepted, depthRejected)
	}
}

func TestValidateJSONObjectTokensMatchesDecoderCaseFolding(t *testing.T) {
	objectItems := func(count int) string {
		return strings.TrimSuffix(strings.Repeat("{},", count), ",")
	}
	stringItems := func(count int) string {
		parts := make([]string, count)
		for i := range parts {
			parts[i] = fmt.Sprintf(`"f%d.go"`, i)
		}
		return strings.Join(parts, ",")
	}
	for _, key := range []string{"files", "Files", "FILES", "File\u017f", "FILE\u017f"} {
		for _, count := range []int{maxContextFiles, maxContextFiles + 1} {
			raw := `{"kind":"plan","result":{"snapshot":{"` + key + `":[` + objectItems(count) + `]}}}`
			err := validateJSONObjectTokens([]byte(raw), maxHTTPReviewJSONTokens, map[string]int{"files": maxContextFiles})
			if count <= maxContextFiles && err != nil {
				t.Fatalf("key %q count %d rejected: %v", key, count, err)
			}
			if count > maxContextFiles && err == nil {
				t.Fatalf("key %q count %d accepted over limit", key, count)
			}
		}
	}
	for _, key := range []string{"context_files", "Context_Files", "CONTEXT_FILES", "Context_File\u017f", "CONTEXT_FILE\u017f"} {
		for _, count := range []int{maxContextFiles, maxContextFiles + 1} {
			raw := `{"kind":"plan","plan_id":"plan-1","` + key + `":[` + stringItems(count) + `]}`
			err := validateJSONObjectTokens([]byte(raw), maxToolArgsJSONTokens, map[string]int{"context_files": maxContextFiles})
			if count <= maxContextFiles && err != nil {
				t.Fatalf("key %q count %d rejected: %v", key, count, err)
			}
			if count > maxContextFiles && err == nil {
				t.Fatalf("key %q count %d accepted over limit", key, count)
			}
		}
	}
}
