// serverguard.go enforces inbound HTTP server Slowloris timeouts and bounded
// json.NewDecoder reads of HTTP bodies across top-level extensions/ using Go's
// AST parser and a shrink-only baseline ratchet. It is independent of
// httpguard.go, bodyguard.go, and ctxguard.go.
package httpguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Finding kinds reported by the inbound HTTP server and JSON decoder guard.
const (
	KindBareListenAndServe       FindingKind = "http_bare_listen_and_serve"
	KindMissingReadHeaderTimeout FindingKind = "http_server_missing_read_header_timeout"
	KindUnboundedJSONDecoder     FindingKind = "unbounded_http_body_json_decoder"
)

// ServerBaselineFilename is the shrink-only baseline for inbound HTTP server
// and JSON body decoder findings.
const ServerBaselineFilename = "inbound_http_baseline.json"

const serverBaselineDescription = "Shrink-only baseline of Slowloris-prone HTTP servers (bare http.ListenAndServe/ListenAndServeTLS or http.Server without a positive ReadHeaderTimeout) and unbounded json.NewDecoder calls on HTTP request/response bodies in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Use http.Server{ReadHeaderTimeout: ...} and wrap HTTP bodies with http.MaxBytesReader or io.LimitReader before json.NewDecoder."

type serverBodyFieldState int

const (
	serverBodyFieldUnbounded serverBodyFieldState = iota
	serverBodyFieldBounded
	serverBodyFieldReplaced
)

type serverBodyOriginKind int

const (
	serverBodyOriginOther serverBodyOriginKind = iota
	serverBodyOriginBody
	serverBodyOriginBounded
)

type serverBodyOrigin struct {
	kind    serverBodyOriginKind
	bodyKey string
}

type serverFlow struct {
	fset    *token.FileSet
	relPath string

	httpAliases  map[string]bool
	jsonAliases  map[string]bool
	ioAliases    map[string]bool
	extAliases   map[string]bool
	bufioAliases map[string]bool
	timeAliases  map[string]bool

	dotHTTP  bool
	dotJSON  bool
	dotIO    bool
	dotExt   bool
	dotBufio bool
	dotTime  bool

	findings   []Finding
	scopes     []map[string]serverBodyOrigin
	fieldState map[string]serverBodyFieldState
}

// ScanServerFile parses a single Go source buffer and returns every Slowloris
// HTTP server and unbounded HTTP body json.NewDecoder finding. Files that
// import "testing" are test-only helper packages (such as volctest) and are
// skipped.
func ScanServerFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanServerAST(fset, relPath, file), nil
}

// ScanServerExtensionsDir walks extensions/ under repoRoot and returns findings
// for all non-test Go files, mirroring ScanExtensionsDir's traversal rules
// while excluding pure test-helper packages that import "testing".
func ScanServerExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var findings []Finding
	checked := 0
	err := filepath.WalkDir(extRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		checked++
		fileFindings, err := ScanServerFile(rel, src)
		if err != nil {
			return err
		}
		findings = append(findings, fileFindings...)
		return nil
	})
	if err != nil {
		return nil, checked, err
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].Kind < findings[j].Kind
	})
	return findings, checked, nil
}

// EvaluateServerBaseline compares scanned findings against the baseline. Every
// over-baseline file is a blocking problem; a file that improved below its
// baseline is also blocking until the baseline is tightened so the allowance
// cannot silently become slack.
func EvaluateServerBaseline(findings []Finding, baseline map[string]int) []string {
	actual := CountByFile(findings)
	byFile := make(map[string][]Finding)
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}

	seen := make(map[string]bool, len(actual)+len(baseline))
	var files []string
	for f := range actual {
		seen[f] = true
		files = append(files, f)
	}
	for f := range baseline {
		if !seen[f] {
			files = append(files, f)
		}
	}
	slices.Sort(files)

	var problems []string
	for _, file := range files {
		got := actual[file]
		limit := baseline[file]
		switch {
		case got > limit:
			var details []string
			for _, f := range byFile[file] {
				details = append(details, f.String())
			}
			problems = append(problems, fmt.Sprintf(
				"%s: found %d inbound HTTP server/JSON body finding(s), baseline allows %d (%s); set a positive ReadHeaderTimeout on http.Server instead of http.ListenAndServe/ListenAndServeTLS, and wrap HTTP bodies with http.MaxBytesReader or io.LimitReader before json.NewDecoder",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_SERVERGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, ServerBaselineFilename,
			))
		}
	}
	return problems
}

func scanServerAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	if importsTesting(file) {
		return nil
	}

	flow := &serverFlow{
		fset:         fset,
		relPath:      relPath,
		httpAliases:  map[string]bool{},
		jsonAliases:  map[string]bool{},
		ioAliases:    map[string]bool{},
		extAliases:   map[string]bool{},
		bufioAliases: map[string]bool{},
		timeAliases:  map[string]bool{},
	}
	flow.collectImports(file)

	hasHTTP := len(flow.httpAliases) > 0 || flow.dotHTTP
	hasJSON := len(flow.jsonAliases) > 0 || flow.dotJSON
	if !hasHTTP && !hasJSON {
		return nil
	}

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				child := flow.newChildFlow()
				child.walk(d.Body)
				flow.findings = append(flow.findings, child.findings...)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				child := flow.newChildFlow()
				for _, value := range vs.Values {
					child.walk(value)
				}
				flow.findings = append(flow.findings, child.findings...)
			}
		}
	}
	return flow.findings
}

func importsTesting(file *ast.File) bool {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if importPath == "testing" {
			return true
		}
	}
	return false
}

func (f *serverFlow) newChildFlow() *serverFlow {
	return &serverFlow{
		fset:         f.fset,
		relPath:      f.relPath,
		httpAliases:  f.httpAliases,
		jsonAliases:  f.jsonAliases,
		ioAliases:    f.ioAliases,
		extAliases:   f.extAliases,
		bufioAliases: f.bufioAliases,
		timeAliases:  f.timeAliases,
		dotHTTP:      f.dotHTTP,
		dotJSON:      f.dotJSON,
		dotIO:        f.dotIO,
		dotExt:       f.dotExt,
		dotBufio:     f.dotBufio,
		dotTime:      f.dotTime,
		scopes:       []map[string]serverBodyOrigin{{}},
		fieldState:   map[string]serverBodyFieldState{},
	}
}

func (f *serverFlow) collectImports(file *ast.File) {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		switch importPath {
		case "net/http":
			f.addAlias(alias, "http", &f.dotHTTP, f.httpAliases)
		case "encoding/json":
			f.addAlias(alias, "json", &f.dotJSON, f.jsonAliases)
		case "io":
			f.addAlias(alias, "io", &f.dotIO, f.ioAliases)
		case "github.com/nwverse/persona/sdk/go/ext":
			f.addAlias(alias, "ext", &f.dotExt, f.extAliases)
		case "bufio":
			f.addAlias(alias, "bufio", &f.dotBufio, f.bufioAliases)
		case "time":
			f.addAlias(alias, "time", &f.dotTime, f.timeAliases)
		}
	}
}

func (f *serverFlow) addAlias(explicit, def string, dot *bool, aliases map[string]bool) {
	switch explicit {
	case ".":
		*dot = true
	case "_":
	case "":
		aliases[def] = true
	default:
		aliases[explicit] = true
	}
}

func (f *serverFlow) pushScope() {
	f.scopes = append(f.scopes, map[string]serverBodyOrigin{})
}

func (f *serverFlow) popScope() {
	f.scopes = f.scopes[:len(f.scopes)-1]
}

func (f *serverFlow) lookup(name string) (serverBodyOrigin, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if origin, ok := f.scopes[i][name]; ok {
			return origin, true
		}
	}
	return serverBodyOrigin{}, false
}

func (f *serverFlow) define(name string, origin serverBodyOrigin) {
	f.scopes[len(f.scopes)-1][name] = origin
}

func (f *serverFlow) assign(name string, origin serverBodyOrigin) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if _, ok := f.scopes[i][name]; ok {
			f.scopes[i][name] = origin
			return
		}
	}
	f.scopes[len(f.scopes)-1][name] = origin
}

func (f *serverFlow) cloneFieldState() map[string]serverBodyFieldState {
	out := make(map[string]serverBodyFieldState, len(f.fieldState))
	for k, v := range f.fieldState {
		out[k] = v
	}
	return out
}

func (f *serverFlow) cloneScopes() []map[string]serverBodyOrigin {
	out := make([]map[string]serverBodyOrigin, len(f.scopes))
	for i, s := range f.scopes {
		cp := make(map[string]serverBodyOrigin, len(s))
		for k, v := range s {
			cp[k] = v
		}
		out[i] = cp
	}
	return out
}

func mergeFieldState(a, b map[string]serverBodyFieldState) map[string]serverBodyFieldState {
	out := make(map[string]serverBodyFieldState)
	for k, va := range a {
		vb := b[k]
		if va == serverBodyFieldUnbounded || vb == serverBodyFieldUnbounded {
			continue
		}
		if va == vb {
			out[k] = va
		} else {
			out[k] = serverBodyFieldBounded
		}
	}
	return out
}

// walk traverses a node in source order, preserving block scopes and
// control-flow-sensitive field bounds so conditional assignments inside an if
// or loop cannot mask an unbounded body on the fall-through path.
func (f *serverFlow) walk(n ast.Node) {
	if n == nil {
		return
	}
	ast.Inspect(n, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.BlockStmt:
			f.pushScope()
			for _, stmt := range x.List {
				f.walk(stmt)
			}
			f.popScope()
			return false
		case *ast.IfStmt:
			f.handleIf(x)
			return false
		case *ast.ForStmt:
			f.handleIsolatedBranch(func() {
				f.pushScope()
				if x.Init != nil {
					f.walk(x.Init)
				}
				if x.Cond != nil {
					f.walk(x.Cond)
				}
				if x.Post != nil {
					f.walk(x.Post)
				}
				f.walk(x.Body)
				f.popScope()
			})
			return false
		case *ast.RangeStmt:
			f.handleIsolatedBranch(func() {
				f.pushScope()
				f.walk(x.X)
				f.walk(x.Body)
				f.popScope()
			})
			return false
		case *ast.SwitchStmt:
			f.handleIsolatedBranch(func() {
				f.pushScope()
				if x.Init != nil {
					f.walk(x.Init)
				}
				if x.Tag != nil {
					f.walk(x.Tag)
				}
				f.walk(x.Body)
				f.popScope()
			})
			return false
		case *ast.TypeSwitchStmt:
			f.handleIsolatedBranch(func() {
				f.pushScope()
				if x.Init != nil {
					f.walk(x.Init)
				}
				if x.Assign != nil {
					f.walk(x.Assign)
				}
				f.walk(x.Body)
				f.popScope()
			})
			return false
		case *ast.SelectStmt:
			f.handleIsolatedBranch(func() {
				f.walk(x.Body)
			})
			return false
		case *ast.AssignStmt:
			f.handleAssign(x)
			return false
		case *ast.ValueSpec:
			f.handleValueSpec(x)
			return false
		case *ast.CompositeLit:
			f.checkServerCompositeLit(x)
		case *ast.CallExpr:
			f.checkCallExpr(x)
		case *ast.FuncLit:
			child := f.newChildFlow()
			child.walk(x.Body)
			f.findings = append(f.findings, child.findings...)
			return false
		}
		return true
	})
}

func mergeScopes(a, b []map[string]serverBodyOrigin) []map[string]serverBodyOrigin {
	n := min(len(a), len(b))
	out := make([]map[string]serverBodyOrigin, n)
	for i := range n {
		merged := make(map[string]serverBodyOrigin, len(a[i]))
		for k, va := range a[i] {
			vb, ok := b[i][k]
			if !ok {
				merged[k] = va
				continue
			}
			switch {
			case va.kind == serverBodyOriginBody:
				merged[k] = va
			case vb.kind == serverBodyOriginBody:
				merged[k] = vb
			case va.kind == serverBodyOriginBounded && vb.kind == serverBodyOriginBounded:
				merged[k] = va
			default:
				merged[k] = serverBodyOrigin{kind: serverBodyOriginOther}
			}
		}
		for k, vb := range b[i] {
			if _, seen := merged[k]; !seen && vb.kind == serverBodyOriginBody {
				merged[k] = vb
			}
		}
		out[i] = merged
	}
	return out
}

func (f *serverFlow) handleIf(stmt *ast.IfStmt) {
	f.pushScope()
	defer f.popScope()

	if stmt.Init != nil {
		f.walk(stmt.Init)
	}
	if stmt.Cond != nil {
		f.walk(stmt.Cond)
	}

	preFields := f.cloneFieldState()
	preScopes := f.cloneScopes()

	// Walk then-branch starting from pre-if state.
	f.walk(stmt.Body)
	thenFields := f.fieldState
	thenScopes := f.scopes

	// Walk else-branch starting from pre-if state.
	f.fieldState = preFields
	f.scopes = preScopes
	var elseFields map[string]serverBodyFieldState
	var elseScopes []map[string]serverBodyOrigin
	if stmt.Else != nil {
		f.fieldState = f.cloneFieldState()
		f.scopes = f.cloneScopes()
		f.walk(stmt.Else)
		elseFields = f.fieldState
		elseScopes = f.scopes
	} else {
		elseFields = preFields
		elseScopes = preScopes
	}

	f.fieldState = mergeFieldState(thenFields, elseFields)
	f.scopes = mergeScopes(thenScopes, elseScopes)
}

func (f *serverFlow) handleIsolatedBranch(fn func()) {
	savedFields := f.cloneFieldState()
	savedScopes := f.cloneScopes()
	fn()
	f.fieldState = savedFields
	f.scopes = savedScopes
}

func (f *serverFlow) handleValueSpec(spec *ast.ValueSpec) {
	for _, value := range spec.Values {
		f.walk(value)
	}
	for i, name := range spec.Names {
		if name.Name == "_" {
			continue
		}
		var rhs ast.Expr
		if i < len(spec.Values) {
			rhs = spec.Values[i]
		}
		f.define(name.Name, f.originOf(rhs))
	}
}

func (f *serverFlow) handleAssign(stmt *ast.AssignStmt) {
	for _, rhs := range stmt.Rhs {
		f.walk(rhs)
	}
	for _, lhs := range stmt.Lhs {
		f.walk(lhs)
	}

	for i, lhs := range stmt.Lhs {
		var rhs ast.Expr
		if i < len(stmt.Rhs) {
			rhs = stmt.Rhs[i]
		}
		switch left := lhs.(type) {
		case *ast.Ident:
			if left.Name == "_" {
				continue
			}
			origin := f.originOf(rhs)
			if stmt.Tok == token.DEFINE {
				f.define(left.Name, origin)
			} else {
				f.assign(left.Name, origin)
			}
		case *ast.SelectorExpr:
			if left.Sel.Name == "Body" {
				f.setBodyField(left, rhs)
			}
		}
	}
}

func (f *serverFlow) setBodyField(sel *ast.SelectorExpr, rhs ast.Expr) {
	key := serverSelectorKey(sel)
	unwrapped := f.unwrapTransparentReader(rhs)
	switch {
	case unwrapped == nil:
		f.fieldState[key] = serverBodyFieldReplaced
	case f.isBoundedWrapper(unwrapped):
		f.fieldState[key] = serverBodyFieldBounded
	case isServerBodySelector(unwrapped):
		if s, ok := unwrapped.(*ast.SelectorExpr); ok {
			state := f.fieldState[serverSelectorKey(s)]
			if state == serverBodyFieldBounded || state == serverBodyFieldReplaced {
				f.fieldState[key] = state
				return
			}
		}
		f.fieldState[key] = serverBodyFieldUnbounded
	default:
		if ident, ok := unwrapped.(*ast.Ident); ok {
			if origin, found := f.lookup(ident.Name); found {
				switch origin.kind {
				case serverBodyOriginBody:
					f.fieldState[key] = serverBodyFieldUnbounded
					return
				case serverBodyOriginBounded:
					f.fieldState[key] = serverBodyFieldBounded
					return
				}
			}
		}
		f.fieldState[key] = serverBodyFieldReplaced
	}
}

func (f *serverFlow) originOf(expr ast.Expr) serverBodyOrigin {
	unwrapped := f.unwrapTransparentReader(expr)
	if unwrapped == nil {
		return serverBodyOrigin{kind: serverBodyOriginOther}
	}
	if f.isBoundedWrapper(unwrapped) {
		return serverBodyOrigin{kind: serverBodyOriginBounded}
	}
	if sel, ok := unwrapped.(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
		key := serverSelectorKey(sel)
		switch f.fieldState[key] {
		case serverBodyFieldBounded:
			return serverBodyOrigin{kind: serverBodyOriginBounded}
		case serverBodyFieldReplaced:
			return serverBodyOrigin{kind: serverBodyOriginOther}
		default:
			return serverBodyOrigin{kind: serverBodyOriginBody, bodyKey: key}
		}
	}
	if ident, ok := unwrapped.(*ast.Ident); ok {
		if origin, found := f.lookup(ident.Name); found {
			return origin
		}
	}
	return serverBodyOrigin{kind: serverBodyOriginOther}
}

func (f *serverFlow) checkCallExpr(call *ast.CallExpr) {
	f.checkBareListenAndServe(call)
	f.checkNewHTTPServer(call)
	f.checkJSONNewDecoder(call)
}

func (f *serverFlow) checkBareListenAndServe(call *ast.CallExpr) {
	line := f.fset.Position(call.Pos()).Line
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if f.isPkgSelector(fun, f.httpAliases, "ListenAndServe") ||
			f.isPkgSelector(fun, f.httpAliases, "ListenAndServeTLS") {
			f.addFinding(line, KindBareListenAndServe,
				"http."+fun.Sel.Name+" creates a server with no ReadHeaderTimeout; construct &http.Server{ReadHeaderTimeout: ...}")
		}
	case *ast.Ident:
		if f.dotHTTP && fun.Obj == nil && (fun.Name == "ListenAndServe" || fun.Name == "ListenAndServeTLS") {
			f.addFinding(line, KindBareListenAndServe,
				"http."+fun.Name+" creates a server with no ReadHeaderTimeout; construct &http.Server{ReadHeaderTimeout: ...}")
		}
	}
}

func (f *serverFlow) checkNewHTTPServer(call *ast.CallExpr) {
	ident, ok := call.Fun.(*ast.Ident)
	if !ok || ident.Obj != nil || ident.Name != "new" || len(call.Args) != 1 {
		return
	}
	if f.isHTTPServerType(call.Args[0]) {
		line := f.fset.Position(call.Pos()).Line
		f.addFinding(line, KindMissingReadHeaderTimeout,
			"new(http.Server) has zero ReadHeaderTimeout (Slowloris risk); set a positive ReadHeaderTimeout")
	}
}

func (f *serverFlow) checkServerCompositeLit(lit *ast.CompositeLit) {
	if !f.isHTTPServerType(lit.Type) {
		return
	}
	if f.hasPositiveReadHeaderTimeout(lit) {
		return
	}
	line := f.fset.Position(lit.Pos()).Line
	f.addFinding(line, KindMissingReadHeaderTimeout,
		"http.Server literal omits a positive ReadHeaderTimeout (Slowloris risk)")
}

func (f *serverFlow) hasPositiveReadHeaderTimeout(lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Name != "ReadHeaderTimeout" {
			continue
		}
		return !f.isKnownNonPositiveDuration(kv.Value)
	}
	return false
}

func (f *serverFlow) isKnownNonPositiveDuration(expr ast.Expr) bool {
	expr = stripParens(expr)
	switch e := expr.(type) {
	case *ast.BasicLit:
		switch e.Kind {
		case token.INT:
			v, err := strconv.ParseInt(e.Value, 0, 64)
			return err == nil && v <= 0
		case token.FLOAT:
			v, err := strconv.ParseFloat(e.Value, 64)
			return err == nil && v <= 0
		}
	case *ast.UnaryExpr:
		switch e.Op {
		case token.SUB:
			// Negative duration literal such as -1 or -time.Second.
			return true
		case token.ADD:
			return f.isKnownNonPositiveDuration(e.X)
		}
	case *ast.BinaryExpr:
		if e.Op == token.MUL {
			return f.isKnownNonPositiveDuration(e.X) || f.isKnownNonPositiveDuration(e.Y)
		}
	case *ast.CallExpr:
		if len(e.Args) == 1 && f.isTimeDurationType(e.Fun) {
			return f.isKnownNonPositiveDuration(e.Args[0])
		}
	}
	return false
}

func (f *serverFlow) isTimeDurationType(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return f.isPkgSelector(t, f.timeAliases, "Duration")
	case *ast.Ident:
		return f.dotTime && t.Obj == nil && t.Name == "Duration"
	}
	return false
}

func (f *serverFlow) isHTTPServerType(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return f.isPkgSelector(t, f.httpAliases, "Server")
	case *ast.Ident:
		return f.dotHTTP && t.Obj == nil && t.Name == "Server"
	}
	return false
}

func (f *serverFlow) checkJSONNewDecoder(call *ast.CallExpr) {
	if !f.isJSONNewDecoder(call.Fun) || len(call.Args) != 1 {
		return
	}
	line := f.fset.Position(call.Pos()).Line
	arg := f.unwrapTransparentReader(call.Args[0])
	if arg == nil || f.isBoundedWrapper(arg) {
		return
	}

	if sel, ok := arg.(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
		key := serverSelectorKey(sel)
		switch f.fieldState[key] {
		case serverBodyFieldBounded, serverBodyFieldReplaced:
			return
		}
		f.addFinding(line, KindUnboundedJSONDecoder,
			"json.NewDecoder on "+key+" without http.MaxBytesReader or io.LimitReader")
		return
	}

	if ident, ok := arg.(*ast.Ident); ok {
		origin, found := f.lookup(ident.Name)
		if !found || origin.kind != serverBodyOriginBody {
			return
		}
		f.addFinding(line, KindUnboundedJSONDecoder,
			"json.NewDecoder on alias "+ident.Name+" of "+origin.bodyKey+" without http.MaxBytesReader or io.LimitReader")
	}
}

func (f *serverFlow) isJSONNewDecoder(fun ast.Expr) bool {
	switch fn := fun.(type) {
	case *ast.SelectorExpr:
		return f.isPkgSelector(fn, f.jsonAliases, "NewDecoder")
	case *ast.Ident:
		return f.dotJSON && fn.Obj == nil && fn.Name == "NewDecoder"
	}
	return false
}

func (f *serverFlow) isBoundedWrapper(expr ast.Expr) bool {
	call, ok := stripParens(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.isPkgSelector(fun, f.ioAliases, "LimitReader") ||
			f.isPkgSelector(fun, f.httpAliases, "MaxBytesReader") ||
			f.isPkgSelector(fun, f.extAliases, "ReadBounded")
	case *ast.Ident:
		if fun.Obj != nil {
			return false
		}
		return (f.dotIO && fun.Name == "LimitReader") ||
			(f.dotHTTP && fun.Name == "MaxBytesReader") ||
			(f.dotExt && fun.Name == "ReadBounded")
	}
	return false
}

// unwrapTransparentReader peels wrappers that do not enforce a byte limit
// (parentheses, io.NopCloser, bufio.NewReader, bufio.NewReaderSize).
func (f *serverFlow) unwrapTransparentReader(expr ast.Expr) ast.Expr {
	for expr != nil {
		expr = stripParens(expr)
		call, ok := expr.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return expr
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			if f.isPkgSelector(fun, f.ioAliases, "NopCloser") ||
				f.isPkgSelector(fun, f.bufioAliases, "NewReader") ||
				f.isPkgSelector(fun, f.bufioAliases, "NewReaderSize") {
				expr = call.Args[0]
				continue
			}
		case *ast.Ident:
			if fun.Obj == nil && ((f.dotIO && fun.Name == "NopCloser") ||
				(f.dotBufio && (fun.Name == "NewReader" || fun.Name == "NewReaderSize"))) {
				expr = call.Args[0]
				continue
			}
		}
		return expr
	}
	return nil
}

func (f *serverFlow) isPkgSelector(sel *ast.SelectorExpr, aliases map[string]bool, name string) bool {
	ident, ok := sel.X.(*ast.Ident)
	return ok && ident.Obj == nil && aliases[ident.Name] && sel.Sel.Name == name
}

func (f *serverFlow) addFinding(line int, kind FindingKind, detail string) {
	f.findings = append(f.findings, Finding{
		File:   f.relPath,
		Line:   line,
		Kind:   kind,
		Detail: detail,
	})
}

func stripParens(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func isServerBodySelector(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Body"
}

func serverSelectorKey(sel *ast.SelectorExpr) string {
	return serverExprKey(sel.X) + ".Body"
}

func serverExprKey(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return serverExprKey(e.X) + "." + e.Sel.Name
	case *ast.ParenExpr:
		return serverExprKey(e.X)
	default:
		return "body"
	}
}
