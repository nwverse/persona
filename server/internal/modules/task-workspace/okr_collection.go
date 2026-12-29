package taskworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// One direction-owned binding record per direction. Timing, enablement,
// manifest and script grants are authoritative in the scheduler and never
// copied as a second mutable copy here. Direction-owned records leave Tenure
// empty; legacy tenure-scoped records carry a non-empty Tenure and are retired
// during reconciliation without migrating approval.
// Every field stays comparable: the ledger batch compares two admissions with
// != and the binding itself is compared in bindCollection.
type collectionBinding struct {
	Direction  string                `json:"direction_id"`
	Tenure     string                `json:"tenure_id,omitempty"`
	Task       string                `json:"task_id"`
	Generation uint64                `json:"generation"`
	Proof      collectionSourceProof `json:"proof,omitempty"`
}

// directionCollectionKey is the single canonical owned-schedule key per
// direction, guaranteeing at most one enabled collection task per direction.
func directionCollectionKey(direction string) string {
	return "b/" + okrIDHash(direction)
}

// legacyTenureCollectionKey matches pre-PR-2 tenure-scoped binding keys so
// reconciliation can retire them cleanly without migrating approval.
func legacyTenureCollectionKey(direction, tenure string) string {
	return "b/" + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func (s *okrStore) checkCollectionOwner(ctx context.Context, b collectionBinding, enabled bool) (modapi.OwnedSchedule, error) {
	if s.directions == nil || s.schedules == nil || b.Direction == "" || b.Tenure != "" || b.Task == "" || b.Generation == 0 {
		return modapi.OwnedSchedule{}, errOKRForbidden
	}
	dir, err := s.directions.Direction(ctx, modapi.WorkspaceDirectionID(b.Direction))
	if err != nil {
		return modapi.OwnedSchedule{}, err
	}
	// Direction-owned collection stays valid across lead rotation while the
	// direction itself remains active with a live lead seat.
	if string(dir.ID) != b.Direction || !dir.EndedAt.IsZero() || dir.TenureID == "" {
		return modapi.OwnedSchedule{}, errOKRForbidden
	}
	key := directionCollectionKey(b.Direction)
	current, err := s.schedules.Inspect(ctx, key)
	if err != nil {
		return modapi.OwnedSchedule{}, err
	}
	if current.OwnerKey != key || string(current.TaskID) != b.Task || current.Generation != b.Generation || current.Activation == 0 || current.Enabled != enabled || !current.Approved {
		return modapi.OwnedSchedule{}, errOKRForbidden
	}
	return current, nil
}

// Stage a prepared, disabled task. A racing creator may only reuse the same
// reference. Neither caller may delete the winner's task on conflict.
func (s *okrStore) bindCollection(ctx context.Context, b collectionBinding) error {
	if err := s.ready(); err != nil {
		return err
	}
	if _, err := s.checkCollectionOwner(ctx, b, false); err != nil {
		return err
	}
	key := directionCollectionKey(b.Direction)
	op, err := okrPut(okrStateCollection, key, 0, []byte(key), b)
	if err != nil {
		return err
	}
	err = s.commit(ctx, []modapi.RecordOperation{op})
	if !errors.Is(err, errOKRConflict) {
		return err
	}
	record, err := s.get(ctx, okrStateCollection, key)
	if err != nil {
		return err
	}
	if record == nil {
		return errOKRConflict
	}
	existing, err := okrDecode[collectionBinding](record)
	if err != nil {
		return err
	}
	if existing != b {
		return errOKRConflict
	}
	return nil
}

type collectionAdmission struct {
	binding                                       collectionBinding
	scopeTenure                                   string
	cycle                                         string
	activation                                    uint64
	collector                                     modapi.CollectorGrant
	bindingRev, pointerRev, controlsRev, cycleRev modapi.RecordRevision
}

type collectionCycleView struct {
	scopeTenure string
	cycle       string
	bindingRev  modapi.RecordRevision
	pointerRev  modapi.RecordRevision
	controlsRev modapi.RecordRevision
	cycleRev    modapi.RecordRevision
	snapshot    okrwire.CycleSnapshot
}

// activeCollectionCycle validates the explicit collection grant and the exact
// active cycle for a resolved direction scope without touching the scheduler
// task. Reconciliation uses it to decide whether to arm; admission additionally
// requires the live reverse binding and enabled task.
func (s *okrStore) activeCollectionCycle(ctx context.Context, direction, scopeTenure string) (collectionCycleView, error) {
	var view collectionCycleView
	controls, controlRev, err := s.controls(ctx, direction, scopeTenure)
	if err != nil {
		return view, err
	}
	if !controls.CollectionAuthorized {
		return view, errOKRForbidden
	}
	active, err := s.get(ctx, okrStateCollection, okrActiveKey(direction, scopeTenure))
	if err != nil {
		return view, err
	}
	if active == nil {
		return view, errOKRForbidden
	}
	ptr, err := okrDecode[okrActivePointer](active)
	if err != nil {
		return view, err
	}
	if string(ptr.DirectionID) != direction || string(ptr.TenureID) != scopeTenure || ptr.CycleID == "" {
		return view, errOKRForbidden
	}
	snapshot, cycleRecord, err := s.cycle(ctx, direction, scopeTenure, string(ptr.CycleID))
	if err != nil {
		return view, err
	}
	c := snapshot.Cycle
	if c.ID != ptr.CycleID || c.DirectionID != ptr.DirectionID || c.TenureID != ptr.TenureID || c.Status != okrwire.CycleStatusActive {
		return view, errOKRForbidden
	}
	view.scopeTenure = scopeTenure
	view.cycle = string(c.ID)
	view.pointerRev = revisionOf(active)
	view.controlsRev = controlRev
	view.cycleRev = revisionOf(cycleRecord)
	view.snapshot = snapshot
	return view, nil
}

// admitCollection validates the direction-owned binding, live scheduler task
// and active cycle in the direction's resolved scope.
func (s *okrStore) admitCollection(ctx context.Context, direction, scopeTenure string) (collectionAdmission, error) {
	ticket, _, err := s.admitCollectionWithCycle(ctx, direction, scopeTenure)
	return ticket, err
}

// admitCollectionWithCycle additionally returns the live cycle snapshot used
// by the source-proof check. The snapshot contains slices and must never be
// compared wholesale or placed in collectionAdmission, which the ledger batch
// compares with !=.
func (s *okrStore) admitCollectionWithCycle(ctx context.Context, direction, scopeTenure string) (collectionAdmission, collectionCycleView, error) {
	var denied collectionAdmission
	var view collectionCycleView
	if direction == "" {
		return denied, view, errOKRForbidden
	}
	if scopeTenure == "" {
		resolved, err := s.resolveTenure(ctx, direction, "")
		if err != nil {
			return denied, view, err
		}
		scopeTenure = resolved
	}
	record, err := s.get(ctx, okrStateCollection, directionCollectionKey(direction))
	if err != nil {
		return denied, view, err
	}
	if record == nil {
		return denied, view, errOKRForbidden
	}
	b, err := okrDecode[collectionBinding](record)
	if err != nil {
		return denied, view, err
	}
	if b.Direction != direction || b.Tenure != "" {
		return denied, view, errOKRForbidden
	}
	view, err = s.activeCollectionCycle(ctx, direction, scopeTenure)
	if err != nil {
		return denied, view, err
	}
	live, err := s.checkCollectionOwner(ctx, b, true)
	if err != nil {
		return denied, view, err
	}
	ticket := collectionAdmission{
		binding:     b,
		scopeTenure: scopeTenure,
		cycle:       view.cycle,
		activation:  live.Activation,
		collector:   live.Collector,
		bindingRev:  revisionOf(record),
		pointerRev:  view.pointerRev,
		controlsRev: view.controlsRev,
		cycleRev:    view.cycleRev,
	}
	return ticket, view, nil
}

// verifyCollectionProof fails closed unless the scheduler holds an owner-approved
// manifest matching the live cycle's measurement definition and the binding
// proof pins the exact script, manifest and population manifest. Any change to
// script, read scope, columns, reductions, cadence or cycle series blocks
// execution until the owner approves the new version.
func (s *okrStore) verifyCollectionProof(ticket collectionAdmission, view collectionCycleView) error {
	if !ticket.collector.Approved || ticket.collector.Manifest == "" {
		return errOKRForbidden
	}
	if _, err := okr.ParseMeasurementManifest(ticket.collector.Manifest); err != nil {
		return errOKRForbidden
	}
	return ticket.binding.Proof.verify(view.snapshot, ticket.collector.Manifest)
}

// collectionSourceProofVersion versions the measurement-definition source proof.
// Version 2 binds the drafted measurement definition (script + canonical
// manifest) and rejects legacy version 1 proofs tied to the retired binary path.
const collectionSourceProofVersion = 2

// Source coverage vocabulary. The hub validates the typed report and the
// population manifest; it cannot observe which node files the approved script
// actually read, so node-side input completeness is never claimed.
const (
	collectionInputDeclaredOnly  = "declared_only"
	collectionCoverageComplete   = "complete"
	collectionCoveragePartial    = "partial"
	collectionCoverageUnverified = "unverified"
)

// collectionPopulationItem is one series in the population manifest: the
// authoritative metric definition the collector is allowed to measure in
// the authorized cycle.
type collectionPopulationItem struct {
	SeriesID          string `json:"series_id"`
	MetricID          string `json:"metric_id"`
	DefinitionVersion string `json:"definition_version"`
	Statistic         string `json:"statistic,omitempty"`
	MeasurementScope  string `json:"measurement_scope,omitempty"`
	EnvFingerprint    string `json:"env_fingerprint,omitempty"`
}

// collectionSourceProof is the reviewable source boundary persisted in the
// binding record at owner authorization. PopulationJSON is the canonical
// encoding of the population manifest; the digest covers that encoding.
type collectionSourceProof struct {
	Version            int                   `json:"version"`
	MeasurementVersion string                `json:"measurement_version,omitempty"`
	ContractDigest     string                `json:"contract_digest"`
	PopulationDigest   string                `json:"population_digest"`
	PopulationCount    int                   `json:"population_count"`
	PopulationJSON     string                `json:"population_json"`
	CycleID            string                `json:"cycle_id"`
	CycleRevision      modapi.RecordRevision `json:"cycle_revision"`
	ControlsRevision   modapi.RecordRevision `json:"controls_revision"`
	InputVerification  string                `json:"input_verification"`
	AuthorizedAt       time.Time             `json:"authorized_at"`
}

// populationManifest decodes the persisted manifest.
func (p collectionSourceProof) populationManifest() ([]collectionPopulationItem, error) {
	if p.PopulationJSON == "" {
		return nil, nil
	}
	var items []collectionPopulationItem
	if err := json.Unmarshal([]byte(p.PopulationJSON), &items); err != nil {
		return nil, err
	}
	return items, nil
}

// okrMeasurementContractDigest hashes the complete measurement definition:
// the script execution scope and the canonical rendered manifest (version,
// cadence, declared read scope, fact columns and reductions).
func okrMeasurementContractDigest(script okrwire.MeasurementScript, manifest string) string {
	return okrCanonicalDigest(struct {
		MachineID      string   `json:"machine_id,omitempty"`
		Interpreter    string   `json:"interpreter"`
		Source         string   `json:"source"`
		Args           []string `json:"args,omitempty"`
		Directory      string   `json:"directory"`
		TimeoutSeconds int      `json:"timeout_seconds"`
		Manifest       string   `json:"manifest"`
	}{
		MachineID:      string(script.MachineID),
		Interpreter:    script.Interpreter,
		Source:         script.Source,
		Args:           script.Args,
		Directory:      script.Directory,
		TimeoutSeconds: script.TimeoutSeconds,
		Manifest:       manifest,
	})
}

func okrSHA256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func okrCanonicalDigest(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		// All contract and manifest values are plain structs and strings.
		panic("okr: cannot digest collection source contract: " + err.Error())
	}
	return okrSHA256Hex(data)
}

// okrCollectionPopulation projects the cycle definitions into the ordered
// population manifest. The order is canonical so the digest is stable.
func okrCollectionPopulation(snapshot okrwire.CycleSnapshot) []collectionPopulationItem {
	metrics := make(map[string]okrwire.MetricSpec, len(snapshot.Metrics))
	for _, metric := range snapshot.Metrics {
		metrics[string(metric.ID)] = metric
	}
	items := make([]collectionPopulationItem, 0, len(snapshot.Series))
	for _, series := range snapshot.Series {
		metric := metrics[string(series.MetricID)]
		items = append(items, collectionPopulationItem{
			SeriesID:          string(series.ID),
			MetricID:          string(series.MetricID),
			DefinitionVersion: metric.DefinitionVersion,
			Statistic:         metric.Statistic,
			MeasurementScope:  metric.MeasurementScope,
			EnvFingerprint:    series.EnvFingerprint,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].SeriesID < items[j].SeriesID })
	return items
}

// verify checks that the binding proof matches the live cycle's measurement
// definition, the scheduler's owner-approved manifest, and the live population
// manifest. Any edit to the script, read scope, columns, reductions, cadence or
// series requires a fresh owner approval.
func (p *collectionSourceProof) verify(snapshot okrwire.CycleSnapshot, approvedManifest string) error {
	if p == nil || snapshot.Measurement == nil || approvedManifest == "" {
		return errOKRForbidden
	}
	currentManifest, err := okr.RenderMeasurementManifest(*snapshot.Measurement)
	if err != nil || currentManifest != approvedManifest {
		return errOKRForbidden
	}
	expectedDigest := okrMeasurementContractDigest(snapshot.Measurement.Script, currentManifest)
	if p.Version != collectionSourceProofVersion ||
		p.ContractDigest != expectedDigest ||
		p.MeasurementVersion != snapshot.Measurement.Version ||
		p.InputVerification != collectionInputDeclaredOnly {
		return errOKRForbidden
	}
	if p.CycleID != string(snapshot.Cycle.ID) {
		return errOKRForbidden
	}
	items := okrCollectionPopulation(snapshot)
	if len(items) == 0 {
		return errOKRForbidden
	}
	if okrCanonicalDigest(items) != p.PopulationDigest {
		return errOKRForbidden
	}
	return nil
}

// stampCollectionProof fixes the approved measurement definition digest and
// population manifest into the direction-owned binding record at owner
// authorization.
func (s *okrStore) stampCollectionProof(ctx context.Context, b collectionBinding, view collectionCycleView, manifest string) error {
	if view.snapshot.Measurement == nil {
		return okrInvalidf("active cycle %q has no measurement definition to authorize", view.cycle)
	}
	population := okrCollectionPopulation(view.snapshot)
	if len(population) == 0 {
		return okrInvalidf("active cycle %q has no series; nothing to authorize for collection", view.cycle)
	}
	populationData, err := okrEncode(population)
	if err != nil {
		return err
	}
	proof := collectionSourceProof{
		Version:            collectionSourceProofVersion,
		MeasurementVersion: view.snapshot.Measurement.Version,
		ContractDigest:     okrMeasurementContractDigest(view.snapshot.Measurement.Script, manifest),
		PopulationDigest:   okrSHA256Hex(populationData),
		PopulationCount:    len(population),
		PopulationJSON:     string(populationData),
		CycleID:            view.cycle,
		CycleRevision:      view.cycleRev,
		ControlsRevision:   view.controlsRev,
		InputVerification:  collectionInputDeclaredOnly,
		AuthorizedAt:       s.now().UTC(),
	}
	key := directionCollectionKey(b.Direction)
	for attempt := 0; attempt < 3; attempt++ {
		record, err := s.get(ctx, okrStateCollection, key)
		if err != nil {
			return err
		}
		if record == nil {
			return errOKRForbidden
		}
		current, err := okrDecode[collectionBinding](record)
		if err != nil {
			return err
		}
		if current.Task != b.Task || current.Generation != b.Generation ||
			current.Direction != b.Direction || current.Tenure != "" {
			return errOKRForbidden
		}
		current.Proof = proof
		// Preserve the binding's existing sort key under "b/" so reconciliation
		// scans continue to discover it.
		op, err := okrPut(okrStateCollection, key, revisionOf(record), record.SortKey, current)
		if err != nil {
			return err
		}
		if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
			if errors.Is(err, errOKRConflict) {
				continue
			}
			return err
		}
		return nil
	}
	return errOKRConflict
}

// collectionSourceEvidence is the immutable per-run source record. It joins
// the committed artifact receipt with the source evidence the producer
// reported and the population manifest the run was authorized against, so a
// reviewer can trace every measured series back to its input reference.
type collectionSourceEvidence struct {
	DirectionID       string    `json:"direction_id"`
	TenureID          string    `json:"tenure_id"`
	CycleID           string    `json:"cycle_id"`
	ArtifactID        string    `json:"artifact_id"`
	OccurrenceID      string    `json:"occurrence_id"`
	Kind              string    `json:"kind"`
	SourceRef         string    `json:"source_ref"`
	MeasuredAt        time.Time `json:"measured_at"`
	MainCommit        string    `json:"main_commit,omitempty"`
	BaseCommit        string    `json:"base_commit,omitempty"`
	FileScope         string    `json:"file_scope,omitempty"`
	EnvFingerprint    string    `json:"env_fingerprint,omitempty"`
	SampleCount       int       `json:"sample_count,omitempty"`
	DefinitionVersion string    `json:"definition_version,omitempty"`
	Series            []string  `json:"series"`
	ContractDigest    string    `json:"contract_digest"`
	PopulationDigest  string    `json:"population_digest"`
	InputVerification string    `json:"input_verification"`
	RecordedAt        time.Time `json:"recorded_at"`
}

func okrSourceEvidencePrefix(direction, tenure, cycle string) []byte {
	return []byte("se/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrSourceEvidenceKey(direction, tenure, cycle, artifactID string) string {
	return string(okrSourceEvidencePrefix(direction, tenure, cycle)) + okrIDHash(artifactID)
}

func okrSourceEvidenceSortKey(direction, tenure, cycle, artifactID string, measuredAt time.Time) []byte {
	return append(okrSourceEvidencePrefix(direction, tenure, cycle),
		[]byte(okrTimeKey(measuredAt)+"/"+okrIDHash(artifactID))...)
}

// newCollectionSourceEvidence builds the immutable per-run review record from
// the proof active for the admission. It is encoded into the artifact batch;
// a later proof change must never rewrite an already committed run.
func newCollectionSourceEvidence(
	ticket collectionAdmission,
	occurrenceID string,
	in okrwire.ArtifactIngestRequest,
	result okrwire.ArtifactIngestResult,
	recordedAt time.Time,
) collectionSourceEvidence {
	series := make([]string, 0, len(result.Results))
	for _, item := range result.Results {
		series = append(series, string(item.SeriesID))
	}
	sort.Strings(series)
	evidence := collectionSourceEvidence{
		DirectionID:       ticket.binding.Direction,
		TenureID:          ticket.scopeTenure,
		CycleID:           ticket.cycle,
		ArtifactID:        string(result.ArtifactID),
		OccurrenceID:      occurrenceID,
		Kind:              string(in.Kind),
		SourceRef:         in.SourceRef,
		MeasuredAt:        in.MeasuredAt.UTC(),
		MainCommit:        in.MainCommit,
		BaseCommit:        in.BaseCommit,
		DefinitionVersion: in.DefinitionVersion,
		Series:            series,
		ContractDigest:    ticket.binding.Proof.ContractDigest,
		PopulationDigest:  ticket.binding.Proof.PopulationDigest,
		InputVerification: collectionInputDeclaredOnly,
		RecordedAt:        recordedAt,
	}
	if in.CodeScale != nil {
		evidence.FileScope = in.CodeScale.FileScope
	}
	if in.Benchmark != nil {
		evidence.EnvFingerprint = in.Benchmark.EnvFingerprint
		evidence.SampleCount = in.Benchmark.SampleCount
	}
	return evidence
}

func collectionSourceEvidenceOperation(evidence collectionSourceEvidence) (modapi.RecordOperation, error) {
	return okrPut(
		okrStateCollection,
		okrSourceEvidenceKey(evidence.DirectionID, evidence.TenureID, evidence.CycleID, evidence.ArtifactID),
		0,
		okrSourceEvidenceSortKey(evidence.DirectionID, evidence.TenureID, evidence.CycleID, evidence.ArtifactID, evidence.MeasuredAt),
		evidence,
	)
}

func okrStateCheck(key string, revision modapi.RecordRevision) modapi.RecordOperation {
	return modapi.RecordOperation{Op: modapi.RecordOpCheck, Collection: modapi.RecordCollection(okrStateCollection), Key: okrKey(key), Expected: revision}
}

// Only the scheduler adapter supplies the occurrence and admission. A report
// cannot select its own destination, receipt identity or mainline order.
// ingestBoundArtifact commits an artifact without an admission record.
func (s *okrStore) ingestBoundArtifact(ctx context.Context, ticket collectionAdmission, occurrence string, in okrwire.ArtifactIngestRequest) (okrwire.ArtifactIngestResult, error) {
	return s.ingestBoundArtifactWithAdmission(ctx, ticket, occurrence, in, nil)
}

// ingestBoundArtifactWithAdmission additionally commits the module admission
// state (manual request or merge event) in the same atomic batch as the
// artifact receipt.
func (s *okrStore) ingestBoundArtifactWithAdmission(ctx context.Context, ticket collectionAdmission, occurrence string, in okrwire.ArtifactIngestRequest, admission *boundAdmissionCommit) (okrwire.ArtifactIngestResult, error) {
	if strings.TrimSpace(occurrence) == "" || len(occurrence) > 256 || in.DirectionID != "" || in.TenureID != "" || in.CycleID != "" || in.MainlineOrder != nil || in.IdempotencyKey != "" || in.ArtifactID != "" {
		return okrwire.ArtifactIngestResult{}, errOKRForbidden
	}
	b := ticket.binding
	if b.Direction == "" || b.Tenure != "" || ticket.scopeTenure == "" || ticket.cycle == "" || ticket.activation == 0 {
		return okrwire.ArtifactIngestResult{}, errOKRForbidden
	}
	// For bound approved-script structured reports, pin authoritative
	// script_measured provenance from the verified approval so collector
	// scripts do not hardcode internal approval IDs and cannot spoof provenance.
	if in.Kind == okrwire.ArtifactStructuredReport && in.Structured != nil {
		if in.Structured.Provenance.Kind == okrwire.FactProvenanceSelfReported {
			return okrwire.ArtifactIngestResult{}, errOKRForbidden
		}
		structured := *in.Structured
		approvalTag := ticket.binding.Proof.ContractDigest
		if len(approvalTag) > 16 {
			approvalTag = approvalTag[:16]
		}
		structured.Provenance = okrwire.FactProvenance{
			Kind:       okrwire.FactProvenanceScriptMeasured,
			ScriptID:   okrwire.FactScriptID(structured.SchemaVersion),
			ApprovalID: okrwire.FactApprovalID("approval-" + approvalTag),
		}
		in.Structured = &structured
	}
	in.DirectionID = okrwire.DirectionID(b.Direction)
	in.TenureID = okrwire.TenureID(ticket.scopeTenure)
	in.CycleID = okrwire.CycleID(ticket.cycle)
	in.ArtifactID = okrwire.ArtifactID("bound-" + okrIDHash(ticket.cycle) + "-" + okrIDHash(b.Task) + "-" + okrIDHash(occurrence))
	return s.ingestArtifactWithAdmission(ctx, in, &ticket, occurrence, admission)
}
