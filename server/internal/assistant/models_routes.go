package assistant

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/modelbulk"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// modelPurpose is purpose id as Settings › Model configuration shows it: what it is set to, what it runs on, and how that stands.
func (s *Service) modelPurpose(ctx context.Context, id string, providers []ModelProvider) (ModelPurpose, error) {
	p, err := s.modelPurposeDef(ctx, id)
	if err != nil {
		return p, err
	}
	p.Launch = p.launch()
	recordID := modelRecordID(p)
	r, err := s.modelRecord(ctx, recordID)
	if err != nil {
		return p, err
	}
	p.Override, p.Revision = r.Binding, r.Revision
	readOnly := recordID != id
	if readOnly {
		p.Override = ModelBinding{}
	}
	p.Effective, err = s.resolveModel(ctx, id)
	if err != nil {
		return p, err
	}
	base, from, err := s.modelBaseline(ctx, p)
	if err != nil {
		return p, err
	}
	p.InheritedFrom = inheritedLabel(s.requestCtxLang(ctx), p, base, from, providers)
	if isExtensionPurpose(p.ID) && !readOnly {
		p.Candidates = s.purposeCandidates(ctx, p.ID, r.Candidates, p.Effective)
	}
	if p.Kind == "api" {
		p.MachineID = s.settings(ctx).MachineID // where a launcher picked for it runs (models_run.go)
	}
	stored := s.storedLaunchers(ctx)
	var roomHere []ConfiguredLauncher // the assistant's computer's launchers as last seen: what each runs there
	if p.ID == purposeMeetingRoom {
		roomHere = s.roomLaunchers(ctx, p.MachineID, "", false)
	}
	p.Fields = []string{"provider", "model"}
	p.ProviderIDs = []string{}
	for _, v := range providers {
		offered := s.modelProviderCompatible(p, v, stored)
		if p.ID == purposeMeetingRoom { // Claude Code or opt-in verified GuestIsolation runtime, as the assistant's computer runs it (models_room.go)
			here, ok, isolatedRuntime := onRoomMachine(v, stored, roomHere)
			if isolatedRuntime {
				here.guestMachines = []string{cmp.Or(p.MachineID, "_")}
				here.Agent = ""
			}
			offered = ok && s.modelProviderCompatible(p, here, stored)
		}
		if offered {
			p.ProviderIDs = append(p.ProviderIDs, v.ID)
		}
		if v.ID == p.Effective.Provider {
			if p.Effective.Model == "" {
				p.Effective.Model = v.Model
			}
			if p.Kind == "api" && (v.API == "responses" || v.API == "messages" || v.API == "chat" || v.API == "") {
				p.Fields = append(p.Fields, "effort")
			}
		}
	}
	if p.Candidates != nil {
		for _, provider := range s.candidateProviders(ctx, p.Effective.Provider) {
			id := "launcher." + provider.Name
			if slices.Contains(p.ProviderIDs, id) {
				p.Candidates.DirectProviderIDs = append(p.Candidates.DirectProviderIDs, id)
			}
		}
	}
	if p.Kind == "launcher" {
		p.Fields = append(p.Fields, "effort")
		if p.ID != purposeMeetingRoom {
			p.Fields = append(p.Fields, "permission_mode")
		}
	}
	if len(p.ConfigDirs) > 0 {
		p.Fields = append(p.Fields, "config_dir")
	}
	l := s.requestCtxLang(ctx)
	p.APIWarning = s.bindingAPIWarning(ctx, p.Kind, p.Effective)
	p.Status = modelUnverified
	if room := roomNotClaudeStatus(l, p, providers, stored, roomHere); room != "" {
		p.Status = room // it follows a main chat on Codex, say: no room starts until a Claude Code launcher is picked here
	} else if scope := s.purposeScopeStatus(ctx, l, p.Effective.Provider, p.MachineID); p.Kind == "launcher" && scope != "" {
		p.Status = scope // the provider is out of the main chat's computer's scope: why it does not run there
	} else if !slices.Contains(p.ProviderIDs, p.Effective.Provider) && !s.purposeMachineOffers(ctx, p) {
		// The provider list leaves out a runtime's launchers: one the machine's picker offers for this headless purpose
		// is not incompatible (#11772). Distinguish genuine type/capability incompatibility from a compatible launcher
		// that is merely absent on an offline or different machine.
		typeCompatible, incompatible := s.purposeEffectiveCompatibility(ctx, p, providers, stored)
		d, hasDevice := s.device(ctx, p.MachineID)
		if p.Kind == "launcher" && typeCompatible && hasDevice && !d.Online {
			p.Status = mc(l, "status_machine_offline")
		} else if incompatible && p.ID == purposeAgent {
			p.Status = s.inboxIncompatibleStatus(ctx, l, p, providers)
			p.ProviderIncompatible = true
		} else if incompatible && p.ID == purposeLarkAgent {
			p.Status = s.larkAgentIncompatibleStatus(ctx, l, p, providers)
			p.ProviderIncompatible = true
		} else {
			p.Status = mc(l, "status_provider_incompatible")
			if incompatible && headlessPurpose(p) {
				p.ProviderIncompatible = true
			}
			if p.Kind == "api" && strings.HasPrefix(p.Effective.Provider, "legacy.") && s.legacyModelConfig(ctx, p.Effective.Provider).BaseURL == "" {
				p.Status = mc(l, s.noAPIStatus(ctx))
			}
		}
	} else if p.Kind == "api" {
		config, e := s.apiConfig(ctx, p.Effective)
		switch {
		case config.RunLauncher != "": // the launcher's own model when none is chosen
			if e != nil {
				p.Status = i18n.Localize(e, l) // no main chat computer
			} else if d, ok := s.device(ctx, config.ViaMachine); ok && !d.Online {
				p.Status = mc(l, "status_machine_offline")
			}
		case p.Effective.Model == "":
			p.Status = mc(l, "status_no_model")
		case e != nil:
			p.Status = i18n.Localize(e, l)
		case config.APIKey == "" && config.APIKeyFile == "":
			p.Status = mc(l, "status_no_credentials")
		default:
			if pause := ai.Held(config); pause != nil {
				p.Status, p.Limit = pause.Text(), pause
			}
		}
		if circuit := s.purposeHealth.purposeSnapshot(p.ID, p.Effective.Provider, cmp.Or(config.Model, p.Effective.Model)); circuit != nil {
			p.Circuit = circuit
			if p.Status == modelUnverified {
				switch circuit.State {
				case assistantwire.PurposeCircuitHalfOpen:
					p.Status = mc(l, "status_circuit_half_open", i18n.Args{
						"failures": circuit.WindowFailures, "calls": circuit.WindowCalls,
					})
				case assistantwire.PurposeCircuitOpen:
					untilText := "-"
					if !circuit.OpenUntil.IsZero() {
						untilText = circuit.OpenUntil.In(s.location(ctx)).Format("15:04")
					}
					if circuit.ActiveFallback != "" {
						p.Status = mc(l, "status_circuit_open_fallback", i18n.Args{
							"failures": circuit.WindowFailures, "calls": circuit.WindowCalls,
							"fallback": circuit.ActiveFallback, "until": untilText,
						})
					} else {
						p.Status = mc(l, "status_circuit_open", i18n.Args{
							"failures": circuit.WindowFailures, "calls": circuit.WindowCalls,
							"until": untilText,
						})
					}
				}
			}
		}
	} else if p.Kind == "plugin" {
		for _, provider := range providers {
			if provider.ID == p.Effective.Provider && provider.Status != "" {
				p.Status = provider.Status
				break
			}
		}
	} else if p.Kind == "launcher" && p.MachineID != "" {
		if d, ok := s.device(ctx, p.MachineID); ok {
			if !d.Online {
				p.Status = mc(l, "status_machine_offline")
			} else if d.Version != "" && !d.ModelConfiguration {
				p.Status = mc(l, "status_node_outdated")
			}
		}
	}
	if readOnly {
		p.Fields = []string{}
		for _, category := range modelPurposes {
			if category.ID == recordID {
				p.InheritedFrom = purposeName(l, category.ID)
				break
			}
		}
	}
	p.EffectiveResolved = s.resolvePurposeBinding(ctx, l, p, base, from, providers)
	p.EffectivePermission = s.resolvePurposePermission(ctx, l, p, base, providers, stored)
	return p, nil
}

// purposeEffectiveCompatibility classifies an unoffered effective provider on p into:
// - genuinely incompatible by type or capabilities (incompatible == true),
// - type-compatible with p but absent from p.MachineID or waiting on an offline machine (typeCompatible == true),
// - or missing/unknown (both false).
func (s *Service) purposeEffectiveCompatibility(ctx context.Context, p ModelPurpose, providers []ModelProvider, stored []storedLauncher) (typeCompatible, incompatible bool) {
	if p.Effective.Provider == "" {
		return false, false
	}
	for _, v := range providers {
		if v.ID == p.Effective.Provider {
			if s.purposeProviderTypeCompatible(p, v, stored) {
				return true, false
			}
			return false, true
		}
	}
	name, ok := strings.CutPrefix(p.Effective.Provider, "launcher.")
	if !ok || name == "" {
		return false, false
	}
	if proto.IsExternalLauncher(name) {
		return false, true
	}
	snapshot, _ := s.zshrcLaunchersLastSeen(ctx)
	checkMachine := func(machineID string, seen []proto.Launcher) (found, compat bool) {
		picker := s.pickerLaunchersSeen(withUnhidden(ctx, name), machineID, seen, false)
		idx := slices.IndexFunc(picker, func(l ConfiguredLauncher) bool { return l.Name == name })
		if idx < 0 {
			return false, false
		}
		target := p
		target.MachineID = machineID
		return true, s.modelLauncherCompatible(target, picker[idx], stored)
	}
	checked := map[string]bool{}
	if p.MachineID != "" {
		checked[p.MachineID] = true
		var seen []proto.Launcher
		for _, m := range snapshot {
			if m.MachineID == p.MachineID {
				seen = m.Launchers
				break
			}
		}
		if found, compat := checkMachine(p.MachineID, seen); found {
			return compat, !compat
		}
	}
	sawAny := false
	for _, m := range snapshot {
		if checked[m.MachineID] {
			continue
		}
		checked[m.MachineID] = true
		if found, compat := checkMachine(m.MachineID, m.Launchers); found {
			sawAny = true
			if compat {
				return true, false
			}
		}
	}
	for machineID := range s.hello(ctx).Models.Launchers {
		if checked[machineID] {
			continue
		}
		checked[machineID] = true
		if found, compat := checkMachine(machineID, nil); found {
			sawAny = true
			if compat {
				return true, false
			}
		}
	}
	if sawAny {
		return false, true
	}
	return false, false
}

func (s *Service) launcherStatusLabel(ctx context.Context, machine, providerID string, providers []ModelProvider) string {
	for _, v := range providers {
		if v.ID == providerID {
			return cmp.Or(v.Name, strings.TrimPrefix(v.ID, "launcher."), v.ID)
		}
	}
	name, ok := strings.CutPrefix(providerID, "launcher.")
	if ok {
		snapshot, _ := s.zshrcLaunchersLastSeen(ctx)
		if machine != "" {
			for _, m := range snapshot {
				if m.MachineID != machine {
					continue
				}
				for _, l := range m.Launchers {
					if l.Name == name {
						return cmp.Or(l.DisplayName, l.Name)
					}
				}
			}
		}
		for _, m := range snapshot {
			for _, l := range m.Launchers {
				if l.Name == name {
					return cmp.Or(l.DisplayName, l.Name)
				}
			}
		}
	}
	return cmp.Or(name, providerID)
}

func (s *Service) inboxIncompatibleStatus(ctx context.Context, l i18n.Lang, p ModelPurpose, providers []ModelProvider) string {
	if p.Effective.Provider == "" {
		return mc(l, "status_provider_incompatible")
	}
	return mc(l, "status_inbox_agent_incompatible", i18n.Args{"launcher": s.launcherStatusLabel(ctx, p.MachineID, p.Effective.Provider, providers)})
}

func (s *Service) larkAgentIncompatibleStatus(ctx context.Context, l i18n.Lang, p ModelPurpose, providers []ModelProvider) string {
	if p.Effective.Provider == "" {
		return mc(l, "status_provider_incompatible")
	}
	return mc(l, "status_lark_agent_incompatible", i18n.Args{"launcher": s.launcherStatusLabel(ctx, p.MachineID, p.Effective.Provider, providers)})
}

func (h modelBulkHost) ModelConfigCatalog(ctx context.Context) (any, any, string, error) {
	ctx = withSettingsMemo(withLocalDefaultProbe(ctx))
	providers, purposes := h.modelProviders(ctx), []ModelPurpose{}
	for _, id := range modelConfigIDs {
		p, err := h.modelPurpose(ctx, id, providers)
		if err != nil {
			return nil, nil, "", err
		}
		purposes = append(purposes, p)
	}
	for _, x := range h.modelExtensions(ctx) {
		p, err := h.modelPurpose(ctx, assistantwire.ExtensionPurposePrefix+x.StorageKey(), providers)
		if err != nil {
			return nil, nil, "", err
		}
		purposes = append(purposes, p)
	}
	h.addModelUsage(ctx, purposes)
	return purposes, providers, h.settings(ctx).DefaultPermissionMode, nil
}

func (h modelBulkHost) ModelConfigPurpose(ctx context.Context, id string, probeLocal bool) (any, any, string, int, error) {
	if probeLocal {
		ctx = withLocalDefaultProbe(ctx)
	}
	ctx = withSettingsMemo(ctx)
	providers := h.modelProviders(ctx)
	p, err := h.modelPurpose(ctx, id, providers)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errModelPurposeNotFound) {
			status = http.StatusNotFound
		}
		return nil, nil, "", status, err
	}
	return p, providers, h.settings(ctx).DefaultPermissionMode, http.StatusOK, nil
}

func (h modelBulkHost) ModelConfigProviderModels(w http.ResponseWriter, r *http.Request) {
	h.providerModels(w, r)
}

func (h modelBulkHost) UpdateModelConfigPurpose(w http.ResponseWriter, r *http.Request) (int, error) {
	var in modelPatch
	if err := modelbulk.DecodeModelPatch(w, r, &in); err != nil {
		return 400, err
	}
	if err := modelbulk.CheckRevision(in.Revision); err != nil {
		return 400, err
	}
	h.models.mu.Lock()
	defer h.models.mu.Unlock()
	ctx, id := r.Context(), r.PathValue("id")
	providers := h.modelProviders(ctx)
	p, err := h.modelPurpose(ctx, id, providers)
	if err != nil {
		if errors.Is(err, errModelPurposeNotFound) {
			return http.StatusNotFound, err
		}
		return http.StatusInternalServerError, err
	}
	if len(p.Fields) == 0 {
		return http.StatusBadRequest, i18n.Err("assistant-models.err_purpose_readonly")
	}
	if p.Revision != *in.Revision {
		return 409, errModelConflict
	}
	if in.ConfigDir != nil && string(in.ConfigDir) != "null" && len(p.ConfigDirs) == 0 {
		return 400, i18n.Err("assistant-models.err_config_dir_assistant_only")
	}
	if in.PermissionMode != nil && string(in.PermissionMode) != "null" {
		if p.Kind != "launcher" {
			return 400, i18n.Err("assistant-models.err_permission_mode_launcher_only")
		}
		if p.ID == purposeMeetingRoom {
			return 400, i18n.Err("assistant-models.err_permission_mode_meeting_room")
		}
	}
	b, err := patchModel(p.Override, in)
	if err != nil {
		return 400, err
	}
	var candidates *candidateSetting
	if in.Candidates != nil {
		if candidates, err = h.patchCandidates(ctx, p, in.Candidates); err != nil {
			return 400, err
		}
	}
	if body, status, err := h.checkPurposeBinding(ctx, p, b, in.Effort != nil && string(in.Effort) != "null", b != (ModelBinding{}), providers); err != nil {
		return status, err
	} else if body != nil {
		apierr.WriteBody(w, http.StatusUnprocessableEntity, body)
		return 0, errors.New("written")
	}
	if err = h.writeModelRecord(ctx, id, p.Revision, b, candidates, in.Candidates != nil); err != nil {
		if errors.Is(err, errModelConflict) {
			return 409, err
		}
		return 500, err
	}
	return http.StatusOK, nil
}

func (s *Service) checkPurposeBinding(ctx context.Context, p ModelPurpose, b ModelBinding, checkAPIEffort, validateNonEmpty bool, providers []ModelProvider) (map[string]any, int, error) {
	if p.Kind == "launcher" {
		if err := checkModelID(b.Model); err != nil {
			return nil, 400, err
		}
	}
	base, _, err := s.modelBaseline(ctx, p)
	if err != nil {
		return nil, 500, err
	}
	effective := effectiveModel(p, base, b)
	if body, err := s.triageInUse(ctx, p.ID, effective); err != nil {
		return nil, http.StatusServiceUnavailable, err
	} else if body != nil {
		return body, http.StatusUnprocessableEntity, nil
	}
	if checkAPIEffort && p.Kind == "api" {
		config, e := s.apiConfig(ctx, effective)
		if e != nil {
			return nil, 400, e
		}
		if !messagesAPI(config.API) && config.API != "responses" && config.API != "chat" {
			return nil, 400, i18n.Err("assistant-models.err_api_effort")
		}
	}
	if validateNonEmpty {
		if err := s.validateModel(ctx, p, effective, providers); err != nil {
			return nil, 400, err
		}
	}
	return nil, 0, nil
}
