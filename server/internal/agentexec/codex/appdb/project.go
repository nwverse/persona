package appdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

// CodexAppProject is one Codex Desktop project: its display name and the folder roots it owns.
type CodexAppProject struct {
	Name      string   `json:"name"`
	RootPaths []string `json:"rootPaths"`
}

const (
	GlobalStateSQLiteName           = ".codex-global-state.sqlite"
	GlobalStateJSONName             = ".codex-global-state.json"
	GlobalStateOwnerMigrationPrefix = "electron-owner-value:app-server-projects-migration-by-host:"
)

// Program resolves the sqlite3 executable the readers run. The node package injects its
// test-overridable resolver so the moved readers keep the historical injection seam.
type Program func() (string, error)

// GlobalStateExists reports whether either global-state source file is present.
func GlobalStateExists(home string) bool {
	if _, err := os.Stat(filepath.Join(home, GlobalStateSQLiteName)); err == nil {
		return true
	}
	_, err := os.Stat(filepath.Join(home, GlobalStateJSONName))
	return err == nil
}

// Snapshot is the merged project/assignment catalog read from the global-state and native
// databases. Nothing writes to any source; a failed refresh preserves the last snapshot.
type Snapshot struct {
	Projects          map[string]CodexAppProject
	Order             []string
	ThreadProjects    map[string]string // active native thread id -> canonical project id; empty means confirmed projectless
	NativeProjectIDs  map[string]string // native project id -> canonical project id
	LegacyAssignments map[string]string // thread id -> project id from global state
	Projectless       []string          // thread ids explicitly in projectless-thread-ids
	Unread            []string          // local unread thread ids from electron-thread-read-state-v1
	Stamp             string            // source stamp of the last complete successful refresh
	Revision          uint64            // also changes when a previously unavailable reader becomes usable
}

type GlobalState struct {
	Projects    map[string]CodexAppProject
	Order       []string
	Mapped      map[string]map[string]string
	Migrations  []map[string]json.RawMessage
	Assignments map[string]json.RawMessage
	Projectless []string
	ReadState   struct {
		UnreadByIdentity map[string]map[string][]string `json:"unreadByIdentity"`
	}
}

// Migration is one app-server project migration marker.
type Migration struct {
	ThreadAssignmentsMigrated     bool     `json:"threadAssignmentsMigrated"`
	ThreadAssignmentsReadMigrated bool     `json:"threadAssignmentsReadMigrated"`
	PendingThreadAssignmentIDs    []string `json:"pendingThreadAssignmentIds"`
}

// FolderKey normalizes a path for host/project identity comparison (Windows paths are
// case-insensitive), matching the node package's historical folderKey.
func FolderKey(p string) string {
	p = localpath.StripWinExtendedPath(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// HomeMatches reports whether a "local:<home>" host identity names the same home as home.
func HomeMatches(host, home string) bool {
	mappedHome, ok := strings.CutPrefix(host, "local:")
	return ok && filepath.IsAbs(mappedHome) && FolderKey(filepath.Clean(mappedHome)) == FolderKey(filepath.Clean(home))
}

// DecodeGlobalStateEntry decodes one settings key/value pair into raw.
func DecodeGlobalStateEntry(raw *GlobalState, key string, value json.RawMessage) error {
	switch {
	case key == "local-projects":
		return json.Unmarshal(value, &raw.Projects)
	case key == "project-order":
		return json.Unmarshal(value, &raw.Order)
	case key == "app-server-project-id-by-legacy-project-id-by-host":
		return json.Unmarshal(value, &raw.Mapped)
	case key == "app-server-projects-migration-by-host" || strings.HasPrefix(key, GlobalStateOwnerMigrationPrefix):
		var markers map[string]json.RawMessage
		if err := json.Unmarshal(value, &markers); err != nil {
			return err
		}
		if len(markers) > 0 {
			raw.Migrations = append(raw.Migrations, markers)
		}
		return nil
	case key == "thread-project-assignments":
		return json.Unmarshal(value, &raw.Assignments)
	case key == "projectless-thread-ids":
		return json.Unmarshal(value, &raw.Projectless)
	case key == "electron-thread-read-state-v1":
		return json.Unmarshal(value, &raw.ReadState)
	default:
		return nil
	}
}

// ReadGlobalStateSQLite reads the global-state settings table from the SQLite source.
func ReadGlobalStateSQLite(ctx context.Context, stateDB string, resolve Program) (GlobalState, bool, error) {
	if _, err := os.Stat(stateDB); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return GlobalState{}, false, nil
		}
		return GlobalState{}, false, fmt.Errorf("read Codex global state: %w", err)
	}
	sqlite, err := resolve()
	if errors.Is(err, exec.ErrNotFound) {
		return GlobalState{}, false, nil
	}
	if err != nil {
		return GlobalState{}, false, err
	}
	q := `SELECT key, value FROM settings WHERE scope = 'global' AND (` +
		`key IN ('local-projects', 'project-order', 'app-server-project-id-by-legacy-project-id-by-host', ` +
		`'app-server-projects-migration-by-host', 'thread-project-assignments', 'projectless-thread-ids', ` +
		`'electron-thread-read-state-v1') ` +
		`OR key LIKE '` + GlobalStateOwnerMigrationPrefix + `%') ORDER BY key`
	out, err := Query(ctx, sqlite, stateDB, q)
	if err != nil {
		// Distinguish an unrelated database without a settings table from a locked, malformed, or incompatible one.
		if colsOut, colErr := Query(ctx, sqlite, stateDB, `SELECT name FROM pragma_table_info('settings')`); colErr == nil {
			var cols []struct {
				Name string `json:"name"`
			}
			if len(bytes.TrimSpace(colsOut)) == 0 || (json.Unmarshal(colsOut, &cols) == nil && len(cols) == 0) {
				return GlobalState{}, false, nil
			}
		}
		return GlobalState{}, false, fmt.Errorf("read Codex global state: %w", err)
	}
	var rows []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if len(bytes.TrimSpace(out)) != 0 {
		if err := json.Unmarshal(out, &rows); err != nil {
			return GlobalState{}, false, fmt.Errorf("decode Codex global state: %w", err)
		}
	}
	var raw GlobalState
	for _, row := range rows {
		if err := DecodeGlobalStateEntry(&raw, row.Key, json.RawMessage(row.Value)); err != nil {
			return GlobalState{}, false, fmt.Errorf("decode Codex global state %s: %w", row.Key, err)
		}
	}
	return raw, true, nil
}

// ReadGlobalStateJSON reads the global-state JSON source.
func ReadGlobalStateJSON(stateJSON string) (GlobalState, bool, error) {
	b, err := os.ReadFile(stateJSON)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return GlobalState{}, false, nil
		}
		return GlobalState{}, false, fmt.Errorf("read Codex project state: %w", err)
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(b, &entries); err != nil {
		return GlobalState{}, false, fmt.Errorf("read Codex project state: %w", err)
	}
	var raw GlobalState
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		if err := DecodeGlobalStateEntry(&raw, key, entries[key]); err != nil {
			return GlobalState{}, false, fmt.Errorf("read Codex project state: %w", err)
		}
	}
	return raw, true, nil
}

// ReadDesktopSnapshot merges the global-state and native project sources into one snapshot.
func ReadDesktopSnapshot(ctx context.Context, home, stateDB, stateJSON, db string, resolve Program) (Snapshot, error) {
	raw, found, err := ReadGlobalStateSQLite(ctx, stateDB, resolve)
	if err != nil {
		return Snapshot{}, err
	}
	if !found {
		raw, found, err = ReadGlobalStateJSON(stateJSON)
		if err != nil {
			return Snapshot{}, err
		}
	}
	projects := maps.Clone(raw.Projects)
	if projects == nil {
		projects = map[string]CodexAppProject{}
	}
	native, nativeOrder, supported, err := ReadNativeProjects(ctx, db, resolve)
	if err != nil {
		return Snapshot{}, err
	}
	if !found && !supported {
		return Snapshot{}, nil
	}
	var threads map[string]string
	if supported {
		threads, err = ReadNativeProjectThreads(ctx, db, resolve)
		if err != nil {
			return Snapshot{}, err
		}
	}

	// Host identities include the Codex home. Never borrow another local profile's or a remote host's mapping.
	legacyByNative := map[string]string{}
	for host, mapping := range raw.Mapped {
		if !HomeMatches(host, home) {
			continue
		}
		for _, legacy := range slices.Sorted(maps.Keys(mapping)) {
			id := mapping[legacy]
			if id != "" && (legacyByNative[id] == "" || legacy < legacyByNative[id]) {
				legacyByNative[id] = legacy
			}
		}
	}
	order := make([]string, 0, len(projects)+len(native))
	seen := map[string]bool{}
	appendID := func(id string) {
		if _, ok := projects[id]; id != "" && ok && !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
	}
	nativeIDs := map[string]string{}
	for _, id := range nativeOrder {
		key := id
		if legacy := legacyByNative[id]; legacy != "" {
			key = legacy
		}
		projects[key] = native[id]
		nativeIDs[id] = key
		// The app may have cached the native id already as well as its legacy id.
		if key != id {
			delete(projects, id)
		}
		appendID(key)
	}
	for _, id := range raw.Order {
		appendID(id)
	}
	for _, id := range slices.Sorted(maps.Keys(projects)) {
		appendID(id)
	}
	// A null native project predates migration as well as representing explicit removal. Only completed local
	// membership migration can override the legacy record, and pending or previously unknown chats stay untouched.
	authoritative, foundMigration := false, false
	pending := map[string]bool{}
	for _, markers := range raw.Migrations {
		for host, marker := range markers {
			if !HomeMatches(host, home) {
				continue
			}
			// Older clients used numeric markers, and unrelated hosts may still do so.
			// Only a complete, understood marker for this home can remove a legacy assignment.
			var migration Migration
			complete := json.Unmarshal(marker, &migration) == nil && migration.ThreadAssignmentsMigrated && migration.ThreadAssignmentsReadMigrated
			if !foundMigration {
				authoritative = complete
				foundMigration = true
			} else {
				authoritative = authoritative && complete
			}
			for _, thread := range migration.PendingThreadAssignmentIDs {
				pending[thread] = true
			}
		}
	}
	known := map[string]bool{}
	legacyAssignments := map[string]string{}
	for thread, entry := range raw.Assignments {
		known[thread] = true
		var parsed struct {
			ProjectID string `json:"projectId"`
		}
		if json.Unmarshal(entry, &parsed) == nil {
			legacyAssignments[thread] = parsed.ProjectID
		}
	}
	for _, thread := range raw.Projectless {
		known[thread] = true
	}
	var unread []string
	for _, hosts := range raw.ReadState.UnreadByIdentity {
		for host, ids := range hosts {
			if !strings.HasPrefix(host, "local:") {
				continue
			}
			unread = append(unread, ids...)
		}
	}
	slices.Sort(unread)
	unread = slices.Compact(unread)
	assigned := map[string]string{}
	for thread, id := range threads {
		if id == "" {
			if authoritative && known[thread] && !pending[thread] {
				assigned[thread] = ""
			}
		} else if key, ok := nativeIDs[id]; ok {
			assigned[thread] = key
		}
	}
	return Snapshot{
		Projects:          projects,
		Order:             order,
		ThreadProjects:    assigned,
		NativeProjectIDs:  nativeIDs,
		LegacyAssignments: legacyAssignments,
		Projectless:       raw.Projectless,
		Unread:            unread,
	}, nil
}

// ReadNativeProjects recognizes an older Codex database with no project tables as an absent source. A schema
// error in existing tables, a locked database, or malformed data remains an error, not an empty successful refresh.
func ReadNativeProjects(ctx context.Context, db string, resolve Program) (map[string]CodexAppProject, []string, bool, error) {
	if db == "" {
		return nil, nil, false, nil
	}
	sqlite, err := resolve()
	if errors.Is(err, exec.ErrNotFound) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	// Both root and path have shipped as the root column, and older catalogs have
	// no saved positions. Inspect capabilities before choosing the read query so
	// a missing source is distinct from a broken or temporarily unreadable one.
	out, err := Query(ctx, sqlite, db,
		`SELECT 'projects' AS tableName, name FROM pragma_table_info('projects') UNION ALL `+
			`SELECT 'project_roots' AS tableName, name FROM pragma_table_info('project_roots')`)
	if err != nil {
		return nil, nil, false, fmt.Errorf("read Codex project schema: %w", err)
	}
	var columns []struct {
		TableName string `json:"tableName"`
		Name      string `json:"name"`
	}
	if len(bytes.TrimSpace(out)) != 0 {
		if err := json.Unmarshal(out, &columns); err != nil {
			return nil, nil, false, fmt.Errorf("decode Codex project schema: %w", err)
		}
	}
	projectColumns, rootColumns := map[string]bool{}, map[string]bool{}
	for _, column := range columns {
		switch column.TableName {
		case "projects":
			projectColumns[column.Name] = true
		case "project_roots":
			rootColumns[column.Name] = true
		}
	}
	if len(projectColumns) == 0 {
		return nil, nil, false, nil
	}
	rootColumn := "path"
	if !rootColumns[rootColumn] {
		rootColumn = "root"
	}
	if !projectColumns["id"] || !projectColumns["name"] || !rootColumns["project_id"] || !rootColumns[rootColumn] {
		return nil, nil, false, errors.New("read Codex projects: unsupported project catalog schema")
	}
	orderBy := []string{}
	if projectColumns["position"] {
		orderBy = append(orderBy, "p.position")
	}
	orderBy = append(orderBy, "p.id")
	if rootColumns["position"] {
		orderBy = append(orderBy, "r.position")
	}
	orderBy = append(orderBy, "r."+rootColumn)
	q := `SELECT p.id, p.name, r.` + rootColumn + ` AS path FROM projects p LEFT JOIN project_roots r ON r.project_id = p.id ` +
		`ORDER BY ` + strings.Join(orderBy, ", ")
	out, err = Query(ctx, sqlite, db, q)
	if err != nil {
		return nil, nil, false, fmt.Errorf("read Codex projects: %w", err)
	}
	var rows []struct {
		ID   string  `json:"id"`
		Name string  `json:"name"`
		Path *string `json:"path"`
	}
	if len(bytes.TrimSpace(out)) != 0 {
		if err := json.Unmarshal(out, &rows); err != nil {
			return nil, nil, false, fmt.Errorf("decode Codex projects: %w", err)
		}
	}
	projects := map[string]CodexAppProject{}
	var order []string
	for _, row := range rows {
		if row.ID == "" {
			continue
		}
		p, known := projects[row.ID]
		if !known {
			p.Name = row.Name
			order = append(order, row.ID)
		}
		if row.Path != nil && *row.Path != "" && !slices.Contains(p.RootPaths, *row.Path) {
			p.RootPaths = append(p.RootPaths, *row.Path)
		}
		projects[row.ID] = p
	}
	return projects, order, true, nil
}

// ReadNativeProjectThreads reads the native thread -> project assignment table.
func ReadNativeProjectThreads(ctx context.Context, db string, resolve Program) (map[string]string, error) {
	sqlite, err := resolve()
	if err != nil {
		return nil, err
	}
	out, err := Query(ctx, sqlite, db, `SELECT name FROM pragma_table_info('threads') WHERE name = 'project_id'`)
	if err != nil {
		return nil, fmt.Errorf("read Codex project assignment schema: %w", err)
	}
	var columns []struct {
		Name string `json:"name"`
	}
	if len(bytes.TrimSpace(out)) != 0 {
		if err := json.Unmarshal(out, &columns); err != nil {
			return nil, fmt.Errorf("decode Codex project assignment schema: %w", err)
		}
	}
	if len(columns) == 0 {
		return nil, nil
	}
	q := `SELECT id, COALESCE(project_id, '') AS project_id FROM threads WHERE archived = 0 ORDER BY id`
	out, err = Query(ctx, sqlite, db, q)
	if err != nil {
		return nil, fmt.Errorf("read Codex project assignments: %w", err)
	}
	var rows []struct {
		ID        string `json:"id"`
		ProjectID string `json:"project_id"`
	}
	if len(bytes.TrimSpace(out)) != 0 {
		if err := json.Unmarshal(out, &rows); err != nil {
			return nil, fmt.Errorf("decode Codex project assignments: %w", err)
		}
	}
	assigned := map[string]string{}
	for _, row := range rows {
		if row.ID != "" {
			assigned[row.ID] = row.ProjectID
		}
	}
	return assigned, nil
}

// Query runs one read-only sqlite3 JSON query against db and returns its JSON output.
func Query(ctx context.Context, sqlite, db, query string) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, sqlite, "-readonly", "-bail", "-json", "-cmd", ".timeout 2000", sqlitecli.Target(db), query)
	sqlitecli.HideWindow(cmd)
	return cmd.Output()
}
