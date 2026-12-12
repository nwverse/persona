package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestPersonalTodoDetailsAndLedgerEditRollBackTogether(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	now := time.Now().UTC()
	todo := TodoRow{ID: "legacy-note", Title: "An existing note", CreatedAt: now, UpdatedAt: now}
	if err := d.CreateTodo(ctx, todo); err != nil {
		t.Fatal(err)
	}
	_, err := d.EditTodo(ctx, todo.ID, TodoEdit{
		Title: new("A changed title"), PersonalFields: &PersonalTodoFieldsEdit{Checklist: json.RawMessage(`{`)},
	}, now)
	if err == nil {
		t.Fatal("invalid JSONB unexpectedly committed")
	}
	item, err := d.GetTodo(ctx, todo.ID)
	if err != nil || item.Title != todo.Title {
		t.Fatalf("ledger row after rollback: %+v, %v", item, err)
	}
	details, err := d.PersonalTodoDetails(ctx, []string{todo.ID})
	if err != nil || len(details) != 0 {
		t.Fatalf("checklist details after rollback: %+v, %v", details, err)
	}
}

func TestPersonalTodoMigration(t *testing.T) {
	files, err := fs.Glob(migrations, "migrations/manager/*_personal_todos.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("personal to-do manager migration: %v, %v", files, err)
	}
	if !slices.Contains(ManagerTables(), "pt_items") || slices.Contains(HubTables(), "pt_items") {
		t.Fatal("pt_items must belong to the manager")
	}
	version, err := migrationVersion(path.Base(files[0]))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < version }, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id, title) VALUES ('legacy-item', 'An existing note')`); err != nil {
		t.Fatal(err)
	}
	const read = `SELECT to_jsonb(todos) FROM todos WHERE id = 'legacy-item'`
	var before, after []byte
	if err := d.pool.QueryRow(ctx, read).Scan(&before); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	row := TodoRow{ID: "personal-item", Title: "Buy milk", CreatedAt: now, UpdatedAt: now}
	if err := d.CreatePersonalTodo(ctx, row, PersonalTodoFieldsEdit{}); err == nil {
		t.Fatal("capture succeeded without its membership table")
	}
	var exists bool
	if err := d.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM todos WHERE id = $1)`, row.ID).Scan(&exists); err != nil || exists {
		t.Fatalf("failed capture left a todo: %v, %v", exists, err)
	}
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v <= version }, nil)); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, read).Scan(&after); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("legacy row after upgrade = %s, want %s, err = %v", after, before, err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO pt_items (todo_id) VALUES ('legacy-item')`); err != nil {
		t.Fatal(err)
	}
	detailFiles, err := fs.Glob(migrations, "migrations/manager/*_personal_todo_details.sql")
	if err != nil || len(detailFiles) != 1 {
		t.Fatalf("personal checklist details migration: %v, %v", detailFiles, err)
	}
	detailVersion, err := migrationVersion(path.Base(detailFiles[0]))
	if err != nil {
		t.Fatal(err)
	}
	// The details arrive late, after every other migration; the storage checks on their tables (#21857) can only come
	// with them or after, never before, so they stay out of the earlier pass too.
	checkFiles, err := fs.Glob(migrations, "migrations/manager/*_personal_todo_storage_checks.sql")
	if err != nil || len(checkFiles) != 1 {
		t.Fatalf("personal to-do storage checks migration: %v, %v", checkFiles, err)
	}
	checkVersion, err := migrationVersion(path.Base(checkFiles[0]))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v != detailVersion && v != checkVersion }, nil)); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, read).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return true }, nil)); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, read).Scan(&after); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("legacy row after checklist details upgrade = %s, want %s, err = %v", after, before, err)
	}
	if err := d.CreatePersonalTodo(ctx, row, PersonalTodoFieldsEdit{}); err != nil {
		t.Fatal(err)
	}
	ids := []string{"legacy-item", row.ID}
	details, err := d.PersonalTodoDetails(ctx, ids)
	if err != nil || len(details) != 2 {
		t.Fatalf("personal details = %v, err = %v", details, err)
	}
	for _, id := range ids {
		fields := details[id]
		if fields.Section != "" || string(fields.Checklist) != "[]" || string(fields.Handoffs) != "[]" ||
			string(fields.MaterialReceipts) != "{}" {
			t.Fatalf("defaults for %s = %+v", id, fields)
		}
	}
	if _, err := d.pool.Exec(ctx, `DELETE FROM todos WHERE id = ANY($1)`, ids); err != nil {
		t.Fatal(err)
	}
	if details, err := d.PersonalTodoDetails(ctx, ids); err != nil || len(details) != 0 {
		t.Fatalf("details after deletion = %v, err = %v", details, err)
	}
}

func TestMergePersonalTodoMaterialReceipts(t *testing.T) {
	const key = "https://docs.feishu.cn/docx/Doc"
	decode := func(t *testing.T, raw json.RawMessage) map[string]personalTodoMaterialReceipt {
		t.Helper()
		var receipts map[string]personalTodoMaterialReceipt
		if err := json.Unmarshal(raw, &receipts); err != nil {
			t.Fatal(err)
		}
		return receipts
	}

	t.Run("late verified receipt keeps stored evidence", func(t *testing.T) {
		stored := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc?from=new",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"r2","digest_id":"digest-2",
			"verified_at":"2026-12-11T13:01:00Z"}}`)
		late := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc?from=old",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"r1","digest_id":"digest-1",
			"verified_at":"2026-12-11T04:00:00Z"}}`)
		got, err := mergePersonalTodoMaterialReceipts(stored, late)
		if err != nil {
			t.Fatal(err)
		}
		doc := decode(t, got)[key]
		if doc.ReadRevision != "r2" || doc.DigestID != "digest-2" || doc.URL != "https://docs.feishu.cn/docx/Doc?from=new" {
			t.Fatalf("late receipt regressed stored evidence: %+v", doc)
		}
	})

	t.Run("unverified receipt never replaces a verified one", func(t *testing.T) {
		stored := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc?from=new",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"r2","digest_id":"digest-2",
			"verified_at":"2026-12-11T13:01:00Z"}}`)
		unverified := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc"}}`)
		got, err := mergePersonalTodoMaterialReceipts(stored, unverified)
		if err != nil {
			t.Fatal(err)
		}
		doc := decode(t, got)[key]
		if doc.ReadRevision != "r2" || doc.DigestID != "digest-2" || doc.URL != "https://docs.feishu.cn/docx/Doc?from=new" {
			t.Fatalf("unverified receipt replaced a verified one: %+v", doc)
		}
	})

	t.Run("new source is added", func(t *testing.T) {
		stored := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc"}}`)
		fresh := json.RawMessage(`{"https://docs.larksuite.com/wiki/New":{"url":"https://docs.larksuite.com/wiki/New",
			"canonical_ref":"https://docs.larksuite.com/wiki/New"}}`)
		got, err := mergePersonalTodoMaterialReceipts(stored, fresh)
		if err != nil {
			t.Fatal(err)
		}
		receipts := decode(t, got)
		if len(receipts) != 2 || receipts["https://docs.larksuite.com/wiki/New"].CanonicalRef == "" {
			t.Fatalf("new source was not added: %+v", receipts)
		}
	})

	t.Run("revision advances without timestamps", func(t *testing.T) {
		first := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"r1"}}`)
		second := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"r2"}}`)
		advanced, err := mergePersonalTodoMaterialReceipts(first, second)
		if err != nil {
			t.Fatal(err)
		}
		if got := decode(t, advanced)[key].ReadRevision; got != "r2" {
			t.Fatalf("revision did not advance: %q", got)
		}
		late := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"r1"}}`)
		kept, err := mergePersonalTodoMaterialReceipts(advanced, late)
		if err != nil {
			t.Fatal(err)
		}
		if got := decode(t, kept)[key].ReadRevision; got != "r2" {
			t.Fatalf("late r1 regressed r2 without timestamps: %q", got)
		}
	})

	t.Run("lower revision never wins through a later timestamp", func(t *testing.T) {
		stored := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"rev:2",
			"verified_at":"2026-12-11T04:00:00Z"}}`)
		lower := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"rev:1",
			"verified_at":"2026-12-11T13:01:00Z"}}`)
		got, err := mergePersonalTodoMaterialReceipts(stored, lower)
		if err != nil {
			t.Fatal(err)
		}
		if doc := decode(t, got)[key]; doc.ReadRevision != "rev:2" || doc.VerifiedAt == nil || !doc.VerifiedAt.Equal(time.Date(2026, 12, 11, 4, 0, 0, 0, time.UTC)) {
			t.Fatalf("lower revision won through a later timestamp: %+v", doc)
		}
	})

	t.Run("opaque revisions keep timestamp ordering", func(t *testing.T) {
		stored := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"sha-new",
			"verified_at":"2026-12-11T13:01:00Z"}}`)
		stale := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"sha-old",
			"verified_at":"2026-12-11T04:00:00Z"}}`)
		got, err := mergePersonalTodoMaterialReceipts(stored, stale)
		if err != nil {
			t.Fatal(err)
		}
		if doc := decode(t, got)[key]; doc.ReadRevision != "sha-new" {
			t.Fatalf("stale opaque revision regressed stored evidence: %+v", doc)
		}
	})

	t.Run("unknown fields are preserved", func(t *testing.T) {
		stored := json.RawMessage(`{"` + key + `":{"url":"https://docs.feishu.cn/docx/Doc",
			"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"r2","source_note":"kept"}}`)
		fresh := json.RawMessage(`{"https://docs.larksuite.com/wiki/New":{"url":"https://docs.larksuite.com/wiki/New",
			"canonical_ref":"https://docs.larksuite.com/wiki/New","source_note":"new"}}`)
		got, err := mergePersonalTodoMaterialReceipts(stored, fresh)
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]map[string]any
		if err := json.Unmarshal(got, &raw); err != nil {
			t.Fatal(err)
		}
		if raw[key]["source_note"] != "kept" || raw["https://docs.larksuite.com/wiki/New"]["source_note"] != "new" {
			t.Fatalf("unknown fields were dropped: %s", got)
		}
	})
}

func TestPersonalTodoStrictReceiptPrecedence(t *testing.T) {
	const canonical = "https://docs.feishu.cn/docx/Material"
	earlier := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Hour)
	for _, test := range []struct {
		name, prior, incoming, digest, wantRevision, wantDigest string
		stamp, wantStamp                                        *time.Time
	}{
		{"lower bare number", "142", "141", "new", "142", "digest-2", &later, &earlier},
		{"higher but unverified", "r142", "r143", "unverified-143", "r142", "digest-2", nil, &earlier},
		{"same revision missing digest", "r2", "r2", "", "r2", "digest-2", &later, &later},
		{"same normalized revision missing digest", "r2", "rev-002", "", "rev-002", "digest-2", &later, &later},
		{"higher revision missing digest", "r2", "r3", "", "r3", "", &later, &later},
		{"mixed prefixes lower", "rev-142", "v141", "new", "rev-142", "digest-2", &later, &earlier},
		{"mixed prefixes higher", "v142", "rev:143", "", "rev:143", "", &earlier, &earlier},
		{"higher number beyond native range", "r99999999999999999999", "rev100000000000000000000", "", "rev100000000000000000000", "", &earlier, &earlier},
		{"same opaque revision and timestamp retain evidence", "commit-a", "commit-a", "", "commit-a", "digest-2", &earlier, &earlier},
		{"same opaque revision at new timestamp drops old evidence", "commit-a", "commit-a", "", "commit-a", "", &later, &later},
		{"new opaque revision drops old evidence", "commit-a", "commit-b", "", "commit-b", "", &later, &later},
		{"equal freshness across URLs", "r2", "r2", "other-digest", "r2", "digest-2", &earlier, &earlier},
	} {
		t.Run(test.name, func(t *testing.T) {
			wiki := "https://docs.feishu.cn/wiki/Material"
			stored, err := json.Marshal(map[string]personalTodoMaterialReceipt{wiki: {
				URL: wiki, CanonicalRef: " " + canonical + "?from=wiki ", ReadRevision: test.prior, DigestID: "digest-2", VerifiedAt: &earlier,
			}})
			if err != nil {
				t.Fatal(err)
			}
			incoming, err := json.Marshal(map[string]personalTodoMaterialReceipt{canonical: {
				URL: canonical, CanonicalRef: canonical, ReadRevision: test.incoming, DigestID: test.digest, VerifiedAt: test.stamp,
			}})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := mergePersonalTodoMaterialReceipts(stored, incoming)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]personalTodoMaterialReceipt
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			receipt := got[canonical]
			if len(got) != 1 || receipt.ReadRevision != test.wantRevision || receipt.DigestID != test.wantDigest ||
				receipt.VerifiedAt == nil || !receipt.VerifiedAt.Equal(*test.wantStamp) || len(receipt.URLAliases) != 1 {
				t.Fatalf("stored receipt regressed or duplicated: %s", raw)
			}
			reversed, err := mergePersonalTodoMaterialReceipts(incoming, stored)
			if err != nil || !bytes.Equal(raw, reversed) {
				t.Fatalf("receipt merge depends on delivery order: %s vs %s, %v", raw, reversed, err)
			}
			replay, err := mergePersonalTodoMaterialReceipts(raw, incoming)
			if err != nil || !bytes.Equal(raw, replay) {
				t.Fatalf("receipt replay changed data: %s vs %s, %v", raw, replay, err)
			}
		})
	}
}

func TestPersonalTodoMaterialThreeAliases(t *testing.T) {
	const ref = "https://docs.feishu.cn/docx/Canonical"
	const first = `{"a":{"url":"https://docs.feishu.cn/wiki/a","canonical_ref":"` + ref + `","read_revision":"r2","digest_id":"digest-a","hint":"z","extra":{"b":2}}}`
	const second = `{"b":{"url":"https://docs.feishu.cn/wiki/b","canonical_ref":"` + ref + `","read_revision":"r2","digest_id":"digest-b","hint":"a","extra":{"b":1}}}`
	const third = `{"c":{"url":"https://docs.feishu.cn/wiki/c","canonical_ref":"` + ref + `","read_revision":"rev-02","hint":"","extra":null}}`
	join := func(left, right json.RawMessage) json.RawMessage {
		t.Helper()
		joined, err := mergePersonalTodoMaterialReceipts(left, right)
		if err != nil {
			t.Fatal(err)
		}
		return joined
	}
	values := []json.RawMessage{json.RawMessage(first), json.RawMessage(second), json.RawMessage(third)}
	want := join(join(values[0], values[1]), values[2])
	for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		left, middle, right := values[order[0]], values[order[1]], values[order[2]]
		for _, result := range []json.RawMessage{join(join(left, middle), right), join(left, join(middle, right))} {
			if !bytes.Equal(want, result) || !bytes.Equal(result, join(result, result)) {
				t.Fatalf("permutation %v produced %s, want %s", order, result, want)
			}
		}
	}
	var fields map[string]map[string]json.RawMessage
	if err := json.Unmarshal(want, &fields); err != nil {
		t.Fatal(err)
	}
	row := fields[ref]
	if len(fields) != 1 || string(row["url"]) != `"https://docs.feishu.cn/wiki/c"` ||
		string(row["digest_id"]) != `"digest-a"` || string(row["hint"]) != `"a"` ||
		string(row["extra"]) != `{"b":1}` || string(row["url_aliases"]) != `["https://docs.feishu.cn/wiki/a","https://docs.feishu.cn/wiki/b"]` {
		t.Fatalf("unexpected aggregate: %s", want)
	}
}

func TestPersonalTodoMaterialRevisionClasses(t *testing.T) {
	const ref = "https://docs.feishu.cn/docx/Canonical"
	early := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	middle, late := early.Add(time.Hour), early.Add(2*time.Hour)
	for _, test := range []struct {
		name, revision, digest string
		revisions              [3]string
		times                  [3]*time.Time
	}{
		{name: "trimmed opaque", revision: "alpha", digest: "dA", revisions: [3]string{" alpha", "Beta", "alpha "}},
		{name: "normalized numeric", revision: "rev:01", digest: "dA", revisions: [3]string{" r1 ", "rev:01", "rev:01 "}, times: [3]*time.Time{&early, &middle, &late}},
		{name: "opaque timestamp boundary", revision: "sha-a", revisions: [3]string{"sha-a", "sha-b", "sha-a"}, times: [3]*time.Time{&early, &middle, &late}},
		{name: "blank revision timestamp boundary", revisions: [3]string{"", "   ", "\t"}, times: [3]*time.Time{&early, &middle, &late}},
	} {
		t.Run(test.name, func(t *testing.T) {
			join := func(left, right json.RawMessage) json.RawMessage {
				t.Helper()
				out, err := mergePersonalTodoMaterialReceipts(left, right)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			var values [3]json.RawMessage
			for index, revision := range test.revisions {
				raw, err := json.Marshal(map[string]personalTodoMaterialReceipt{"input": {
					URL:          " https://docs.feishu.cn/wiki/" + []string{"a", "b", "c"}[index] + " ",
					CanonicalRef: ref, ReadRevision: revision, VerifiedAt: test.times[index],
					DigestID: []string{" dA ", "dB", " "}[index],
				}})
				if err != nil {
					t.Fatal(err)
				}
				values[index] = raw
			}
			want := join(join(values[0], values[1]), values[2])
			var receipts map[string]personalTodoMaterialReceipt
			if err := json.Unmarshal(want, &receipts); err != nil {
				t.Fatal(err)
			}
			row := receipts[ref]
			if row.URL != "https://docs.feishu.cn/wiki/c" || row.ReadRevision != test.revision || row.DigestID != test.digest {
				t.Fatalf("unexpected winner: %s", want)
			}
			for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
				left, middle, right := values[order[0]], values[order[1]], values[order[2]]
				for _, got := range []json.RawMessage{join(join(left, middle), right), join(left, join(middle, right))} {
					if !bytes.Equal(got, want) {
						t.Fatalf("permutation %v produced %s, want %s", order, got, want)
					}
				}
			}
		})
	}
}

func TestPersonalTodoMaterialReceiptsUpsertKeepsFreshestEvidence(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	now := time.Now().UTC()
	row := TodoRow{ID: "receipt-source", Title: "Review", Notes: "https://docs.feishu.cn/docx/Doc", CreatedAt: now, UpdatedAt: now}
	const first = `{"https://docs.feishu.cn/docx/Doc":{"url":"https://docs.feishu.cn/docx/Doc?from=new",
		"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"r2","digest_id":"digest-2",
		"verified_at":"2026-12-11T13:01:00Z"}}`
	if err := d.CreatePersonalTodo(ctx, row, PersonalTodoFieldsEdit{MaterialReceipts: json.RawMessage(first)}); err != nil {
		t.Fatal(err)
	}
	const late = `{"https://docs.feishu.cn/docx/Doc":{"url":"https://docs.feishu.cn/docx/Doc?from=old",
		"canonical_ref":"https://docs.feishu.cn/docx/Doc","read_revision":"r1","digest_id":"digest-1",
		"verified_at":"2026-12-11T04:00:00Z"},
		"https://docs.larksuite.com/wiki/New":{"url":"https://docs.larksuite.com/wiki/New",
			"canonical_ref":"https://docs.larksuite.com/wiki/New"}}`
	if _, err := d.EditTodo(ctx, row.ID, TodoEdit{
		PersonalFields: &PersonalTodoFieldsEdit{MaterialReceipts: json.RawMessage(late)},
	}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	details, err := d.PersonalTodoDetails(ctx, []string{row.ID})
	if err != nil || len(details) != 1 {
		t.Fatalf("personal details = %v, err = %v", details, err)
	}
	var receipts map[string]personalTodoMaterialReceipt
	if err := json.Unmarshal(details[row.ID].MaterialReceipts, &receipts); err != nil {
		t.Fatal(err)
	}
	doc := receipts["https://docs.feishu.cn/docx/Doc"]
	if doc.ReadRevision != "r2" || doc.DigestID != "digest-2" || doc.URL != "https://docs.feishu.cn/docx/Doc?from=new" {
		t.Fatalf("late receipt regressed stored evidence: %+v", doc)
	}
	if _, ok := receipts["https://docs.larksuite.com/wiki/New"]; !ok {
		t.Fatalf("late receipt did not add its new source: %+v", receipts)
	}
}

func TestPersonalTodoMaterialReceiptsDatabaseShape(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	now := time.Now().UTC()
	row := TodoRow{ID: "receipt-shape", Title: "Legacy write", CreatedAt: now, UpdatedAt: now}
	if err := d.CreateTodo(ctx, row); err != nil {
		t.Fatal(err)
	}
	var receipt json.RawMessage
	if err := d.pool.QueryRow(ctx, `INSERT INTO pt_items (todo_id) VALUES ($1) RETURNING material_receipts`, row.ID).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	if string(receipt) != "{}" {
		t.Fatalf("legacy writer default receipts = %s", receipt)
	}
	_, err := d.pool.Exec(ctx, `UPDATE pt_items SET material_receipts = '[]'::jsonb WHERE todo_id = $1`, row.ID)
	var pgError *pgconn.PgError
	if !errors.As(err, &pgError) || pgError.Code != "23514" || pgError.ConstraintName != "pt_items_material_receipts_object" {
		t.Fatalf("database accepted an invalid receipt shape or failed for another reason: %v", err)
	}
}

func TestPersonalTodoMaterialReceiptsUpsertSerializesConcurrentEdits(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	now := time.Now().UTC()
	row := TodoRow{ID: "concurrent-receipts", Title: "Concurrent", CreatedAt: now, UpdatedAt: now}
	if err := d.CreatePersonalTodo(ctx, row, PersonalTodoFieldsEdit{}); err != nil {
		t.Fatal(err)
	}
	const count = 8
	start := make(chan struct{})
	errs := make(chan error, count)
	for i := range count {
		go func() {
			<-start
			receipt := fmt.Sprintf(`{"https://docs.feishu.cn/docx/Doc%d":{"url":"https://docs.feishu.cn/docx/Doc%d",
				"canonical_ref":"https://docs.feishu.cn/docx/Doc%d"}}`, i, i, i)
			_, err := d.EditTodo(ctx, row.ID, TodoEdit{
				PersonalFields: &PersonalTodoFieldsEdit{MaterialReceipts: json.RawMessage(receipt)},
			}, now.Add(time.Duration(i+1)*time.Minute))
			errs <- err
		}()
	}
	close(start)
	for range count {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	details, err := d.PersonalTodoDetails(ctx, []string{row.ID})
	if err != nil || len(details) != 1 {
		t.Fatalf("personal details = %v, err = %v", details, err)
	}
	var receipts map[string]personalTodoMaterialReceipt
	if err := json.Unmarshal(details[row.ID].MaterialReceipts, &receipts); err != nil {
		t.Fatal(err)
	}
	if len(receipts) != count {
		t.Fatalf("concurrent edits lost receipts: got %d, want %d (%+v)", len(receipts), count, receipts)
	}
}
