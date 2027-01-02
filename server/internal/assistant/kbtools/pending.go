package kbtools

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/outboundscan"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Pending writes are private KB records. Search skips dot directories and no
// entity, edge, receipt or index entry exists for these bytes until promotion.
// The queue contains the record itself, so restarting needs no in-memory job.
const pendingDir = ".pending-writes"

type updateArgs struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	kb.UserUpdate
}

type pendingWrite struct {
	Category string `json:"category"`
	Tool     string `json:"tool"`
	Space    string `json:"space"`
	NotOwner bool   `json:"not_owner"`
	Retain   bool   `json:"retain"`
	Target   string `json:"target"`
	Stamp    int64  `json:"stamp"`
	// Gen is the stable creation incarnation of the target (created/seen
	// timestamp); empty when the target was absent at capture.
	Gen string `json:"gen,omitempty"`
	// Sidecars fingerprints whole-value files that an update can replace without
	// touching the primary metadata file (chat summary, person profile).
	Sidecars map[string]int64 `json:"sidecars,omitempty"`
	// Endpoints pins relation source and target incarnations (kind/id -> generation).
	Endpoints map[string]string `json:"endpoints,omitempty"`
	Args      json.RawMessage   `json:"args"`
}

type pendingFingerprint struct {
	target    string
	stamp     int64
	gen       string
	sidecars  map[string]int64
	endpoints map[string]string
}

// capturePendingFingerprint pins the destination before classification starts,
// so an edit landing during a slow or failed model call is not folded into the
// baseline and later replayed over the newer content. All stats run under the
// same apply lock that serializes user updates.
func capturePendingFingerprint(e *kb.Engine, tool string, args json.RawMessage) (pendingFingerprint, error) {
	p := pendingWrite{Tool: tool, Args: args}
	var fp pendingFingerprint
	var err error
	e.WithApplyLock(func() {
		id, stamp, gen, sidecars, endpoints, targetErr := p.target(e)
		if targetErr != nil {
			err = targetErr
			return
		}
		fp = pendingFingerprint{target: id, stamp: stamp, gen: gen, sidecars: sidecars, endpoints: endpoints}
	})
	return fp, err
}

func (c *Component) savePending(ctx context.Context, e *kb.Engine, tool string, args json.RawMessage, refusal error, fp pendingFingerprint, fpErr error) (string, error) {
	var failure sceneuse.TagFailure
	caller := kbrel.CallerFromContext(ctx)
	if !errors.As(refusal, &failure) || !kbrel.CanWrite(caller) || e.Store.ReadOnly() {
		return "", refusal
	}
	// The queue also holds structural arguments that UpdateWriteText omits.
	if pendingCredentials(args) {
		return "", errors.New("plaintext credentials are never stored in the knowledge base")
	}
	if fpErr != nil {
		return "", fpErr
	}
	p := pendingWrite{Category: "unknown", Tool: tool, Space: caller.Space, Args: args,
		NotOwner: caller.Guest || c.host.OutwardReader(ctx) || requestrole.NotOwner(ctx),
		Retain:   canRetainSummary(ctx),
		Target:   fp.target, Stamp: fp.stamp, Gen: fp.gen, Sidecars: fp.sidecars, Endpoints: fp.endpoints}
	if err := p.store(e.Store.Dir); err != nil {
		return "", errors.New("could not save the private pending knowledge write")
	}
	receipt := "Saved privately (categories: unknown). Classification pending."
	if tool == "kb_update" {
		var update updateArgs
		if json.Unmarshal(args, &update) == nil {
			for _, ignored := range kb.UserUnsupported(update.Kind, update.UserUpdate) {
				receipt += "\nNot saved: " + ignored.Field + " (" + ignored.Reason + ")."
			}
		}
	}
	return receipt, nil
}

// Inspect the exact stored payload and each decoded string, including structural
// fields and duplicate keys that would disappear when unmarshaled into a struct.
func pendingCredentials(args json.RawMessage) bool {
	if outboundscan.HasCredential(string(args)) {
		return true
	}
	d := json.NewDecoder(bytes.NewReader(args))
	for {
		token, err := d.Token()
		if err != nil {
			return err != io.EOF
		}
		if s, ok := token.(string); ok && outboundscan.HasCredential(s) {
			return true
		}
	}
}

// Pin the destination before waiting for the model. Recheck after the call
// so a delayed replacement cannot routinely overwrite a newer edit. An
// append-only project log may coexist with other appends to the same project.
// Sidecar files are included because chat summaries and person profiles are
// whole-value writes that leave meta.json untouched once origin and locks are set.
func (p pendingWrite) target(e *kb.Engine) (string, int64, string, map[string]int64, map[string]string, error) {
	var a struct{ Kind, ID string }
	if json.Unmarshal(p.Args, &a) != nil || !knowledge.RPCKind(a.Kind) || strings.TrimSpace(a.ID) == "" {
		return "", 0, "", nil, nil, kb.ErrNotFound
	}
	id, _ := e.ResolveEntityID(a.Kind, a.ID, nil)
	// An implicit project create derives its directory slug from
	// Slug(cmp.Or(name, id)), exactly as projectForUpdate does. Explicit
	// create:true already carries the validated canonical slug.
	if a.Kind == kb.KindProject && !entityFileExists(e, a.Kind, id) {
		var update updateArgs
		if json.Unmarshal(p.Args, &update) == nil && (update.Create == nil || !*update.Create) {
			if slug := kb.Slug(cmp.Or(update.Name, a.ID)); slug != "" && slug != id {
				id = slug
			}
		}
	}
	if e.ArchiveHidden(a.Kind, id) {
		return "", 0, "", nil, nil, kb.ErrNotFound
	}
	path := e.Store.Path(a.Kind, id, "meta.json")
	switch a.Kind {
	case kb.KindDoc, kb.KindMeeting, kb.KindEvent:
		path = e.Store.Path(a.Kind, id) + ".json"
	}
	if p.Tool == "kb_relations" {
		path = filepath.Join(e.Store.Dir, ".relations.json")
	}
	st, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", 0, "", nil, nil, kb.ErrNotFound
	}
	var stamp int64
	var gen string
	// For an absent project, pin the existing trash incarnation when the slug
	// is already deleted. A pre-existing trash entry may be recreated by the
	// normal update path; a deletion that happens after capture changes the
	// marker and fails the replay check.
	if errors.Is(err, os.ErrNotExist) && a.Kind == kb.KindProject {
		gen = e.ProjectTrashMarker(id)
	}
	if err == nil {
		stamp = st.ModTime().UnixNano()
		gen = entityGeneration(path)
	}
	sidecars := map[string]int64{}
	if p.Tool == "kb_update" {
		for _, name := range sidecarFiles(a.Kind) {
			info, statErr := os.Stat(e.Store.Path(a.Kind, id, name))
			switch {
			case errors.Is(statErr, os.ErrNotExist):
				sidecars[name] = -1
			case statErr != nil:
				return "", 0, "", nil, nil, kb.ErrNotFound
			default:
				sidecars[name] = info.ModTime().UnixNano()
			}
		}
	}
	var endpoints map[string]string
	if p.Tool == "kb_relations" {
		endpoints = relationEndpointGenerations(e, p.Args)
	}
	return id, stamp, gen, sidecars, endpoints, nil
}

// relationEndpointGenerations pins the source and every relation target to
// its current creation incarnation so a delete/recreate cannot receive a
// stale deferred edge.
func relationEndpointGenerations(e *kb.Engine, raw json.RawMessage) map[string]string {
	var a relationArgs
	if json.Unmarshal(raw, &a) != nil {
		return nil
	}
	out := map[string]string{}
	add := func(kind, ref string) {
		if kind == "" || ref == "" {
			return
		}
		resolved, _ := e.ResolveEntityID(kind, ref, nil)
		out[kind+"/"+resolved] = entityGeneration(primaryEntityPath(e, kind, resolved))
	}
	add(a.Kind, a.ID)
	pinTarget := func(relationKind, target string) {
		// resolveRelationTarget accepts bare ids and display names and returns
		// the canonical kind/id; bare targets must be pinned too.
		ref, err := resolveRelationTarget(e, a.Kind, relationKind, target, false)
		if err != nil {
			return
		}
		if targetKind, targetID, ok := kbrel.SplitRef(ref); ok {
			add(targetKind, targetID)
		}
	}
	for _, arg := range a.RelationsAdd {
		pinTarget(arg.Kind, arg.To)
	}
	for _, arg := range a.RelationsRemove {
		pinTarget(arg.Kind, arg.To)
	}
	return out
}

func primaryEntityPath(e *kb.Engine, kind, id string) string {
	if kind == kb.KindDoc || kind == kb.KindMeeting || kind == kb.KindEvent {
		return e.Store.Path(kind, id) + ".json"
	}
	return e.Store.Path(kind, id, "meta.json")
}

// entityGeneration reads the stable creation marker from the primary entity
// JSON. Projects, chats, people and topics use "created"; items use "seen".
// Entities without either marker (people) fall back to a hash of the metadata,
// which changes across delete/recreate even though profile-only sidecar
// writes leave meta.json untouched.
func entityGeneration(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	for _, key := range []string{"created", "seen"} {
		if value, ok := fields[key]; ok {
			return string(bytes.TrimSpace(value))
		}
	}
	sum := sha256.Sum256(raw)
	return "meta:" + hex.EncodeToString(sum[:8])
}

func entityFileExists(e *kb.Engine, kind, id string) bool {
	_, err := os.Stat(primaryEntityPath(e, kind, id))
	return err == nil
}

// sidecarFiles lists whole-value files that user updates replace without
// rewriting the entity metadata file.
func sidecarFiles(kind string) []string {
	switch kind {
	case kb.KindChat:
		return []string{"summary.md"}
	case kb.KindPerson:
		return []string{"profiles.json", "summary.md"}
	case kb.KindProject, kb.KindTopic:
		return []string{"summary.md"}
	default:
		return nil
	}
}

func (p pendingWrite) unchanged(e *kb.Engine) bool {
	id, stamp, gen, sidecars, endpoints, err := p.target(e)
	if err != nil || p.Target != id {
		return false
	}
	if stamp == p.Stamp && gen == p.Gen && maps.Equal(sidecars, p.Sidecars) && maps.Equal(endpoints, p.Endpoints) {
		return true
	}
	// An append-only project log never replaces a sidecar, but it may only
	// coexist with edits in the same creation incarnation. A delete/recreate
	// cycle must hold the stale log for review instead of appending to the new
	// project.
	if p.Tool != "kb_update" || p.Stamp != 0 && stamp == 0 || gen != p.Gen {
		return false
	}
	var a updateArgs
	if json.Unmarshal(p.Args, &a) != nil || a.Kind != kb.KindProject || a.Log == "" {
		return false
	}
	for name := range rawObjectFields(p.Args) {
		switch name {
		case "kind", "id", "log", "source", "op_id":
		default:
			return false
		}
	}
	return true
}

func (p pendingWrite) store(base string) error {
	dir := filepath.Join(base, pendingDir)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if !privateDir(dir) {
		return errors.New("unsafe pending directory")
	}
	name := fmt.Sprintf("%d-0-%s.pending", time.Now().UnixNano(), rand.Text())
	return p.writeFile(filepath.Join(dir, name))
}

func (p pendingWrite) writeFile(path string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(p)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func privateDir(dir string) bool {
	info, err := os.Lstat(dir)
	// Windows reports synthetic broad permission bits; only POSIX carries the real mode.
	return err == nil && info.IsDir() && (!osproc.PosixFileMode || info.Mode().Perm()&0077 == 0)
}

type writeTagger func(context.Context, string, string, time.Duration) ([]string, error)
type trackPolicy func(context.Context, string) sceneuse.InfoUse

// RetryPendingWrites runs in the single KB lane for this store. File names
// order due work ahead of backed-off attempts. Limit model work per round.
func RetryPendingWrites(ctx context.Context, e *kb.Engine, tables sceneuse.Tables, track trackPolicy, tag writeTagger, budget time.Duration) {
	dir := filepath.Join(e.Store.Dir, pendingDir)
	if e.Store.ReadOnly() || !privateDir(dir) {
		return
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	left := 4
	for _, f := range files {
		if ctx.Err() != nil || left == 0 {
			return
		}
		if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".pending") {
			continue
		}
		parts := strings.SplitN(f.Name(), "-", 3)
		if len(parts) != 3 {
			continue
		}
		due, err := strconv.ParseInt(parts[0], 10, 64)
		attempt, parseErr := strconv.ParseUint(parts[1], 10, 8)
		if err != nil || parseErr != nil || due > time.Now().UnixNano() {
			continue
		}
		path := filepath.Join(dir, f.Name())
		raw, err := os.ReadFile(path)
		var p pendingWrite
		if err != nil {
			continue
		}
		if json.Unmarshal(raw, &p) != nil || p.Category != "unknown" || (p.Tool != "kb_update" && p.Tool != "kb_relations") {
			hold(path)
			continue
		}
		text := UpdateWriteText(p.Args)
		if text == "" || outboundscan.HasCredential(text) || pendingCredentials(p.Args) || tables.PolicyOf(track(ctx, p.Space)).DeniesKBWrite() {
			hold(path)
			continue
		}
		left--
		cats, err := tag(ctx, text, p.Space, budget)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			// Persist exponential backoff across restarts, capped at roughly four hours.
			next := time.Now().Add(time.Minute << min(attempt, 8))
			name := fmt.Sprintf("%d-%d-%s", next.UnixNano(), min(attempt+1, 8), parts[2])
			_ = os.Rename(path, filepath.Join(dir, name))
			continue
		}
		info := track(ctx, p.Space)
		info.Categories = append(info.Categories, cats...)
		approved, err := sceneuse.EvaluateKBWrite(tables, info, nil, nil)
		// Claim before applying. An interrupted or rejected mutation stays
		// private for inspection rather than replaying a possibly completed edit.
		if ctx.Err() != nil || !hold(path) {
			continue
		}
		if err == nil && (p.Tool != "kb_relations" || len(approved) == 0) {
			applied, applyErr := p.apply(ctx, e, approved)
			if applyErr == nil && applied {
				_ = os.Remove(path + ".held")
				continue
			}
		}
		// Preserve a confirmed category even when the graph cannot carry it,
		// the policy changed or another edit won. No content enters the log.
		p.Category = sceneuse.CategorySummary(info)
		if err := p.writeFile(path + ".held"); err != nil && e.Logf != nil {
			e.Logf("kb: could not update private classification metadata")
		}
		if e.Logf != nil {
			e.Logf("kb: a private pending write needs review")
		}
	}
}

func hold(path string) bool {
	return os.Rename(path, path+".held") == nil
}

func (p pendingWrite) apply(ctx context.Context, e *kb.Engine, cats []string) (bool, error) {
	switch p.Tool {
	case "kb_update":
		var a updateArgs
		if err := json.Unmarshal(p.Args, &a); err != nil {
			return false, err
		}
		if err := kb.ValidateUserUpdatePayload(p.Args); err != nil {
			return false, err
		}
		if a.Unmerge || a.MergeInto != "" || a.RepublishSummary || len(a.RetireMemory) != 0 {
			return false, kb.ErrNotOwner
		}
		for _, cat := range cats {
			if !kbwire.IsSensitiveCategory(cat) {
				return false, errors.New("unsupported sensitivity")
			}
		}
		if a.AckTimelineThrough == nil && a.LockLists == nil {
			a.LockLists = new(false)
		}
		a.NotOwner, a.LocalOnly, a.SensitiveCategories = p.NotOwner, !p.Retain, cats
		// Revalidate the fingerprint under the same applyMu that serializes the
		// write, so a foreground edit cannot land between the check and the apply.
		ownerRetain := !p.NotOwner && p.Space == "" && p.Retain
		_, applied, err := e.ApplyUserChecked(a.Kind, a.ID, a.UserUpdate, ownerRetain, func() bool {
			return p.unchanged(e)
		})
		return applied, err
	case "kb_relations":
		var a relationArgs
		if err := json.Unmarshal(p.Args, &a); err != nil {
			return false, err
		}
		caller := kbrel.Caller{Known: true, Space: p.Space}
		if err := validateRelationPayload(e, &caller, a.Kind, a.ID, a.RelationsAdd, a.RelationsRemove); err != nil {
			return false, err
		}
		// The fingerprint is rechecked under the relation ledger lock together
		// with the update, so a concurrent edit cannot be overwritten.
		applied, err := applyRelationArgsGuarded(kbrel.WithCaller(ctx, caller), e, a.Kind, a.ID,
			a.RelationsAdd, a.RelationsRemove, func() bool { return p.unchanged(e) })
		return applied, err
	}
	return false, errors.New("unknown pending write")
}
