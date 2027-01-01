package kb

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// testAEADCodec is a standard-library AES-256-GCM BlobCodec keyed by KeyScope.
type testAEADCodec struct {
	mu         sync.Mutex
	keys       map[KeyScope][]byte
	failSeal   atomic.Bool
	failOpen   atomic.Bool
	sealCalls  atomic.Int64
	openCalls  atomic.Int64
	seenScopes map[KeyScope]int
	seenAADs   map[string]int
}

func newTestAEADCodec(t *testing.T, scopes ...KeyScope) *testAEADCodec {
	t.Helper()
	c := &testAEADCodec{
		keys:       make(map[KeyScope][]byte),
		seenScopes: make(map[KeyScope]int),
		seenAADs:   make(map[string]int),
	}
	for _, sc := range scopes {
		key := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, key); err != nil {
			t.Fatalf("rand key: %v", err)
		}
		c.keys[sc] = key
	}
	return c
}

func (c *testAEADCodec) aeadFor(scope KeyScope) (cipher.AEAD, error) {
	c.mu.Lock()
	key, ok := c.keys[scope]
	c.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("unknown key scope %q", scope)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (c *testAEADCodec) Seal(ctx context.Context, scope KeyScope, aad []byte, plaintext []byte) ([]byte, error) {
	c.sealCalls.Add(1)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !scope.Valid() {
		return nil, fmt.Errorf("invalid scope %q", scope)
	}
	if c.failSeal.Load() {
		return nil, errors.New("injected seal failure")
	}
	aead, err := c.aeadFor(scope)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.seenScopes[scope]++
	c.seenAADs[string(aad)]++
	c.mu.Unlock()
	// Prefix with a magic header + nonce + GCM ciphertext+tag so tests can verify ciphertext format cleanly.
	out := make([]byte, 0, 4+len(nonce)+len(plaintext)+aead.Overhead())
	out = append(out, 'E', 'N', 'V', '1')
	out = append(out, nonce...)
	out = aead.Seal(out, nonce, plaintext, aad)
	return out, nil
}

func (c *testAEADCodec) Open(ctx context.Context, scope KeyScope, aad []byte, ciphertext []byte) ([]byte, error) {
	c.openCalls.Add(1)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !scope.Valid() {
		return nil, fmt.Errorf("invalid scope %q", scope)
	}
	if c.failOpen.Load() {
		return nil, errors.New("injected open failure")
	}
	aead, err := c.aeadFor(scope)
	if err != nil {
		return nil, err
	}
	headerLen := 4 + aead.NonceSize()
	if len(ciphertext) < headerLen || string(ciphertext[:4]) != "ENV1" {
		return nil, errors.New("invalid envelope header")
	}
	nonce := ciphertext[4:headerLen]
	return aead.Open(nil, nonce, ciphertext[headerLen:], aad)
}

type recordedContextBackend struct {
	mu            sync.Mutex
	puts          []EntityEnvelope
	deletes       []EntityRef
	searchHits    []ContextHit
	searchQueries []ContextQuery
	onPut         func(EntityEnvelope) error
	onDelete      func(EntityRef) error
	onSearch      func(context.Context, ContextQuery) ([]ContextHit, error)
}

func (b *recordedContextBackend) PutEntity(ctx context.Context, env EntityEnvelope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	b.puts = append(b.puts, env)
	cb := b.onPut
	b.mu.Unlock()
	if cb != nil {
		return cb(env)
	}
	return nil
}

func (b *recordedContextBackend) DeleteEntity(ctx context.Context, ref EntityRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	b.deletes = append(b.deletes, ref)
	cb := b.onDelete
	b.mu.Unlock()
	if cb != nil {
		return cb(ref)
	}
	return nil
}

func (b *recordedContextBackend) SearchContext(ctx context.Context, q ContextQuery) ([]ContextHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.searchQueries = append(b.searchQueries, q)
	cb := b.onSearch
	hits := append([]ContextHit(nil), b.searchHits...)
	b.mu.Unlock()
	if cb != nil {
		return cb(ctx, q)
	}
	return hits, nil
}

func TestKeyScopeValidationAndDefaults(t *testing.T) {
	if !ScopePersonal.Valid() {
		t.Fatalf("ScopePersonal must be valid")
	}
	shared, err := SharedKeyScope("team-alpha")
	if err != nil {
		t.Fatalf("SharedKeyScope(team-alpha): %v", err)
	}
	if shared != "shared:team-alpha" || !shared.Valid() {
		t.Fatalf("unexpected shared scope %q", shared)
	}
	for _, bad := range []string{"", " ", "\t", "a\nb", "a\rb", "a\x00b", "a\x7fb"} {
		if _, err := SharedKeyScope(bad); err == nil {
			t.Errorf("SharedKeyScope(%q) succeeded, want error", bad)
		}
	}
	for _, badScope := range []KeyScope{"", " ", "shared:", "shared:  ", "personal\n", "personal\x00"} {
		if badScope.Valid() {
			t.Errorf("KeyScope(%q).Valid() = true, want false", badScope)
		}
	}

	var id IdentityBlobCodec
	plain := []byte("plaintext-record")
	sealed, err := id.Seal(context.Background(), ScopePersonal, []byte("aad"), plain)
	if err != nil || !bytes.Equal(sealed, plain) {
		t.Fatalf("IdentityBlobCodec.Seal = (%q, %v), want %q", sealed, err, plain)
	}
	opened, err := id.Open(context.Background(), ScopePersonal, []byte("aad"), sealed)
	if err != nil || !bytes.Equal(opened, plain) {
		t.Fatalf("IdentityBlobCodec.Open = (%q, %v), want %q", opened, err, plain)
	}
	if _, err := id.Seal(context.Background(), KeyScope(""), nil, plain); err == nil {
		t.Fatalf("IdentityBlobCodec.Seal accepted empty scope")
	}

	var noop NoopContextBackend
	if err := noop.PutEntity(context.Background(), EntityEnvelope{Kind: KindProject, ID: "p1"}); err != nil {
		t.Fatalf("NoopContextBackend.PutEntity: %v", err)
	}
	if err := noop.DeleteEntity(context.Background(), EntityRef{Kind: KindProject, ID: "p1"}); err != nil {
		t.Fatalf("NoopContextBackend.DeleteEntity: %v", err)
	}
	hits, err := noop.SearchContext(context.Background(), ContextQuery{Query: "test"})
	if err != nil || hits != nil {
		t.Fatalf("NoopContextBackend.SearchContext = (%v, %v), want (nil, nil)", hits, err)
	}
}

func TestStoreDefaultPlaintextAndNoopUnchanged(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)

	chat := &Chat{ID: "chat-plain", Source: "mail", SourceID: "m1", Kind: "dm", Name: "Plain Chat", Created: now}
	if err := st.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	person := &Person{ID: "person-plain", Source: "mail", SourceID: "u1", Name: "Plain Person"}
	if err := st.PutPerson(person); err != nil {
		t.Fatal(err)
	}
	proj := &Project{Slug: "proj-plain", Name: "Plain Project", Kind: "short", Status: "active", Created: now}
	if err := st.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	item := &Item{Kind: KindDoc, ID: "doc-plain", Title: "Plain Doc", Content: "plaintext doc body", Seen: now}
	if err := st.PutItem(item); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSummary(KindProject, "proj-plain", "Plain summary text"); err != nil {
		t.Fatal(err)
	}

	// Verify on-disk bytes remain standard plaintext JSON and Markdown.
	chatRaw, err := os.ReadFile(st.path(KindChat, "chat-plain", "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(chatRaw) || !strings.Contains(string(chatRaw), `"Plain Chat"`) {
		t.Fatalf("chat meta.json is not plaintext JSON: %q", string(chatRaw))
	}
	sumRaw, err := os.ReadFile(st.path(KindProject, "proj-plain", "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(sumRaw) != "Plain summary text\n" {
		t.Fatalf("summary.md = %q, want plaintext", string(sumRaw))
	}
	if got := st.Summary(KindProject, "proj-plain"); got != "Plain summary text\n" {
		t.Fatalf("Store.Summary = %q", got)
	}
	hits, err := st.SearchExternalContext(context.Background(), ContextQuery{Query: "anything"})
	if err != nil || hits != nil {
		t.Fatalf("SearchExternalContext without backend = (%v, %v), want (nil, nil)", hits, err)
	}
}

func TestStoreBlobCodecAEADRoundTripTamperAndCrossEntityAAD(t *testing.T) {
	sharedScope, err := SharedKeyScope("workspace-42")
	if err != nil {
		t.Fatal(err)
	}
	codec := newTestAEADCodec(t, ScopePersonal, sharedScope)

	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.SetBlobCodec(codec, func(kind, id, relPath string) KeyScope {
		if kind == KindProject && id == "shared-proj" {
			return sharedScope
		}
		return ScopePersonal
	})

	now := time.Now().UTC().Truncate(time.Second)
	if err := st.PutChat(&Chat{
		ID: "chat-secret", Source: "mail", SourceID: "s1", Kind: "dm", Name: "TOPSECRET_CHAT_NAME", Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{
		ID: "person-secret", Source: "mail", SourceID: "p1", Name: "TOPSECRET_PERSON_NAME", Note: "confidential note",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{
		Slug: "shared-proj", Name: "TOPSECRET_PROJECT_NAME", Kind: "short", Status: "active", Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{
		Slug: "other-proj", Name: "OTHER_PROJECT_NAME", Kind: "short", Status: "active", Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutItem(&Item{
		Kind: KindDoc, ID: "doc-secret", Title: "TOPSECRET_DOC_TITLE", Content: "TOPSECRET_DOC_BODY", Seen: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSummary(KindProject, "shared-proj", "TOPSECRET_SUMMARY_BODY"); err != nil {
		t.Fatal(err)
	}

	// Verify on-disk files are encrypted and contain none of the plaintext keywords.
	checks := []struct {
		path   string
		secret string
	}{
		{st.path(KindChat, "chat-secret", "meta.json"), "TOPSECRET_CHAT_NAME"},
		{st.path(KindPerson, "person-secret", "meta.json"), "TOPSECRET_PERSON_NAME"},
		{st.path(KindProject, "shared-proj", "meta.json"), "TOPSECRET_PROJECT_NAME"},
		{st.entityPath(KindDoc, "doc-secret"), "TOPSECRET_DOC_BODY"},
		{st.path(KindProject, "shared-proj", "summary.md"), "TOPSECRET_SUMMARY_BODY"},
	}
	for _, tc := range checks {
		raw, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatalf("read %s: %v", tc.path, err)
		}
		if !bytes.HasPrefix(raw, []byte("ENV1")) {
			t.Fatalf("%s does not start with ciphertext header ENV1", tc.path)
		}
		if bytes.Contains(raw, []byte(tc.secret)) {
			t.Fatalf("%s leaked plaintext %q on disk", tc.path, tc.secret)
		}
	}

	// Verify reads decrypt transparently (including cold reads via fresh Store with same codec).
	stCold, err := NewStore(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	stCold.SetBlobCodec(codec, func(kind, id, relPath string) KeyScope {
		if kind == KindProject && id == "shared-proj" {
			return sharedScope
		}
		return ScopePersonal
	})

	if c, ok, err := stCold.ChatStrict("chat-secret"); err != nil || !ok || c.Name != "TOPSECRET_CHAT_NAME" {
		t.Fatalf("ChatStrict = (%+v, %v, %v)", c, ok, err)
	}
	if p, ok, err := stCold.PersonStrict("person-secret"); err != nil || !ok || p.Name != "TOPSECRET_PERSON_NAME" {
		t.Fatalf("PersonStrict = (%+v, %v, %v)", p, ok, err)
	}
	if pr, ok, err := stCold.ProjectStrict("shared-proj"); err != nil || !ok || pr.Name != "TOPSECRET_PROJECT_NAME" {
		t.Fatalf("ProjectStrict = (%+v, %v, %v)", pr, ok, err)
	}
	if it, ok, err := stCold.ItemStrict(KindDoc, "doc-secret"); err != nil || !ok || it.Content != "TOPSECRET_DOC_BODY" {
		t.Fatalf("ItemStrict = (%+v, %v, %v)", it, ok, err)
	}
	if items := stCold.Items(KindDoc); len(items) != 1 || items[0].Title != "TOPSECRET_DOC_TITLE" {
		t.Fatalf("Items(docs) with codec = %+v", items)
	}
	if sum := stCold.Summary(KindProject, "shared-proj"); sum != "TOPSECRET_SUMMARY_BODY\n" {
		t.Fatalf("Summary = %q", sum)
	}

	// Verify expected AAD format and scopes were observed.
	codec.mu.Lock()
	if codec.seenScopes[sharedScope] == 0 || codec.seenScopes[ScopePersonal] == 0 {
		t.Fatalf("expected both personal and shared scopes, got %+v", codec.seenScopes)
	}
	for _, wantAAD := range []string{
		"kb/v1/chats/chat-secret/meta.json",
		"kb/v1/people/person-secret/meta.json",
		"kb/v1/projects/shared-proj/meta.json",
		"kb/v1/projects/shared-proj/summary.md",
		"kb/v1/docs/doc-secret/doc-secret.json",
	} {
		if codec.seenAADs[wantAAD] == 0 {
			t.Fatalf("missing expected AAD %q in %+v", wantAAD, codec.seenAADs)
		}
	}
	codec.mu.Unlock()

	// Verify Seal failure is fail-closed and preserves existing file bytes intact.
	origBytes, err := os.ReadFile(st.path(KindChat, "chat-secret", "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	codec.failSeal.Store(true)
	if err := st.PutChat(&Chat{
		ID: "chat-secret", Source: "mail", SourceID: "s1", Kind: "dm", Name: "SHOULD_NOT_WRITE", Created: now,
	}); err == nil {
		t.Fatalf("PutChat succeeded while Seal failed")
	}
	codec.failSeal.Store(false)
	afterFailBytes, err := os.ReadFile(st.path(KindChat, "chat-secret", "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(origBytes, afterFailBytes) {
		t.Fatalf("failed Seal modified existing on-disk file")
	}

	// Tampering ciphertext causes *Strict methods to fail closed.
	flipLastByte := func(path string) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		raw[len(raw)-1] ^= 0xff
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	flipLastByte(st.path(KindChat, "chat-secret", "meta.json"))
	stCold.meta.drop(st.path(KindChat, "chat-secret", "meta.json"))
	if _, _, err := stCold.ChatStrict("chat-secret"); err == nil {
		t.Fatalf("ChatStrict accepted tampered ciphertext")
	}

	flipLastByte(st.path(KindPerson, "person-secret", "meta.json"))
	if _, _, err := stCold.PersonStrict("person-secret"); err == nil {
		t.Fatalf("PersonStrict accepted tampered ciphertext")
	}

	flipLastByte(st.entityPath(KindDoc, "doc-secret"))
	if _, _, err := stCold.ItemStrict(KindDoc, "doc-secret"); err == nil {
		t.Fatalf("ItemStrict accepted tampered ciphertext")
	}

	// Cross-entity ciphertext swap (same scope, different entity AAD) must fail closed.
	if err := st.PutProject(&Project{
		Slug: "proj-a", Name: "Project A", Kind: "short", Status: "active", Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{
		Slug: "proj-b", Name: "Project B", Kind: "short", Status: "active", Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	projACipher, err := os.ReadFile(st.path(KindProject, "proj-a", "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.path(KindProject, "proj-b", "meta.json"), projACipher, 0o600); err != nil {
		t.Fatal(err)
	}
	stCold.meta.drop(st.path(KindProject, "proj-b", "meta.json"))
	if _, _, err := stCold.ProjectStrict("proj-b"); err == nil {
		t.Fatalf("ProjectStrict accepted ciphertext copied from another entity (AAD mismatch)")
	}
}

func TestStoreContextBackendCallbacksLockFreeAndSearch(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: st}
	backend := &recordedContextBackend{
		searchHits: []ContextHit{
			{Kind: KindProject, ID: "proj-ctx", Title: "Context Project", Snippet: "semantic hit", Score: 0.92, Source: "external-index"},
		},
	}

	var reentrantChecks atomic.Int64
	var errCount atomic.Int64
	// Re-entering Store read and write-lock paths inside PutEntity/DeleteEntity proves no Store lock is held.
	backend.onPut = func(env EntityEnvelope) error {
		switch string(env.Kind) {
		case KindChat:
			if c, ok := st.Chat(string(env.ID)); !ok || c == nil {
				return fmt.Errorf("reentrant Chat(%s) failed", env.ID)
			}
		case KindPerson:
			if p, ok := st.Person(string(env.ID)); !ok || p == nil {
				return fmt.Errorf("reentrant Person(%s) failed", env.ID)
			}
		case KindProject:
			if p, ok := st.Project(string(env.ID)); !ok || p == nil {
				return fmt.Errorf("reentrant Project(%s) failed", env.ID)
			}
		case KindDoc:
			if it, ok := st.Item(KindDoc, string(env.ID)); !ok || it == nil {
				return fmt.Errorf("reentrant Item(%s) failed", env.ID)
			}
		}
		// Explicitly verify metaMu and mu are unlocked by acquiring and releasing them cleanly.
		st.metaMu.Lock()
		st.mu.Lock()
		st.mu.Unlock()
		st.metaMu.Unlock()
		reentrantChecks.Add(1)
		return nil
	}
	backend.onDelete = func(ref EntityRef) error {
		st.metaMu.Lock()
		st.mu.Lock()
		st.mu.Unlock()
		st.metaMu.Unlock()
		_ = st.IDs(string(ref.Kind))
		reentrantChecks.Add(1)
		return nil
	}

	st.SetContextBackend(backend)
	st.SetContextBackendErrorHandler(func(op string, ref EntityRef, err error) {
		errCount.Add(1)
	})

	now := time.Now().UTC().Truncate(time.Second)
	if err := st.PutChat(&Chat{
		ID: "chat-ctx", Source: "mail", SourceID: "c1", Connector: "conn-1", Kind: "dm", Name: "Ctx Chat", Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{
		ID: "person-ctx", Source: "mail", SourceID: "p1", Connector: "conn-1", Name: "Ctx Person",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{
		Slug: "proj-ctx", Name: "Ctx Project", Kind: "short", Status: "active", Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutItem(&Item{
		Kind: KindDoc, ID: "doc-ctx", Source: "conn-1", Title: "Ctx Doc", Content: "hello world", Seen: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSummary(KindProject, "proj-ctx", "Updated context summary"); err != nil {
		t.Fatal(err)
	}

	// Delete paths: DeleteProject and ForgetSource.
	if _, err := eng.DeleteProject("proj-ctx", now.Add(time.Minute)); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if _, err := eng.ForgetSource("conn-1"); err != nil {
		t.Fatalf("ForgetSource: %v", err)
	}

	backend.mu.Lock()
	puts := append([]EntityEnvelope(nil), backend.puts...)
	deletes := append([]EntityRef(nil), backend.deletes...)
	backend.mu.Unlock()

	if errCount.Load() != 0 {
		t.Fatalf("unexpected callback errors: %d", errCount.Load())
	}
	if reentrantChecks.Load() < 8 {
		t.Fatalf("expected >=8 lock-free reentrant callback checks, got %d", reentrantChecks.Load())
	}

	seenPut := map[string]bool{}
	var sawSummary bool
	for _, env := range puts {
		seenPut[string(env.Kind)+"/"+string(env.ID)] = true
		if env.Kind == KindProject && env.ID == "proj-ctx" && strings.Contains(env.Summary, "Updated context summary") {
			sawSummary = true
		}
	}
	for _, want := range []string{"chats/chat-ctx", "people/person-ctx", "projects/proj-ctx", "docs/doc-ctx"} {
		if !seenPut[want] {
			t.Errorf("missing PutEntity callback for %s (got %+v)", want, seenPut)
		}
	}
	if !sawSummary {
		t.Errorf("expected PutSummary callback to carry summary text, got %+v", puts)
	}

	seenDelete := map[string]bool{}
	for _, ref := range deletes {
		seenDelete[string(ref.Kind)+"/"+string(ref.ID)] = true
	}
	for _, want := range []string{"projects/proj-ctx", "chats/chat-ctx", "people/person-ctx", "docs/doc-ctx"} {
		if !seenDelete[want] {
			t.Errorf("missing DeleteEntity callback for %s (got %+v)", want, seenDelete)
		}
	}

	// Verify backend error never rolls back local committed file and reaches error handler.
	backend.mu.Lock()
	backend.onPut = func(EntityEnvelope) error { return errors.New("backend unavailable") }
	backend.mu.Unlock()
	if err := st.PutProject(&Project{
		Slug: "proj-keep", Name: "Keep Local", Kind: "short", Status: "active", Created: now,
	}); err != nil {
		t.Fatalf("PutProject failed when ContextBackend returned error: %v", err)
	}
	if errCount.Load() != 1 {
		t.Fatalf("expected error handler to observe 1 error, got %d", errCount.Load())
	}
	if pr, ok := st.Project("proj-keep"); !ok || pr.Name != "Keep Local" {
		t.Fatalf("local committed project missing after callback error: (%+v, %v)", pr, ok)
	}

	// SearchExternalContext happy path and context cancellation.
	hits, err := st.SearchExternalContext(context.Background(), ContextQuery{
		Query: "semantic",
		Kinds: []ContextEntityKind{KindProject},
		Limit: 5,
	})
	if err != nil || len(hits) != 1 || hits[0].ID != "proj-ctx" {
		t.Fatalf("SearchExternalContext = (%+v, %v)", hits, err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := st.SearchExternalContext(canceledCtx, ContextQuery{Query: "semantic"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("SearchExternalContext(canceled) = %v, want context.Canceled", err)
	}
}

func TestStoreSPIHooksConcurrentRace(t *testing.T) {
	codec := newTestAEADCodec(t, ScopePersonal)
	backend := &recordedContextBackend{
		searchHits: []ContextHit{{Kind: KindProject, ID: "p0", Title: "P0", Score: 1.0}},
	}
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.SetBlobCodec(codec, nil)
	st.SetContextBackend(backend)

	now := time.Now().UTC().Truncate(time.Second)
	const workers = 6
	const iters = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers*iters*3)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			slug := fmt.Sprintf("race-proj-%d", id)
			for i := 0; i < iters; i++ {
				if err := st.PutProject(&Project{
					Slug:    slug,
					Name:    fmt.Sprintf("Project %d-%d", id, i),
					Kind:    "short",
					Status:  "active",
					Created: now,
				}); err != nil {
					errs <- err
					return
				}
				if err := st.PutSummary(KindProject, slug, fmt.Sprintf("summary %d-%d", id, i)); err != nil {
					errs <- err
					return
				}
				if pr, ok, err := st.ProjectStrict(slug); err != nil || !ok || pr == nil {
					errs <- fmt.Errorf("ProjectStrict(%s) = (%v, %v, %v)", slug, pr, ok, err)
					return
				}
				if sum := st.Summary(KindProject, slug); !strings.HasPrefix(sum, "summary ") {
					errs <- fmt.Errorf("Summary(%s) = %q", slug, sum)
					return
				}
				if _, err := st.SearchExternalContext(context.Background(), ContextQuery{Query: slug, Limit: 2}); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if codec.sealCalls.Load() == 0 || codec.openCalls.Load() == 0 {
		t.Fatalf("expected non-zero codec calls, got seal=%d open=%d", codec.sealCalls.Load(), codec.openCalls.Load())
	}
}

func TestStoreSPIConsistencyAcrossIngestTreeRecordingSearchNormalizedIDAndRestore(t *testing.T) {
	sharedScope, err := SharedKeyScope("group-7")
	if err != nil {
		t.Fatal(err)
	}
	codec := newTestAEADCodec(t, ScopePersonal, sharedScope)
	backend := &recordedContextBackend{}

	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: st}

	// Scope resolver keyed by normalized ID for an item whose raw ID contains "/" and "<".
	rawItemID := "folder/doc<alpha>"
	safeItemID := SafeID(rawItemID)
	if safeItemID == rawItemID {
		t.Fatalf("expected SafeID(%q) to differ from raw ID", rawItemID)
	}
	st.SetBlobCodec(codec, func(kind, id, relPath string) KeyScope {
		if kind == KindDoc && id == safeItemID {
			return sharedScope
		}
		return ScopePersonal
	})
	st.SetContextBackend(backend)

	now := time.Now().UTC().Truncate(time.Second)

	// 1. Normalized ID scope resolution across PutItem -> ItemStrict -> Items.
	if err := st.PutItem(&Item{
		Kind: KindDoc, ID: rawItemID, Title: "Normalized Doc", Content: "UNIQUE_DOC_NEEDLE", Seen: now,
	}); err != nil {
		t.Fatalf("PutItem(rawItemID): %v", err)
	}
	if err := st.PutItem(&Item{
		Kind: KindDoc, ID: "doc-search-1", Title: "Searchable Doc", Content: "SEALED_DOC_SEARCH_NEEDLE", Seen: now,
	}); err != nil {
		t.Fatalf("PutItem(doc-search-1): %v", err)
	}
	if it, ok, err := st.ItemStrict(KindDoc, rawItemID); err != nil || !ok || it.Content != "UNIQUE_DOC_NEEDLE" {
		t.Fatalf("ItemStrict(rawItemID) = (%+v, %v, %v)", it, ok, err)
	}
	if items := st.Items(KindDoc); len(items) != 2 {
		t.Fatalf("Items(KindDoc) = %+v, want 2", items)
	}

	// 2. Chat ingestion (create + second ingest on already-sealed meta.json) + ContextBackend callback.
	sc := SourceChat{ID: "oc_ingest1", Kind: "dm", Name: "Ingest Sealed Chat"}
	if _, err := eng.Ingest(context.Background(), named("mail"), sc, []SourceMessage{{ID: "m1", At: now, SenderName: "Alice", Text: "first line"}}); err != nil {
		t.Fatalf("first Ingest: %v", err)
	}
	chatID := ChatID("mail", sc.ID)
	chatMetaDisk, err := os.ReadFile(st.path(KindChat, chatID, "meta.json"))
	if err != nil || !bytes.HasPrefix(chatMetaDisk, []byte("ENV1")) {
		t.Fatalf("ingested chat meta.json not sealed: err=%v prefix=%q", err, chatMetaDisk[:min(4, len(chatMetaDisk))])
	}
	if _, err := eng.Ingest(context.Background(), named("mail"), sc, []SourceMessage{{ID: "m2", At: now.Add(time.Minute), SenderName: "Bob", Text: "second line"}}); err != nil {
		t.Fatalf("second Ingest on sealed chat: %v", err)
	}
	if c, ok, err := st.ChatStrict(chatID); err != nil || !ok || c.Messages != 2 {
		t.Fatalf("ChatStrict after 2 ingests = (%+v, %v, %v)", c, ok, err)
	}

	// 3. Direct project tree edits (parent + milestones) with sealed meta.json + ContextBackend callback.
	if err := st.PutProject(&Project{Slug: "parent-p", Name: "Parent Project", Kind: "long", Status: "active", Created: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{Slug: "child-p", Name: "Child Project", Kind: "short", Status: "active", Created: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSummary(KindProject, "child-p", "SEALED_PROJECT_SUMMARY_NEEDLE for search and prompt"); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	putsBeforeTree := len(backend.puts)
	backend.mu.Unlock()
	if err := eng.setParentAs("child-p", "parent-p"); err != nil {
		t.Fatalf("setParentAs on sealed project: %v", err)
	}
	if pr, ok, err := st.ProjectStrict("child-p"); err != nil || !ok || pr.Parent != "parent-p" {
		t.Fatalf("ProjectStrict(child-p) after tree edit = (%+v, %v, %v)", pr, ok, err)
	}
	backend.mu.Lock()
	putsAfterTree := len(backend.puts)
	backend.mu.Unlock()
	if putsAfterTree <= putsBeforeTree {
		t.Fatalf("expected editProjectTree to emit ContextBackend.PutEntity")
	}

	// 4. Recording commit + subsequent putEntity metadata update with sealed meta.json.
	recID := "11111111-1111-4111-8111-111111111111"
	rec := &Recording{
		ID:        recordingwire.ID(recID),
		Kind:      RecordingNote,
		Name:      "Sealed Recording",
		StartedAt: now,
		Revision:  1,
		Complete:  true,
	}
	if err := st.saveRecording(rec, []RecordingSegment{{Start: 0, End: 2, Text: "recorded line"}}); err != nil {
		t.Fatalf("saveRecording: %v", err)
	}
	recMetaDisk, err := os.ReadFile(st.path(KindRecording, recID, "meta.json"))
	if err != nil || !bytes.HasPrefix(recMetaDisk, []byte("ENV1")) {
		t.Fatalf("recording meta.json not sealed: err=%v", err)
	}
	loadedRec, ok := st.Recording(recID)
	if !ok || loadedRec.Name != "Sealed Recording" {
		t.Fatalf("Recording(%s) = (%+v, %v)", recID, loadedRec, ok)
	}
	loadedRec.Tags = []string{"sealed-tag"}
	if err := st.putEntity(KindRecording, recID, loadedRec, &loadedRec.Tagging, true); err != nil {
		t.Fatalf("putEntity(KindRecording) after saveRecording: %v", err)
	}
	reloadedRec, ok := st.Recording(recID)
	if !ok || len(reloadedRec.Tags) != 1 || reloadedRec.Tags[0] != "sealed-tag" {
		t.Fatalf("Recording(%s) after putEntity = (%+v, %v)", recID, reloadedRec, ok)
	}

	// 5. Search and project context readers decrypt sealed files (ProjectSummary, Matches, Find, UpdateSearchIndex).
	if got := st.ProjectSummary("child-p", 40); !strings.HasPrefix(got, "SEALED_PROJECT_SUMMARY_NEEDLE") {
		t.Fatalf("ProjectSummary(child-p) = %q, want decrypted prefix", got)
	}
	if matches := eng.Matches(KindProject, "child-p", "SEALED_PROJECT_SUMMARY_NEEDLE", 5); len(matches) == 0 {
		t.Fatalf("Engine.Matches missed sealed summary.md")
	}
	if _, err := eng.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatalf("UpdateSearchIndex: %v", err)
	}
	found := eng.Find("SEALED_PROJECT_SUMMARY_NEEDLE", 5)
	if len(found) == 0 {
		t.Fatalf("Engine.Find missed sealed project summary after UpdateSearchIndex")
	}
	foundDoc := eng.Find("SEALED_DOC_SEARCH_NEEDLE", 5)
	if len(foundDoc) == 0 {
		t.Fatalf("Engine.Find missed sealed doc content")
	}

	// 6. RestoreProject reindexes both primary and merged project slugs.
	if err := st.PutProject(&Project{Slug: "keep-proj", Name: "Keep Proj", Kind: "short", Status: "active", Created: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{Slug: "merged-proj", Name: "Merged Proj", Kind: "short", Status: "merged", MergedInto: "keep-proj", Created: now}); err != nil {
		t.Fatal(err)
	}
	trashEntry, err := eng.DeleteProject("keep-proj", now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("DeleteProject(keep-proj): %v", err)
	}
	if len(trashEntry.Merged) != 1 || trashEntry.Merged[0] != "merged-proj" {
		t.Fatalf("expected merged-proj in trashEntry.Merged, got %+v", trashEntry.Merged)
	}
	backend.mu.Lock()
	putsBeforeRestore := len(backend.puts)
	backend.mu.Unlock()
	if _, err := eng.RestoreProject(trashEntry.ID); err != nil {
		t.Fatalf("RestoreProject: %v", err)
	}
	backend.mu.Lock()
	restoredPuts := append([]EntityEnvelope(nil), backend.puts[putsBeforeRestore:]...)
	backend.mu.Unlock()
	restoredSet := map[string]bool{}
	for _, env := range restoredPuts {
		if env.Kind == KindProject {
			restoredSet[string(env.ID)] = true
		}
	}
	if !restoredSet["keep-proj"] || !restoredSet["merged-proj"] {
		t.Fatalf("RestoreProject did not emit PutEntity for all restored projects: %+v", restoredSet)
	}
}

func TestStoreSPIRound2PersonInitTrashReplayKBDocAndPruneRecordings(t *testing.T) {
	codec := newTestAEADCodec(t, ScopePersonal)
	backend := &recordedContextBackend{}

	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: st, RecordingDaysFunc: func() int { return 7 }}
	st.SetBlobCodec(codec, nil)
	st.SetContextBackend(backend)

	now := time.Now().UTC().Truncate(time.Second)

	// 1. Atomic person initialization seals meta.json and is readable by PersonStrict.
	initPerson := &Person{ID: "person-init-1", Source: "user", SourceID: "u-init", Name: "Sealed Init Person"}
	if err := st.initializeUserPerson(initPerson, []string{"hash-1"}); err != nil {
		t.Fatalf("initializeUserPerson: %v", err)
	}
	initMetaRaw, err := os.ReadFile(st.path(KindPerson, initPerson.ID, "meta.json"))
	if err != nil || !bytes.HasPrefix(initMetaRaw, []byte("ENV1")) {
		t.Fatalf("initialized person meta.json not sealed: err=%v", err)
	}
	if p, ok, err := st.PersonStrict(initPerson.ID); err != nil || !ok || p.Name != "Sealed Init Person" {
		t.Fatalf("PersonStrict(initialized) = (%+v, %v, %v)", p, ok, err)
	}

	// 2. Op-ID replay prechecks (primaryReplayApplied / hasProjectCreateMarker / checkProjectCreateTarget) work on sealed meta.json.
	if _, err := st.createProjectEntity(&Project{
		Slug: "replay-proj", Name: "Replay Project", Kind: "short", Status: "active", Created: now,
	}, "op-create-1", "payload-sum-1"); err != nil {
		t.Fatalf("createProjectEntity: %v", err)
	}
	if has, err := eng.hasProjectCreateMarker("replay-proj", "op-create-1"); err != nil || !has {
		t.Fatalf("hasProjectCreateMarker on sealed project = (%v, %v), want (true, nil)", has, err)
	}
	if matched, err := eng.checkProjectCreateTarget("replay-proj", "op-create-1", "payload-sum-1"); err != nil || !matched {
		t.Fatalf("checkProjectCreateTarget on sealed project = (%v, %v), want (true, nil)", matched, err)
	}
	if _, err := st.primaryReplayApplied(KindProject, "replay-proj", UserUpdate{
		OpID: "op-other", projectTarget: &replayProjectTarget{Slug: "replay-proj"},
	}); err != nil {
		t.Fatalf("primaryReplayApplied on sealed project: %v", err)
	}

	// 3. Trashed projects (primary + merged) decrypt cleanly via trashedProjects().
	if err := st.PutProject(&Project{Slug: "trash-main", Name: "Trash Main", Kind: "short", Status: "active", Created: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{Slug: "trash-sub", Name: "Trash Sub", Kind: "short", Status: "merged", MergedInto: "trash-main", Created: now}); err != nil {
		t.Fatal(err)
	}
	trashEntry, err := eng.DeleteProject("trash-main", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("DeleteProject(trash-main): %v", err)
	}
	trashed := st.trashedProjects()
	if len(trashed[trashEntry.ID]) != 2 {
		t.Fatalf("trashedProjects()[%s] returned %d projects, want 2 (primary + merged)", trashEntry.ID, len(trashed[trashEntry.ID]))
	}

	// 4. KBDoc CommitDomain seals summary.md, decrypts on ReadPart, and runs ContextBackend callback strictly AFTER recMu release.
	kbRecID := "22222222-2222-4222-8222-222222222222"
	k := eng.KBDoc()
	var kbdocCallbackUnlocked atomic.Bool
	backend.mu.Lock()
	backend.onPut = func(env EntityEnvelope) error {
		if env.Kind == KindRecording && string(env.ID) == kbRecID {
			// Verify recMu is NOT held and ReadSnapshot sees committed summary.
			st.recMu.Lock()
			st.recMu.Unlock()
			snap, err := k.ReadSnapshot(context.Background(), kbdoc.DomainID(kbRecID), kbdoc.DocSummary)
			if err != nil {
				return fmt.Errorf("reentrant ReadSnapshot: %w", err)
			}
			var gotSummary string
			for _, p := range snap.Parts {
				if p.Kind == kbdoc.DocSummary {
					gotSummary = string(p.Content)
				}
			}
			if !strings.Contains(gotSummary, "SEALED_KBDOC_SUMMARY") {
				return fmt.Errorf("ReadSnapshot saw unexpected summary %q", gotSummary)
			}
			kbdocCallbackUnlocked.Store(true)
		}
		return nil
	}
	backend.mu.Unlock()

	if _, err := k.CommitDomain(context.Background(), kbdoc.Commit{
		DomainID:       kbdoc.DomainID(kbRecID),
		BaseRevision:   0,
		IdempotencyKey: "kbdoc-sealed-1",
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("hello recording")},
			{Kind: kbdoc.DocSummary, Content: []byte("SEALED_KBDOC_SUMMARY\n")},
		},
	}); err != nil {
		t.Fatalf("CommitDomain: %v", err)
	}
	if !kbdocCallbackUnlocked.Load() {
		t.Fatalf("expected CommitDomain to invoke ContextBackend.PutEntity after recMu release")
	}
	recSumRaw, err := os.ReadFile(st.path(KindRecording, kbRecID, "summary.md"))
	if err != nil || !bytes.HasPrefix(recSumRaw, []byte("ENV1")) {
		t.Fatalf("recording summary.md written by KBDoc is not sealed: err=%v", err)
	}
	if got := st.Summary(KindRecording, kbRecID); !strings.Contains(got, "SEALED_KBDOC_SUMMARY") {
		t.Fatalf("Store.Summary(recording) = %q", got)
	}
	part, err := k.ReadPart(context.Background(), kbdoc.DomainID(kbRecID), kbdoc.DocSummary)
	if err != nil || !strings.Contains(string(part.Content), "SEALED_KBDOC_SUMMARY") {
		t.Fatalf("KBDoc.ReadPart(DocSummary) = (%q, %v)", string(part.Content), err)
	}

	// 5. Topic summary seals and decrypts consistently via saveTopicSummary.
	topic := &Topic{Slug: "sealed-topic", Name: "Sealed Topic", Created: now, Updated: now}
	if err := st.saveTopicSummary(topic, []TopicPoint{{ID: "tp1", Kind: "fact", Text: "SEALED_TOPIC_FACT"}}); err != nil {
		t.Fatalf("saveTopicSummary: %v", err)
	}
	topicSumRaw, err := os.ReadFile(st.path(KindTopic, topic.Slug, "summary.md"))
	if err != nil || !bytes.HasPrefix(topicSumRaw, []byte("ENV1")) {
		t.Fatalf("topic summary.md is not sealed: err=%v", err)
	}
	if got := st.Summary(KindTopic, topic.Slug); !strings.Contains(got, "SEALED_TOPIC_FACT") {
		t.Fatalf("Store.Summary(topic) = %q", got)
	}

	// 6. Recording retention (PruneRecordings) emits DeleteEntity after releasing recMu.
	oldRecID := "33333333-3333-4333-8333-333333333333"
	oldRec := &Recording{
		ID:        recordingwire.ID(oldRecID),
		Kind:      RecordingNote,
		Name:      "Expired Recording",
		StartedAt: now.AddDate(0, 0, -30),
		Revision:  1,
		Complete:  true,
	}
	if err := st.saveRecording(oldRec, []RecordingSegment{{Start: 0, End: 1, Text: "old"}}); err != nil {
		t.Fatalf("saveRecording(old): %v", err)
	}
	var prunedDeletedUnlocked atomic.Bool
	backend.mu.Lock()
	backend.onPut = nil
	backend.onDelete = func(ref EntityRef) error {
		if ref.Kind == KindRecording && string(ref.ID) == oldRecID {
			st.recMu.Lock()
			st.recMu.Unlock()
			prunedDeletedUnlocked.Store(true)
		}
		return nil
	}
	backend.mu.Unlock()
	if n := eng.PruneRecordings(now); n != 1 {
		t.Fatalf("PruneRecordings = %d, want 1", n)
	}
	if !prunedDeletedUnlocked.Load() {
		t.Fatalf("expected PruneRecordings to emit DeleteEntity after releasing recMu")
	}
}

func TestStoreSPIRound3StartupOptionsOuterLocksAndContractValidation(t *testing.T) {
	codec := newTestAEADCodec(t, ScopePersonal)
	backend := &recordedContextBackend{}

	dir := t.TempDir()
	st, err := NewStoreWithOptions(dir, nil, WithBlobCodec(codec, nil), WithContextBackend(backend))
	if err != nil {
		t.Fatalf("NewStoreWithOptions: %v", err)
	}
	eng := &Engine{Store: st}
	now := time.Now().UTC().Truncate(time.Second)

	// 1. OpenReadOnlyWithOptions validates sealed archives cleanly; OpenReadOnly without codec rejects ciphertext.
	if err := st.PutProject(&Project{Slug: "ro-proj", Name: "RO Sealed", Kind: "short", Status: "active", Created: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenReadOnly(dir); err == nil {
		t.Fatalf("OpenReadOnly without codec unexpectedly accepted sealed archive")
	}
	ro, err := OpenReadOnlyWithOptions(dir, WithBlobCodec(codec, nil))
	if err != nil {
		t.Fatalf("OpenReadOnlyWithOptions(WithBlobCodec): %v", err)
	}
	if pr, ok, err := ro.ProjectStrict("ro-proj"); err != nil || !ok || pr.Name != "RO Sealed" {
		t.Fatalf("ro.ProjectStrict = (%+v, %v, %v)", pr, ok, err)
	}

	// 2. Startup ingest recovery in NewStoreWithOptions seals recovered meta.json instead of writing plaintext.
	recChatID := ChatID("mail", "recover-1")
	chatObj := Chat{ID: recChatID, Source: "mail", SourceID: "recover-1", Kind: "dm", Name: "Recovered Chat", Created: now}
	metaPlain, err := json.MarshalIndent(&chatObj, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	intent := ingestIntent{
		Version:      2,
		ChatID:       recChatID,
		Days:         map[string][]byte{"2027-01-01": []byte("# Recovered Chat · 2027-01-01\n\n- 10:00 Alice: hi\n")},
		ReceiptDelta: &archiveDelta[messageReceiptEntries]{Entries: messageReceiptEntries{IDs: map[string]time.Time{"m1": now}}},
		Meta:         metaPlain,
	}
	intentRaw, err := json.Marshal(&intent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(st.path(KindChat, recChatID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.path(KindChat, recChatID, ingestJournal), intentRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	stRecovered, err := NewStoreWithOptions(dir, nil, WithBlobCodec(codec, nil))
	if err != nil {
		t.Fatalf("NewStoreWithOptions(recoverIngests): %v", err)
	}
	recMetaDisk, err := os.ReadFile(stRecovered.path(KindChat, recChatID, "meta.json"))
	if err != nil || !bytes.HasPrefix(recMetaDisk, []byte("ENV1")) {
		t.Fatalf("recovered chat meta.json was not sealed on startup: err=%v", err)
	}
	if c, ok, err := stRecovered.ChatStrict(recChatID); err != nil || !ok || c.Name != "Recovered Chat" {
		t.Fatalf("ChatStrict after sealed startup recovery = (%+v, %v, %v)", c, ok, err)
	}

	// 3. Outer lock release check: Ingest and ForgetSource callbacks must see applyMu, ingestMu, chatMu, and metaMu unlocked.
	var outerLocksVerified atomic.Int64
	verifyAllLocksFree := func() error {
		st.applyMu.Lock()
		st.ingestMu.Lock()
		st.chatMu.Lock()
		st.metaMu.Lock()
		st.metaMu.Unlock()
		st.chatMu.Unlock()
		st.ingestMu.Unlock()
		st.applyMu.Unlock()
		outerLocksVerified.Add(1)
		return nil
	}
	backend.mu.Lock()
	backend.onPut = func(EntityEnvelope) error { return verifyAllLocksFree() }
	backend.onDelete = func(EntityRef) error { return verifyAllLocksFree() }
	backend.mu.Unlock()

	if _, err := eng.Ingest(context.Background(), named("mail"), SourceChat{ID: "outer-1", Kind: "dm", Name: "Outer Lock Chat"}, []SourceMessage{
		{ID: "om1", At: now, SenderName: "Alice", Text: "outer lock check"},
	}); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if _, err := eng.ForgetSource("mail"); err != nil {
		t.Fatalf("ForgetSource: %v", err)
	}
	if outerLocksVerified.Load() < 2 {
		t.Fatalf("expected outer-lock-free callbacks for Ingest and ForgetSource, got %d", outerLocksVerified.Load())
	}

	// 4. CommunicationStyleDream read/write + probeEntityCommunicationStyle work on sealed metadata.
	backend.mu.Lock()
	backend.onPut = nil
	backend.onDelete = nil
	backend.mu.Unlock()
	if err := st.PutPerson(&Person{ID: "style-p", Source: "mail", SourceID: "sp1", Name: "Style Person"}); err != nil {
		t.Fatal(err)
	}
	dreamMeta, dreamFields, err := readStyleDreamMeta(st, KindPerson, "style-p")
	if err != nil {
		t.Fatalf("readStyleDreamMeta on sealed person: %v", err)
	}
	rev := dreamMeta.revision(dreamFields)
	if state, err := eng.ApplyCommunicationStyleDream(KindPerson, "style-p", "op-style-1", rev, "", "concise"); err != nil || state != CommunicationStyleDreamApplied {
		t.Fatalf("ApplyCommunicationStyleDream on sealed person = (%v, %v)", state, err)
	}
	if !st.probeEntityCommunicationStyle(KindPerson, "style-p") {
		t.Fatalf("probeEntityCommunicationStyle failed on sealed person metadata")
	}

	// 5. Typed ContextEntityKind / ContextEntityID contract validation.
	if ContextEntityKind("unknown-kind").Known() != ContextEntityKindUnknown || ContextEntityKind("unknown-kind").Valid() {
		t.Fatalf("unknown kind should map to ContextEntityKindUnknown")
	}
	if _, err := ParseEntityRef(ContextEntityKind("bogus"), "id-1"); err == nil {
		t.Fatalf("ParseEntityRef accepted unknown kind")
	}
	if _, err := ParseEntityRef(ContextEntityKindRecording, "not-a-uuid"); err == nil {
		t.Fatalf("ParseEntityRef accepted non-UUID recording id")
	}
	if _, err := ParseEntityRef(ContextEntityKindRecording, "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatalf("ParseEntityRef rejected valid recording UUID: %v", err)
	}
	if _, err := st.SearchExternalContext(context.Background(), ContextQuery{
		Query: "test",
		Kinds: []ContextEntityKind{"invalid-kind"},
	}); err == nil {
		t.Fatalf("SearchExternalContext accepted invalid kind in ContextQuery")
	}
	backend.mu.Lock()
	backend.searchHits = []ContextHit{{Kind: ContextEntityKindRecording, ID: "bad-id"}}
	backend.mu.Unlock()
	if _, err := st.SearchExternalContext(context.Background(), ContextQuery{
		Query: "test",
		Kinds: []ContextEntityKind{ContextEntityKindRecording},
	}); err == nil {
		t.Fatalf("SearchExternalContext accepted invalid ContextHit from backend")
	}
}

func TestStoreSPIRound4TopicMuProjectCommitChatFactsReconcileEvidenceAndAgentBackground(t *testing.T) {
	codec := newTestAEADCodec(t, ScopePersonal)
	backend := &recordedContextBackend{}

	dir := t.TempDir()
	st, err := NewStoreWithOptions(dir, nil, WithBlobCodec(codec, nil), WithContextBackend(backend))
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: st}
	now := time.Now().UTC().Truncate(time.Second)

	// 1. TopicOrganize (holding topicMu + applyMu) must defer ContextBackend callbacks until topicMu is released.
	seedTopic := &Topic{Slug: "org-topic", Name: "Org Topic", Created: now, Updated: now}
	seedFile := topicFile{Next: 2, Points: []TopicPoint{{ID: "p1", Kind: "fact", Text: "initial point"}}}
	st.enterContextDefer()
	st.topicMu.Lock()
	if err := st.writeTopic(seedTopic, seedFile, now); err != nil {
		st.topicMu.Unlock()
		st.leaveContextDefer()
		t.Fatalf("seed writeTopic: %v", err)
	}
	st.topicMu.Unlock()
	st.leaveContextDefer()

	var topicCallbackUnlocked atomic.Bool
	backend.mu.Lock()
	backend.onPut = func(env EntityEnvelope) error {
		if env.Kind == ContextEntityKindTopic && string(env.ID) == "org-topic" {
			// Re-entering TopicPoints acquires topicMu; this would self-deadlock if topicMu were held.
			if pts := st.TopicPoints("org-topic"); len(pts) == 0 {
				return errors.New("reentrant TopicPoints returned empty")
			}
			st.applyMu.Lock()
			st.topicMu.Lock()
			st.topicMu.Unlock()
			st.applyMu.Unlock()
			topicCallbackUnlocked.Store(true)
		}
		return nil
	}
	backend.mu.Unlock()

	fp := fingerprintNow(t, eng, "org-topic")
	if _, err := eng.OrganizeTopic("org-topic", TopicOrganize{
		ExpectedFingerprint: fp,
		TopicEdits:          TopicEdits{MovePoints: []TopicMove{{IDs: []TopicPointID{"p1"}, To: []string{"sub"}}}},
	}, ExtensionWriter("organizer"), false, now.Add(time.Minute)); err != nil {
		t.Fatalf("OrganizeTopic: %v", err)
	}
	if !topicCallbackUnlocked.Load() {
		t.Fatalf("expected OrganizeTopic to invoke ContextBackend.PutEntity after releasing topicMu/applyMu")
	}

	// 2. commitProject seals summary.md (no plaintext overwrite) and emits ContextBackend.PutEntity after metaMu unlock.
	backend.mu.Lock()
	backend.onPut = nil
	backend.mu.Unlock()
	if err := st.PutProject(&Project{
		Slug: "commit-proj", Name: "Commit Project", Kind: "short", Status: "active", Dirty: true, Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSummary(KindProject, "commit-proj", "# Commit Project\n\nOld sealed summary"); err != nil {
		t.Fatal(err)
	}
	snap, ok := st.Project("commit-proj")
	if !ok {
		t.Fatal("Project(commit-proj) missing")
	}
	input := eng.projectInput(snap)
	var commitPutSeen atomic.Bool
	backend.mu.Lock()
	backend.onPut = func(env EntityEnvelope) error {
		if env.Kind == ContextEntityKindProject && string(env.ID) == "commit-proj" && strings.Contains(env.Summary, "Fresh sealed refresh summary") {
			st.metaMu.Lock()
			st.metaMu.Unlock()
			commitPutSeen.Store(true)
		}
		return nil
	}
	backend.mu.Unlock()
	if err := eng.commitProject(snap, input, projectDigest{
		Summary: "Fresh sealed refresh summary",
		OneLine: "Fresh one line",
		Goal:    "Ship SPI",
		Status:  "active",
	}); err != nil {
		t.Fatalf("commitProject: %v", err)
	}
	if !commitPutSeen.Load() {
		t.Fatalf("expected commitProject to emit ContextBackend.PutEntity after metaMu release")
	}
	sumDisk, err := os.ReadFile(st.path(KindProject, "commit-proj", "summary.md"))
	if err != nil || !bytes.HasPrefix(sumDisk, []byte("ENV1")) || bytes.Contains(sumDisk, []byte("Fresh sealed refresh summary")) {
		t.Fatalf("commitProject left unsealed summary.md on disk: err=%v", err)
	}
	if got := st.Summary(KindProject, "commit-proj"); !strings.Contains(got, "Fresh sealed refresh summary") {
		t.Fatalf("Store.Summary after commitProject = %q", got)
	}

	// 3. Cold chatFacts reads sealed chat meta.json through readCodecJSON.
	backend.mu.Lock()
	backend.onPut = nil
	backend.mu.Unlock()
	if err := st.PutChat(&Chat{
		ID: "chat-facts-1", Source: "mail", SourceID: "cf1", Kind: "dm", Name: "Facts Chat",
		SourceURL: "https://example.com/threads/1", Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	stCold, err := NewStoreWithOptions(dir, nil, WithBlobCodec(codec, nil))
	if err != nil {
		t.Fatal(err)
	}
	facts, ok := stCold.chatFacts("chat-facts-1")
	if !ok || facts.sourceURL != "https://example.com/threads/1" {
		t.Fatalf("cold chatFacts on sealed chat = (%+v, %v), want sourceURL", facts, ok)
	}

	// 4. ReconcileLegacyItemMetadata probes and repairs sealed legacy item JSON and writes completion marker.
	legacyDoc := &Item{
		Kind:    KindDoc,
		ID:      "legacy-sealed-1",
		Source:  UserWriter,
		Title:   "Legacy Sealed Doc",
		Content: "non-empty legacy body",
		Seen:    now,
	}
	// Persist without body_state and without authored signal to force a repair write.
	if err := st.writeEntityJSON(KindDoc, legacyDoc.ID, st.entityPath(KindDoc, legacyDoc.ID), map[string]any{
		"kind":    KindDoc,
		"id":      legacyDoc.ID,
		"source":  UserWriter,
		"title":   legacyDoc.Title,
		"content": legacyDoc.Content,
		"seen":    now,
	}); err != nil {
		t.Fatal(err)
	}
	rep, err := eng.ReconcileLegacyItemMetadata(context.Background())
	if err != nil {
		t.Fatalf("ReconcileLegacyItemMetadata on sealed archive: %v", err)
	}
	if rep.Writes == 0 || rep.BodyStatesSet == 0 || rep.AuthoredAdded == 0 {
		t.Fatalf("unexpected reconcile report: %+v", rep)
	}
	repairedDisk, err := os.ReadFile(st.entityPath(KindDoc, legacyDoc.ID))
	if err != nil || !bytes.HasPrefix(repairedDisk, []byte("ENV1")) {
		t.Fatalf("reconciled legacy item was not sealed on disk: err=%v", err)
	}
	repaired, ok, err := st.ItemStrict(KindDoc, legacyDoc.ID)
	if err != nil || !ok || repaired.BodyState != "complete" {
		t.Fatalf("ItemStrict after reconcile = (%+v, %v, %v)", repaired, ok, err)
	}

	// 5. Restricted search evidence & searchEntryVisible decode sealed meta.json / summary.md.
	ev := searchEvidence{
		e:     eng,
		skips: []func(string) bool{func(line string) bool { return strings.Contains(line, "FORBIDDEN_SECRET") }},
	}
	entry, ok := ev.entry(KindProject, "commit-proj")
	if !ok || entry.Name != "Commit Project" {
		t.Fatalf("searchEvidence.entry(commit-proj) on sealed archive = (%+v, %v)", entry, ok)
	}
	if !ev.text(KindProject + "/commit-proj/summary.md") {
		t.Fatalf("searchEvidence.text missed sealed summary.md")
	}
	if !eng.searchEntryVisible(KindProject, "commit-proj", nil, ev.skips) {
		t.Fatalf("searchEntryVisible rejected valid sealed project")
	}

	// 6. Store.SearchAgentBackground and SearchAgentBackgroundWithOptions decode sealed meta.json & summary.md.
	bg, _, err := st.SearchAgentBackground(context.Background(), KindProject, "fresh sealed refresh")
	if err != nil || len(bg) != 1 || bg[0].Path != "projects/commit-proj/summary.md" {
		t.Fatalf("Store.SearchAgentBackground = (%+v, %v)", bg, err)
	}
	bgOpt, _, err := SearchAgentBackgroundWithOptions(context.Background(), dir, KindProject, "fresh sealed refresh", WithBlobCodec(codec, nil))
	if err != nil || len(bgOpt) != 1 || bgOpt[0].Path != "projects/commit-proj/summary.md" {
		t.Fatalf("SearchAgentBackgroundWithOptions = (%+v, %v)", bgOpt, err)
	}
}

func TestStoreSPIRound5FullItemBodyTagPreviewSummaryPreserveTrimAndReactionPrune(t *testing.T) {
	codec := newTestAEADCodec(t, ScopePersonal)
	backend := &recordedContextBackend{}

	st, err := NewStoreWithOptions(t.TempDir(), nil, WithBlobCodec(codec, nil), WithContextBackend(backend))
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{
		Store:             st,
		RecordingDaysFunc: func() int { return 7 },
	}
	now := time.Now().UTC().Truncate(time.Second)

	// 1. GetDocuments (with body=true) and tagBodyPreview decode sealed item JSON.
	if err := st.PutItem(&Item{
		Kind:    KindDoc,
		ID:      "doc-body-sealed",
		Title:   "Sealed Body Doc",
		Content: "SEALED_FULL_BODY_PREVIEW_TEXT for tagging and batch fetch",
		Seen:    now,
	}); err != nil {
		t.Fatal(err)
	}
	batchRes, err := st.GetDocuments(
		context.Background(),
		assistantwire.KBGetParams{
			Kind:        KindDoc,
			IDs:         []assistantwire.KBDocID{"doc-body-sealed"},
			IncludeBody: true,
		},
		func(bool, string) bool { return false },
		nil,
	)
	if err != nil || len(batchRes.Documents) != 1 || string(batchRes.Documents[0].Status) != "ok" ||
		!strings.Contains(batchRes.Documents[0].Body, "SEALED_FULL_BODY_PREVIEW_TEXT") {
		t.Fatalf("GetDocuments(IncludeBody=true) on sealed doc = (%+v, %v)", batchRes, err)
	}
	if prev := st.tagBodyPreview(KindDoc, "doc-body-sealed"); !strings.Contains(prev, "SEALED_FULL_BODY_PREVIEW_TEXT") {
		t.Fatalf("tagBodyPreview on sealed doc = %q", prev)
	}

	// 2. Metadata-only updates on topics and recordings preserve existing summary.md in ContextBackend.PutEntity.
	topic := &Topic{Slug: "keep-sum-topic", Name: "Keep Sum Topic", Created: now, Updated: now}
	if err := st.putEntity(KindTopic, topic.Slug, topic, &topic.Tagging, true); err != nil {
		t.Fatal(err)
	}
	if err := st.saveTopicSummary(topic, []TopicPoint{{ID: "tp1", Kind: "fact", Text: "TOPIC_SUMMARY_MUST_STAY"}}); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	topicMetaIdx := len(backend.puts)
	backend.mu.Unlock()
	topic.Tags = []string{"meta-only-tag"}
	if err := st.putEntity(KindTopic, topic.Slug, topic, &topic.Tagging, true); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	topicPuts := append([]EntityEnvelope(nil), backend.puts[topicMetaIdx:]...)
	backend.mu.Unlock()
	if len(topicPuts) == 0 || !strings.Contains(topicPuts[len(topicPuts)-1].Summary, "TOPIC_SUMMARY_MUST_STAY") {
		t.Fatalf("topic metadata-only update lost summary in PutEntity: %+v", topicPuts)
	}

	recID := "44444444-4444-4444-8444-444444444444"
	rec := &Recording{
		ID:        recordingwire.ID(recID),
		Kind:      RecordingMeeting,
		Name:      "Keep Sum Recording",
		StartedAt: now.AddDate(0, 0, -20),
		Revision:  1,
		Complete:  true,
	}
	if err := st.saveRecording(rec, []RecordingSegment{{Start: 0, End: 2, Text: "meeting line"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSummary(KindRecording, recID, "RECORDING_SUMMARY_MUST_STAY"); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	recMetaIdx := len(backend.puts)
	backend.mu.Unlock()
	recLoaded, ok := st.Recording(recID)
	if !ok {
		t.Fatal("Recording missing")
	}
	recLoaded.Tags = []string{"rec-meta-tag"}
	if err := st.putEntity(KindRecording, recID, recLoaded, &recLoaded.Tagging, true); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	recPuts := append([]EntityEnvelope(nil), backend.puts[recMetaIdx:]...)
	backend.mu.Unlock()
	if len(recPuts) == 0 || !strings.Contains(recPuts[len(recPuts)-1].Summary, "RECORDING_SUMMARY_MUST_STAY") {
		t.Fatalf("recording metadata-only update lost summary in PutEntity: %+v", recPuts)
	}

	// 3. Retention trim publishes updated recording metadata with empty summary after recMu release.
	if err := st.putExtensionMinutes(recID, &Minutes{Title: "Trimmed Minutes", Markdown: "kept minutes"}); err != nil {
		t.Fatal(err)
	}
	var trimmedPutSeen atomic.Bool
	backend.mu.Lock()
	backend.onPut = func(env EntityEnvelope) error {
		if env.Kind == ContextEntityKindRecording && string(env.ID) == recID {
			st.recMu.Lock()
			st.recMu.Unlock()
			if env.Summary == "" && bytes.Contains(env.MetaJSON, []byte(`"trimmed_at"`)) {
				trimmedPutSeen.Store(true)
			}
		}
		return nil
	}
	backend.mu.Unlock()
	if n := eng.PruneRecordings(now); n != 0 {
		t.Fatalf("PruneRecordings(with minutes) deleted %d recordings, want 0 (trimmed)", n)
	}
	if !trimmedPutSeen.Load() {
		t.Fatalf("expected recording retention trim to emit ContextBackend.PutEntity with trimmed_at and empty summary")
	}

	// 4. Reaction-reference pruning via PruneBySource publishes updated chat metadata after locks are released.
	backend.mu.Lock()
	backend.onPut = nil
	backend.mu.Unlock()
	oldAt := now.AddDate(0, 0, -40)
	chatID := "chat-react-prune"
	if err := st.PutChat(&Chat{
		ID:       chatID,
		Source:   "mail",
		SourceID: "rp1",
		Kind:     "dm",
		Name:     "Reaction Prune Chat",
		Created:  oldAt,
		ReactionRefs: []ReactionRef{{
			MessageID: "m-old",
			At:        oldAt,
			Sender:    "Alice",
			Snippet:   "stale message",
			Reactions: []string{"THUMBSUP"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	var reactPrunePutSeen atomic.Bool
	backend.mu.Lock()
	backend.onPut = func(env EntityEnvelope) error {
		if env.Kind == ContextEntityKindChat && string(env.ID) == chatID {
			st.chatMu.Lock()
			st.metaMu.Lock()
			st.metaMu.Unlock()
			st.chatMu.Unlock()
			if !bytes.Contains(env.MetaJSON, []byte(`"reaction_refs"`)) {
				reactPrunePutSeen.Store(true)
			}
		}
		return nil
	}
	backend.mu.Unlock()
	_ = st.PruneBySource(now, 7, func(string) int { return 7 })
	if !reactPrunePutSeen.Load() {
		t.Fatalf("expected PruneBySource reaction_refs pruning to emit ContextBackend.PutEntity after locks release")
	}
}

func TestStoreSPIRound6FailClosedTopicSummarySkipBrokenSnapshotDirectIngestAndUndoGroupDelete(t *testing.T) {
	codec := newTestAEADCodec(t, ScopePersonal)
	backend := &recordedContextBackend{}

	var errEvents atomic.Int64
	st, err := NewStoreWithOptions(
		t.TempDir(),
		nil,
		WithBlobCodec(codec, nil),
		WithContextBackend(backend),
		WithContextBackendErrorHandler(func(op string, ref EntityRef, err error) {
			errEvents.Add(1)
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: st}
	now := time.Now().UTC().Truncate(time.Second)

	// 1. saveTopicSummary must fail closed when existing summary.md fails codec Open, preserving on-disk bytes.
	topic := &Topic{Slug: "fail-closed-topic", Name: "Fail Closed Topic", Created: now, Updated: now}
	if err := st.putEntity(KindTopic, topic.Slug, topic, &topic.Tagging, true); err != nil {
		t.Fatal(err)
	}
	if err := st.saveTopicSummary(topic, []TopicPoint{{ID: "tp1", Kind: "fact", Text: "original sealed fact"}}); err != nil {
		t.Fatal(err)
	}
	origSumPath := st.path(KindTopic, topic.Slug, "summary.md")
	origSumBytes, err := os.ReadFile(origSumPath)
	if err != nil {
		t.Fatal(err)
	}
	codec.failOpen.Store(true)
	if err := st.saveTopicSummary(topic, []TopicPoint{{ID: "tp1", Kind: "fact", Text: "replacement fact"}}); err == nil {
		t.Fatalf("saveTopicSummary succeeded while codec Open failed")
	}
	codec.failOpen.Store(false)
	afterSumBytes, err := os.ReadFile(origSumPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(origSumBytes, afterSumBytes) {
		t.Fatalf("saveTopicSummary overwrote unreadable sealed summary.md")
	}

	// 2. ContextBackend PutEntity is suppressed (and error handler notified) when snapshot read fails.
	if err := st.PutProject(&Project{Slug: "broken-snap", Name: "Broken Snap", Kind: "short", Status: "active", Created: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSummary(KindProject, "broken-snap", "Initial summary"); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	putsBeforeFail := len(backend.puts)
	backend.mu.Unlock()
	errBefore := errEvents.Load()
	codec.failOpen.Store(true)
	st.notifyContextPut(KindProject, "broken-snap", []byte(`{"slug":"broken-snap","name":"Broken Snap"}`), "", false)
	codec.failOpen.Store(false)
	backend.mu.Lock()
	putsAfterFail := len(backend.puts)
	backend.mu.Unlock()
	if putsAfterFail != putsBeforeFail {
		t.Fatalf("notifyContextPut emitted incomplete PutEntity despite summary Open failure (before=%d after=%d)", putsBeforeFail, putsAfterFail)
	}
	if errEvents.Load() <= errBefore {
		t.Fatalf("expected error handler to observe snapshot read failure")
	}

	// 3. Reaction-only update through direct installIngestLocked emits ContextBackend.PutEntity after locks release.
	sc := SourceChat{ID: "oc_react_direct", Kind: "dm", Name: "Direct React Chat"}
	if _, err := eng.Ingest(context.Background(), named("mail"), sc, []SourceMessage{
		{ID: "m1", At: now, SenderName: "Alice", Text: "hello reaction"},
	}); err != nil {
		t.Fatal(err)
	}
	chatID := ChatID("mail", sc.ID)
	var directReactPut atomic.Bool
	backend.mu.Lock()
	backend.onPut = func(env EntityEnvelope) error {
		if env.Kind == ContextEntityKindChat && string(env.ID) == chatID && bytes.Contains(env.MetaJSON, []byte(`"reaction_refs"`)) {
			st.ingestMu.Lock()
			st.chatMu.Lock()
			st.metaMu.Lock()
			st.metaMu.Unlock()
			st.chatMu.Unlock()
			st.ingestMu.Unlock()
			directReactPut.Store(true)
		}
		return nil
	}
	backend.mu.Unlock()
	if _, err := eng.Ingest(context.Background(), named("mail"), sc, []SourceMessage{
		{
			ID:               "m1",
			At:               now,
			SenderName:       "Alice",
			Text:             "hello reaction",
			Reactions:        []history.SourceReaction{{Key: "THUMBSUP", Count: 1, Mine: true}},
			ReactionsUpdated: true,
		},
	}); err != nil {
		t.Fatalf("reaction-only Ingest: %v", err)
	}
	if !directReactPut.Load() {
		t.Fatalf("expected reaction-only direct ingest commit to emit ContextBackend.PutEntity")
	}

	// 4. Undoing a topic group creation via UndoTopicBatch emits ContextBackend.DeleteEntity after locks release.
	var undoneGroupDeleted atomic.Bool
	backend.mu.Lock()
	backend.onPut = nil
	backend.onDelete = func(ref EntityRef) error {
		if ref.Kind == ContextEntityKindTopic && string(ref.ID) == "undo-group" {
			st.applyMu.Lock()
			st.topicMu.Lock()
			st.topicMu.Unlock()
			st.applyMu.Unlock()
			undoneGroupDeleted.Store(true)
		}
		return nil
	}
	backend.mu.Unlock()
	res, err := eng.OrganizeTopic("undo-group", TopicOrganize{
		TopicEdits: TopicEdits{NewGroup: &TopicGroup{Name: "Undo Group", Note: "temp group"}},
	}, ExtensionWriter("organizer"), false, now)
	if err != nil {
		t.Fatalf("OrganizeTopic(NewGroup): %v", err)
	}
	if _, err := eng.UndoTopicBatch("undo-group", res.Batch, ExtensionWriter("organizer"), now.Add(time.Minute)); err != nil {
		t.Fatalf("UndoTopicBatch: %v", err)
	}
	if !undoneGroupDeleted.Load() {
		t.Fatalf("expected UndoTopicBatch(NewGroup) to emit ContextBackend.DeleteEntity after locks release")
	}
}

func TestStoreSPIRound7TimelineAckAndRezoneCoverageContextPuts(t *testing.T) {
	codec := newTestAEADCodec(t, ScopePersonal)
	backend := &recordedContextBackend{}

	st, err := NewStoreWithOptions(t.TempDir(), nil, WithBlobCodec(codec, nil), WithContextBackend(backend))
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: st}
	utc := time.UTC
	if _, err := st.Rezone(utc); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, utc)

	if err := st.PutProject(&Project{
		Slug:    "ack-rezone-proj",
		Name:    "Ack Rezone Project",
		Kind:    "short",
		Status:  "active",
		Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	// Lock summary via user update so ack_timeline_through is allowed.
	if _, err := eng.ApplyUser(KindProject, "ack-rezone-proj", UserUpdate{
		Update: Update{Summary: "Locked human summary"},
	}); err != nil {
		t.Fatalf("ApplyUser(summary): %v", err)
	}
	if err := st.AppendLog("ack-rezone-proj", now.Add(time.Hour), "Chat A", "new milestone reached"); err != nil {
		t.Fatal(err)
	}
	detail, err := eng.Get(KindProject, "ack-rezone-proj", 0)
	if err != nil || detail.Freshness == nil {
		t.Fatalf("Get(ack-rezone-proj) = (%+v, %v)", detail, err)
	}
	projCur, ok := st.Project("ack-rezone-proj")
	if !ok {
		t.Fatal("Project(ack-rezone-proj) missing")
	}
	timeline := st.projectTimeline(projCur, false)
	if timeline.end <= 0 {
		t.Fatalf("unexpected timeline end %d", timeline.end)
	}

	// 1. Standalone ack_timeline_through emits ContextBackend.PutEntity strictly after applyMu and archive locks release.
	var ackPutSeen atomic.Bool
	backend.mu.Lock()
	backend.onPut = func(env EntityEnvelope) error {
		if env.Kind == ContextEntityKindProject && string(env.ID) == "ack-rezone-proj" {
			st.applyMu.Lock()
			st.metaMu.Lock()
			st.mu.Lock()
			st.mu.Unlock()
			st.metaMu.Unlock()
			st.applyMu.Unlock()
			if bytes.Contains(env.MetaJSON, []byte(`"field_coverage"`)) && strings.Contains(env.Summary, "Locked human summary") {
				ackPutSeen.Store(true)
			}
		}
		return nil
	}
	backend.mu.Unlock()

	ackThrough := timeline.end
	if _, err := eng.ApplyUser(KindProject, "ack-rezone-proj", UserUpdate{
		AckTimelineThrough: &ackThrough,
		AckTimelineHash:    detail.Freshness.TimelineHash,
	}); err != nil {
		t.Fatalf("ApplyUser(ack_timeline_through): %v", err)
	}
	if !ackPutSeen.Load() {
		t.Fatalf("expected ack_timeline_through to emit ContextBackend.PutEntity after releasing applyMu/metaMu")
	}

	// 2. Store.Rezone into a different timezone rewrites coverage offsets/hashes and emits ContextBackend.PutEntity
	//    strictly after archive locks release.
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	var rezonePutSeen atomic.Bool
	backend.mu.Lock()
	backend.onPut = func(env EntityEnvelope) error {
		if env.Kind == ContextEntityKindProject && string(env.ID) == "ack-rezone-proj" {
			st.metaMu.Lock()
			st.mu.Lock()
			st.mu.Unlock()
			st.metaMu.Unlock()
			if bytes.Contains(env.MetaJSON, []byte(`"timeline_before_rezone"`)) {
				rezonePutSeen.Store(true)
			}
		}
		return nil
	}
	backend.mu.Unlock()

	if moved, err := st.Rezone(shanghai); err != nil || moved == 0 {
		t.Fatalf("Rezone(Asia/Shanghai) = (%d, %v), want moved > 0", moved, err)
	}
	if !rezonePutSeen.Load() {
		t.Fatalf("expected Store.Rezone coverage update to emit ContextBackend.PutEntity after archive locks release")
	}
}

func TestStoreSPIRound8DistillSummaryHashTransientOpenErrorAndRecordingCoreMeta(t *testing.T) {
	codec := newTestAEADCodec(t, ScopePersonal)

	dir := t.TempDir()
	st, err := NewStoreWithOptions(dir, nil, WithBlobCodec(codec, nil))
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Store: st}

	// 1. Transient BlobCodec.Open failure must NOT hash or cache ciphertext in distillHashes.
	const chatID = "oc_distill_flaky"
	chat := &Chat{ID: chatID, Name: "Distill Chat", People: []string{"alice"}}
	if err := st.putEntity(KindChat, chatID, chat, &chat.Tagging, false); err != nil {
		t.Fatal(err)
	}
	if err := st.putSummary(KindChat, chatID, "Stable plaintext summary for distillation.", false); err != nil {
		t.Fatal(err)
	}
	wantHash := summaryHash("Stable plaintext summary for distillation.")

	codec.failOpen.Store(true)
	if got := st.distillSummaryHash(chatID); got != "" {
		t.Fatalf("distillSummaryHash during codec Open failure = %q, want empty", got)
	}
	st.distillHashes.mu.Lock()
	_, cached := st.distillHashes.entries[distillSourceKey{KindChat, chatID}]
	st.distillHashes.mu.Unlock()
	if cached {
		t.Fatalf("distillSummaryHash must not cache an entry after a BlobCodec.Open failure")
	}

	// Once the codec recovers, the next lookup must re-read and return the true plaintext hash.
	codec.failOpen.Store(false)
	if got := st.distillSummaryHash(chatID); got != wantHash {
		t.Fatalf("distillSummaryHash after codec recovery = %q, want %q", got, wantHash)
	}
	readsAfterRecovery := st.distillHashes.reads
	if got := st.distillSummaryHash(chatID); got != wantHash || st.distillHashes.reads != readsAfterRecovery {
		t.Fatalf("expected cached plaintext hash after recovery: got=%q reads=%d (was %d)", got, st.distillHashes.reads, readsAfterRecovery)
	}

	// 2. recordingCore.ReadRecordingMetaLocked decodes sealed trimmed recording meta.json under Files lock.
	const recID = "123e4567-e89b-42d3-a456-426614174088"
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	rec := &Recording{ID: recordingwire.ID(recID), Title: "Trimmed Meeting", Kind: RecordingMeeting, StartedAt: now.Add(-time.Hour), Complete: true}
	if err := st.commitRecording(rec, []RecordingSegment{{Start: 0, End: 5, Text: "hello"}}); err != nil {
		t.Fatal(err)
	}
	st.recFilesMu.Lock()
	if err := st.putTrimmedMeta(rec, now); err != nil {
		st.recFilesMu.Unlock()
		t.Fatal(err)
	}
	// On-disk meta.json must be sealed ciphertext (not raw JSON).
	diskRaw, err := os.ReadFile(st.path(KindRecording, recID, "meta.json"))
	if err != nil {
		st.recFilesMu.Unlock()
		t.Fatal(err)
	}
	if bytes.Contains(diskRaw, []byte("trimmed_at")) {
		st.recFilesMu.Unlock()
		t.Fatalf("expected trimmed meta.json to be sealed on disk, got plaintext: %s", diskRaw)
	}
	core := RecordingCore(eng)
	metaReader, ok := core.(interface {
		ReadRecordingMetaLocked(recordingwire.ID) ([]byte, error)
	})
	if !ok {
		st.recFilesMu.Unlock()
		t.Fatalf("RecordingCore must implement ReadRecordingMetaLocked")
	}
	openedMeta, err := metaReader.ReadRecordingMetaLocked(recordingwire.ID(recID))
	st.recFilesMu.Unlock()
	if err != nil {
		t.Fatalf("ReadRecordingMetaLocked: %v", err)
	}
	var decoded struct {
		TrimmedAt *time.Time `json:"trimmed_at"`
	}
	if err := json.Unmarshal(openedMeta, &decoded); err != nil || decoded.TrimmedAt == nil {
		t.Fatalf("decoded trimmed meta = (%+v, %v), raw=%s", decoded, err, openedMeta)
	}
}

