package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type compactStore struct{ values map[string]any }

func (s *compactStore) Setting(_ context.Context, key string, out any) (bool, error) {
	v, ok := s.values[key]
	if !ok {
		return false, nil
	}
	switch p := out.(type) {
	case *string:
		*p = v.(string)
	case *int:
		*p = v.(int)
	}
	return true, nil
}

func (s *compactStore) PutSetting(_ context.Context, key string, value any) error {
	s.values[key] = value
	return nil
}

func TestCompactReadDefaults(t *testing.T) {
	v := ReadCompact(context.Background(), &compactStore{values: map[string]any{}})
	if v.Mode != CompactInstructionsModeDefault || v.MaxBytes != DefaultCompactSummaryMaxBytes || v.Custom != "" {
		t.Fatalf("bad defaults: %+v", v)
	}
	if got := ReadCompact(context.Background(), nil); got.Mode != "default" || got.MaxBytes != 4096 {
		t.Fatalf("nil store must yield defaults: %+v", got)
	}
}

func TestCompactNormalizeMaxBytes(t *testing.T) {
	for _, tc := range []struct {
		n int
		p bool
		w int
	}{{0, false, 4096}, {0, true, 0}, {16384, true, 16384}, {100, true, 4096}, {99999, true, 4096}} {
		if got := NormalizeCompactSummaryMaxBytes(tc.n, tc.p); got != tc.w {
			t.Errorf("Normalize(%d,%v)=%d want %d", tc.n, tc.p, got, tc.w)
		}
	}
}

func TestCompactPrepareAndPersist(t *testing.T) {
	ctx := context.Background()
	st := &compactStore{values: map[string]any{}}

	mode, err := PrepareCompactSet(ctx, st, CompactInstructionsModeKey, json.RawMessage(`"none"`))
	if err != nil || !mode.changed || mode.after != "none" {
		t.Fatalf("prepare mode: %+v err=%v", mode, err)
	}
	if err := PersistCompactSet(ctx, st, mode); err != nil {
		t.Fatal(err)
	}
	if got := ReadCompact(ctx, st).Mode; got != "none" {
		t.Fatalf("persisted mode=%q", got)
	}

	zero, err := PrepareCompactSet(ctx, st, CompactSummaryMaxBytesKey, json.RawMessage(`0`))
	if err != nil || !zero.isInt || zero.intValue != 0 {
		t.Fatalf("prepare zero cap: %+v err=%v", zero, err)
	}
	if err := PersistCompactSet(ctx, st, zero); err != nil {
		t.Fatal(err)
	}
	if got := ReadCompact(ctx, st).MaxBytes; got != 0 {
		t.Fatalf("persisted cap=%d", got)
	}

	if _, err := PrepareCompactSet(ctx, st, CompactSummaryMaxBytesKey, json.RawMessage(`10`)); err == nil {
		t.Fatal("out-of-range cap must be rejected")
	}
	if _, err := PrepareCompactSet(ctx, st, CompactInstructionsModeKey, json.RawMessage(`"bogus"`)); err == nil {
		t.Fatal("bogus mode must be rejected")
	}
	custom, err := PrepareCompactSet(ctx, st, CompactInstructionsCustomKey, json.RawMessage(`"  RULE  "`))
	if err != nil || custom.After() != "RULE" {
		t.Fatalf("custom trim: %+v err=%v", custom, err)
	}
}

func TestCompactRenderDefaultClause(t *testing.T) {
	st := &compactStore{values: map[string]any{}}
	zh := RenderCompact(context.Background(), st, "zh-Hans")
	if want := "压缩摘要必须使用简体中文（≤4KB，勿改用英文）"; !strings.Contains(zh, want) {
		t.Fatalf("default zh render missing %q:\n%s", want, zh)
	}
}
