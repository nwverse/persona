package wa

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxAgentRouteFallbacks           = 8
	maxAgentRouteFallbackLen         = 512
	maxAgentRouteFallbacksBytes      = 2048
	maxAgentRouteRetryAttempts       = 5
	minAgentRouteRetryMs             = 100
	maxAgentRouteRetryBaseMs         = 30000
	maxAgentRouteRetryMaxMs          = 60000
	defaultAgentRouteRetryBaseMs     = 1000
	defaultAgentRouteRetryMaxMs      = 5000
	maxAgentRouteCooldownSeconds     = 86400
	defaultAgentRouteCooldownSeconds = 600
	maxTransientRouteCooldown        = 60 * time.Second
)

type agentRouteCandidate struct {
	Target         string // conversation | session
	Launcher       string
	Model          string
	Effort         string
	Host           string
	Machine        string
	Dir            string
	PermissionMode string
}

type agentRouteRetry struct {
	MaxAttempts     int
	BaseMs          int
	MaxMs           int
	CooldownSeconds int
}

type routeCooldownEntry struct {
	until  time.Time
	reason string
}

type resolvedRouteCandidate struct {
	index          int
	target         string
	launcher       string
	model          string
	effort         string
	host           string
	machine        string
	dir            string
	permissionMode string
	key            string
}

type sessionStartOriginState struct {
	creationAttempted     bool
	continuationAmbiguous bool
	resolvedMachine       string
	replaced              bool
	stripOrigin           bool
	compatOpID            string
}

type hubReadOnlyError struct {
	err error
}

func (e *hubReadOnlyError) Error() string { return e.err.Error() }
func (e *hubReadOnlyError) Unwrap() error { return e.err }

func isReadOnlyHubError(err error) bool {
	var re *hubReadOnlyError
	return errors.As(err, &re)
}

var (
	routeLabelTokenRe       = regexp.MustCompile(`^[\p{L}\p{N}._+:-]+(?:/[\p{L}\p{N}._+:-]+)?$`)
	originFieldRejectPrefix = regexp.MustCompile(`(?i)\b(?:unknown|unexpected|unsupported)\s+field(?:\s+name)?(?:\s*:\s*|\s+)`)
)

func cleanRouteLabelToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || utf8.RuneCountInString(s) > 96 || strings.Contains(s, "..") || !routeLabelTokenRe.MatchString(s) {
		return ""
	}
	if strings.EqualFold(s, "persona") {
		return ""
	}
	return s
}

func formatRouteCandidateLabel(target, launcher, model, effort string) string {
	l := cleanRouteLabelToken(launcher)
	m := cleanRouteLabelToken(model)
	e := cleanRouteLabelToken(effort)
	var base string
	switch {
	case l != "" && m != "":
		base = l + " · " + m
	case l != "":
		base = l
	case m != "":
		base = m
	default:
		return cleanRouteLabelToken(target)
	}
	if e != "" {
		return base + " (" + e + ")"
	}
	return base
}

func (c resolvedRouteCandidate) label() string {
	return formatRouteCandidateLabel(c.target, c.launcher, c.model, c.effort)
}

func startedCandidateLabel(s agentStarted, c resolvedRouteCandidate) string {
	launcher := firstNonEmpty(strings.TrimSpace(s.launcher), strings.TrimSpace(c.launcher))
	model := firstNonEmpty(strings.TrimSpace(s.model), strings.TrimSpace(c.model))
	effort := firstNonEmpty(strings.TrimSpace(s.effort), strings.TrimSpace(c.effort))
	return formatRouteCandidateLabel(c.target, launcher, model, effort)
}

func canonicalCandidateKey(target, launcher, model, effort, host, machine, dir string) string {
	return strings.Join([]string{
		strings.ToLower(target),
		strings.ToLower(launcher),
		strings.ToLower(model),
		strings.ToLower(effort),
		strings.ToLower(host),
		strings.ToLower(machine),
		dir,
	}, "|")
}

func buildRouteCandidates(route *agentPrefixRoute, defaultLauncher, defaultMachine, defaultDir, defaultMode string) []resolvedRouteCandidate {
	pickOr := func(v, def string) string {
		if v != "" {
			return v
		}
		return def
	}
	primaryTarget := route.Target
	primaryLauncher := strings.TrimSpace(route.Launcher)
	if primaryTarget != agentRouteTargetMain {
		primaryLauncher = pickOr(route.Launcher, defaultLauncher)
	}
	primaryMachine := pickOr(route.Machine, defaultMachine)
	primaryDir, primaryHost := "", ""
	if primaryTarget == agentRouteTargetSession {
		primaryDir = pickOr(route.Dir, defaultDir)
		primaryHost = route.Host
	}
	primary := resolvedRouteCandidate{
		index:          0,
		target:         primaryTarget,
		launcher:       primaryLauncher,
		model:          route.Model,
		effort:         route.Effort,
		host:           primaryHost,
		machine:        primaryMachine,
		dir:            primaryDir,
		permissionMode: pickOr(route.PermissionMode, defaultMode),
	}
	primary.key = canonicalCandidateKey(primary.target, primary.launcher, primary.model, primary.effort, primary.host, primary.machine, primary.dir)

	out := make([]resolvedRouteCandidate, 0, 1+len(route.Fallbacks))
	out = append(out, primary)
	seen := map[string]bool{primary.key: true}
	for i, fb := range route.Fallbacks {
		t := fb.Target
		if t == "" {
			t = agentRouteTargetConversation
		}
		c := resolvedRouteCandidate{
			index:          i + 1,
			target:         t,
			launcher:       pickOr(fb.Launcher, defaultLauncher),
			model:          fb.Model,
			effort:         fb.Effort,
			machine:        pickOr(fb.Machine, defaultMachine),
			permissionMode: pickOr(fb.PermissionMode, defaultMode),
		}
		if t == agentRouteTargetSession {
			c.host = fb.Host
			c.dir = pickOr(fb.Dir, defaultDir)
		}
		c.key = canonicalCandidateKey(c.target, c.launcher, c.model, c.effort, c.host, c.machine, c.dir)
		if seen[c.key] {
			continue
		}
		seen[c.key] = true
		out = append(out, c)
	}
	return out
}

func isHardCandidateUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if modelOrLauncherRefused(err) {
		return true
	}
	he := hubErrorOf(err)
	if he == nil {
		return false
	}
	switch he.code {
	case "quota_exceeded", "usage_limit", "rate_limit_exceeded", "model_not_found", "machine_offline", "host_unavailable":
		return true
	}
	return he.status == http.StatusNotFound || he.status == http.StatusGone || he.status == http.StatusConflict
}

func isRetryableRouteStartError(err error, allowAmbiguous bool) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errorAlreadyDelivered(err) {
		return false
	}
	if he := hubErrorOf(err); he != nil {
		if he.retryable != nil {
			return *he.retryable
		}
		if strings.EqualFold(he.delivered, "unknown") && !allowAmbiguous {
			return false
		}
		switch he.status {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusRequestTimeout, http.StatusInternalServerError:
			return true
		}
		return false
	}
	if isReadOnlyHubError(err) {
		return true
	}
	if allowAmbiguous {
		var netErr net.Error
		if errors.As(err, &netErr) {
			return true
		}
	}
	return false
}

func shouldAbortRouteContinuation(err error) bool {
	if err == nil {
		return false
	}
	if errorAlreadyDelivered(err) || isAmbiguousDeliveryError(err) {
		return true
	}
	if conversationGone(err) {
		return false
	}
	return modelOrLauncherRefused(err) || isHardCandidateUnavailable(err) || isRetryableRouteStartError(err, true)
}

func sessionOriginRef(routePrefix string) string {
	p := strings.TrimSpace(routePrefix)
	if p == "" {
		return hubSessionOriginExtID
	}
	ref := hubSessionOriginExtID + ":" + p
	if len(ref) > maxHubSessionOriginRefLen {
		return hubSessionOriginExtID
	}
	return ref
}

func sessionStartRejectedOriginFields(err error) bool {
	if errorAlreadyDelivered(err) {
		return false
	}
	he := hubErrorOf(err)
	if he == nil || he.status != http.StatusBadRequest {
		return false
	}
	for _, msg := range []string{he.text, he.reason} {
		for _, loc := range originFieldRejectPrefix.FindAllStringIndex(msg, -1) {
			rest := strings.TrimLeft(msg[loc[1]:], `"'`+"`")
			if strings.HasPrefix(strings.ToLower(rest), "origin_ref") || strings.HasPrefix(strings.ToLower(rest), "origin") {
				return true
			}
		}
	}
	return false
}

type hubAssistantInfo struct {
	MachineID     string `json:"machine_id"`
	Main          string `json:"main"`
	MainMachineID string `json:"main_machine_id"`
}

func (a *agentRunner) assistantInfo(ctx context.Context) (hubAssistantInfo, error) {
	var info hubAssistantInfo
	if err := a.hub.call(ctx, http.MethodGet, "/api/v1/assistant", nil, &info); err != nil {
		return hubAssistantInfo{}, &hubReadOnlyError{err: err}
	}
	return info, nil
}

func (a *agentRunner) isCandidateCooling(key string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.routeCooldowns == nil {
		return false
	}
	e, ok := a.routeCooldowns[key]
	if !ok {
		return false
	}
	if !now.Before(e.until) {
		delete(a.routeCooldowns, key)
		return false
	}
	return true
}

func (a *agentRunner) markCandidateCooldown(key string, d time.Duration, reason string, now time.Time) {
	if d <= 0 || key == "" {
		return
	}
	a.mu.Lock()
	if a.routeCooldowns == nil {
		a.routeCooldowns = map[string]routeCooldownEntry{}
	}
	a.routeCooldowns[key] = routeCooldownEntry{until: now.Add(d), reason: reason}
	a.mu.Unlock()
}

func (a *agentRunner) clearCandidateCooldown(key string) {
	a.mu.Lock()
	delete(a.routeCooldowns, key)
	a.mu.Unlock()
}

func routeRetryDelay(retry agentRouteRetry, attempt int, retryAfter time.Duration) time.Duration {
	base := retry.BaseMs
	if base <= 0 {
		base = defaultAgentRouteRetryBaseMs
	}
	capMs := retry.MaxMs
	if capMs <= 0 {
		capMs = max(defaultAgentRouteRetryMaxMs, base)
	}
	delay := time.Duration(base) * time.Millisecond
	for i := 1; i < attempt; i++ {
		delay *= 2
		if delay >= time.Duration(capMs)*time.Millisecond {
			delay = time.Duration(capMs) * time.Millisecond
			break
		}
	}
	if retryAfter > delay {
		delay = min(retryAfter, time.Duration(capMs)*time.Millisecond)
	}
	// Small deterministic-safe jitter (0..25% of delay).
	if jitter := delay / 4; jitter > 0 {
		delay += time.Duration(rand.Int64N(int64(jitter)))
	}
	return delay
}

func (a *agentRunner) sleepRetry(ctx context.Context, d time.Duration) error {
	if a.sleepFn != nil {
		return a.sleepFn(ctx, d)
	}
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (a *agentRunner) startRouteWithResilience(
	ctx context.Context,
	machineID, sessionID, resumedRouteTarget, resumedCandidateKey string,
	promptWithMode func(resumed, directSession bool) string,
	defaultLauncher string,
	route *agentPrefixRoute,
) (agentStarted, error) {
	cfg := a.cfg()
	candidates := buildRouteCandidates(route, defaultLauncher, cfg.AgentMachine, "", cfg.AgentPermissionMode)
	hasFallbacks := len(candidates) > 1
	hasResilience := hasFallbacks || route.Retry.MaxAttempts > 0

	now := a.now()
	var active, cooling []resolvedRouteCandidate
	for _, c := range candidates {
		if hasFallbacks && a.isCandidateCooling(c.key, now) {
			cooling = append(cooling, c)
		} else {
			active = append(active, c)
		}
	}
	ordered := append(active, cooling...)
	primaryLabel := candidates[0].label()

	var lastErr error
	for _, cand := range ordered {
		resMachine, resSession := "", ""
		if sessionID != "" && machineID != "" && (resumedCandidateKey == "" || resumedCandidateKey == cand.key) &&
			(resumedRouteTarget == "" || resumedRouteTarget == cand.target) {
			resMachine, resSession = machineID, sessionID
		}
		cid := newHubClientMsgID()
		opID := newHubOpID()
		originState := &sessionStartOriginState{}
		maxTries := 1 + route.Retry.MaxAttempts

		for attempt := 1; attempt <= maxTries; attempt++ {
			direct := cand.target == agentRouteTargetSession || cand.target == agentRouteTargetMain
			promptFn := func(resumed bool) string { return promptWithMode(resumed, direct) }

			var s agentStarted
			var err error
			switch cand.target {
			case agentRouteTargetMain:
				s, err = a.startMainRouteWithOp(ctx, resMachine, resSession, promptFn, cand.launcher, cand.machine, cand.permissionMode, cid, opID, hasResilience)
			case agentRouteTargetSession:
				s, err = a.startSessionRouteWithOriginState(ctx, resMachine, resSession, promptFn, cand.launcher, cand.model, cand.effort, cand.host, cand.machine, cand.dir, cand.permissionMode, cid, opID, route.Prefix, originState)
			default:
				s, err = a.startConversationRouteWithState(ctx, resMachine, resSession, promptFn, cand.launcher, cand.model, cand.effort, cand.machine, cand.permissionMode, cid, opID, originState)
			}
			if err == nil {
				a.clearCandidateCooldown(cand.key)
				s.actualTarget = cand.target
				s.actualCandidateKey = cand.key
				if cand.index > 0 {
					s.fallbackFrom = primaryLabel
					s.fallbackTo = startedCandidateLabel(s, cand)
				}
				return s, nil
			}
			lastErr = err
			if errors.Is(err, context.Canceled) || errorAlreadyDelivered(err) {
				return agentStarted{}, err
			}
			// Ambiguous mutation delivery must NOT fail over to a different candidate (would risk double-execution).
			if isAmbiguousDeliveryError(err) && !isReadOnlyHubError(err) {
				if attempt < maxTries && route.Retry.MaxAttempts > 0 {
					if serr := a.sleepRetry(ctx, routeRetryDelay(route.Retry, attempt, 0)); serr != nil {
						return agentStarted{}, serr
					}
					continue
				}
				return agentStarted{}, err
			}
			if isRetryableRouteStartError(err, false) && attempt < maxTries {
				var ra time.Duration
				if he := hubErrorOf(err); he != nil {
					ra = he.retryAfter
				}
				if serr := a.sleepRetry(ctx, routeRetryDelay(route.Retry, attempt, ra)); serr != nil {
					return agentStarted{}, serr
				}
				continue
			}
			// Candidate exhausted retries or hit hard unavailability: record cooldown when fallbacks exist and try next.
			if hasFallbacks {
				if isHardCandidateUnavailable(err) && route.Retry.CooldownSeconds > 0 {
					a.markCandidateCooldown(cand.key, time.Duration(route.Retry.CooldownSeconds)*time.Second, safeHubMessage(err), a.now())
				} else if isRetryableRouteStartError(err, false) {
					cd := min(time.Duration(route.Retry.CooldownSeconds)*time.Second, maxTransientRouteCooldown)
					if cd > 0 {
						a.markCandidateCooldown(cand.key, cd, safeHubMessage(err), a.now())
					}
				}
			}
			break
		}
	}
	return agentStarted{}, lastErr
}

func (a *agentRunner) startMainRouteWithOp(ctx context.Context, machineID, sessionID string, prompt func(resumed bool) string, launcher, machine, mode, cidOverride, opID string, hasResilience bool) (agentStarted, error) {
	replacedMain := false
	info, err := a.assistantInfo(ctx)
	if err != nil {
		if hasResilience {
			return agentStarted{}, err
		}
		a.logf("whatsapp agent: read assistant main: %s; falling back to assistant conversation", safeHubMessage(err))
	} else {
		mainID := strings.TrimSpace(info.Main)
		mainMachine := firstNonEmpty(strings.TrimSpace(info.MainMachineID), strings.TrimSpace(info.MachineID))
		if mainID != "" && mainMachine != "" {
			resumed := sessionID == mainID && machineID == mainMachine
			path := "/api/v1/sessions/" + url.PathEscape(mainMachine) + "/" + url.PathEscape(mainID) + "/messages"
			cid := cidOverride
			if cid == "" {
				cid = newHubClientMsgID()
			}
			msg := map[string]any{
				"text":          prompt(resumed),
				"client_msg_id": cid,
			}
			if pending, err := a.postSessionMessage(ctx, path, msg); err == nil {
				return agentStarted{machineID: mainMachine, sessionID: mainID, keepTitle: true, clientMsgID: cid, deliveryPending: pending}, nil
			} else {
				if hasResilience || errors.Is(err, context.Canceled) || errorAlreadyDelivered(err) || isAmbiguousContinuationTransportError(err) {
					return agentStarted{}, err
				}
				a.logf("whatsapp agent: send to main %s/%s: %s; falling back to assistant conversation", mainMachine, mainID, safeHubMessage(err))
				if sessionID == mainID && machineID == mainMachine {
					replacedMain = conversationGone(err)
					sessionID, machineID = "", ""
				}
			}
		} else if hasResilience {
			return agentStarted{}, &hubError{
				method:    http.MethodGet,
				path:      "/api/v1/assistant",
				status:    http.StatusConflict,
				code:      "launcher_unavailable",
				delivered: "none",
				text:      "no active main conversation",
			}
		}
	}
	s, err := a.startConversationRouteWithState(ctx, machineID, sessionID, prompt, launcher, "", "", machine, mode, cidOverride, opID, nil)
	if err == nil && replacedMain {
		s.replaced = true
	}
	return s, err
}

func (a *agentRunner) startConversationRouteWithState(ctx context.Context, machineID, sessionID string, prompt func(resumed bool) string, launcher, model, effort, machine, mode, cidOverride, opID string, originState *sessionStartOriginState) (agentStarted, error) {
	if originState == nil {
		originState = &sessionStartOriginState{}
	}
	replaced := false
	if sessionID != "" && machineID != "" {
		path := "/api/v1/sessions/" + url.PathEscape(machineID) + "/" + url.PathEscape(sessionID)
		var err error
		if mode != "" {
			err = a.hub.call(ctx, http.MethodPost, path+"/modes", map[string]any{"permission_mode": mode}, nil)
			if replaced = !originState.continuationAmbiguous && !errorAlreadyDelivered(err) && (notOpened(err) || conversationGone(err)); err != nil && !replaced {
				return agentStarted{}, fmt.Errorf("set /agent permission mode: %w", err)
			}
		}
		if !replaced {
			cid := cidOverride
			if cid == "" {
				cid = newHubClientMsgID()
			}
			msg := map[string]any{
				"text":          prompt(true),
				"client_msg_id": cid,
			}
			if launcher != "" {
				msg["launcher"] = launcher
			}
			if model != "" {
				msg["model"] = model
			}
			if effort != "" {
				msg["effort"] = effort
			}
			var pending bool
			if pending, err = a.postSessionMessage(ctx, path+"/messages", msg); err == nil {
				return agentStarted{machineID: machineID, sessionID: sessionID, clientMsgID: cid, deliveryPending: pending}, nil
			}
			if isAmbiguousDeliveryError(err) {
				originState.continuationAmbiguous = true
			}
			if originState.continuationAmbiguous || shouldAbortRouteContinuation(err) {
				return agentStarted{}, err
			}
			replaced = conversationGone(err)
		}
		a.logf("whatsapp agent: go on in %s: %s; starting a new conversation", sessionID, safeHubMessage(err))
	}
	return a.openAssistantConversationWithOp(ctx, prompt(false), launcher, model, effort, machine, mode, replaced, opID)
}

func (a *agentRunner) startSessionRouteWithOriginState(ctx context.Context, machineID, sessionID string, prompt func(resumed bool) string, launcher, model, effort, host, machine, dir, mode, cidOverride, opID, routePrefix string, originState *sessionStartOriginState) (agentStarted, error) {
	if originState == nil {
		originState = &sessionStartOriginState{}
	}
	replaced := originState.replaced
	if !originState.creationAttempted && sessionID != "" && machineID != "" {
		path := "/api/v1/sessions/" + url.PathEscape(machineID) + "/" + url.PathEscape(sessionID) + "/messages"
		cid := cidOverride
		if cid == "" {
			cid = newHubClientMsgID()
		}
		msg := map[string]any{
			"text":          prompt(true),
			"client_msg_id": cid,
		}
		if model != "" {
			msg["model"] = model
		}
		if effort != "" {
			msg["effort"] = effort
		}
		if pending, err := a.postSessionMessage(ctx, path, msg); err == nil {
			return agentStarted{machineID: machineID, sessionID: sessionID, clientMsgID: cid, deliveryPending: pending}, nil
		} else {
			if isAmbiguousDeliveryError(err) {
				originState.continuationAmbiguous = true
			}
			if originState.continuationAmbiguous || shouldAbortRouteContinuation(err) {
				return agentStarted{}, err
			}
			replaced = conversationGone(err)
			a.logf("whatsapp agent: go on in session %s: %s; starting a new session", sessionID, safeHubMessage(err))
		}
	}
	if originState.creationAttempted && originState.resolvedMachine != "" {
		machine = originState.resolvedMachine
	}
	if machine == "" {
		info, err := a.assistantInfo(ctx)
		if err != nil {
			return agentStarted{}, fmt.Errorf("resolve machine for session route: %w", err)
		}
		machine = firstNonEmpty(strings.TrimSpace(info.MachineID), strings.TrimSpace(info.MainMachineID))
	}
	if machine == "" {
		return agentStarted{}, errors.New("未配置或无法获取目标电脑，请先在设置中配置")
	}
	originState.creationAttempted = true
	originState.resolvedMachine = machine
	originState.replaced = replaced

	in := map[string]any{
		"machine_id": machine,
		"prompt":     prompt(false),
	}
	if launcher != "" {
		in["launcher"] = launcher
	}
	if model != "" {
		in["model"] = model
	}
	if effort != "" {
		in["effort"] = effort
	}
	if host != "" {
		in["host"] = host
	}
	if dir != "" {
		in["cwd"] = dir
	}
	if mode != "" {
		in["permission_mode"] = mode
	}
	useOpID := opID
	if !originState.stripOrigin {
		in["origin"] = hubSessionOriginAgent
		in["origin_ref"] = sessionOriginRef(routePrefix)
	} else if originState.compatOpID != "" {
		useOpID = originState.compatOpID
	}

	var res struct {
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
		Launcher  string `json:"launcher"`
		Model     string `json:"model"`
		Effort    string `json:"effort"`
		Session   *struct {
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
			Launcher  string `json:"launcher"`
			Model     string `json:"model"`
			Effort    string `json:"effort"`
		} `json:"session"`
	}
	_, err := a.hub.callWithHeaders(ctx, http.MethodPost, "/api/v1/sessions", hubOpHeaders(useOpID), in, &res)
	if err != nil && !originState.stripOrigin && sessionStartRejectedOriginFields(err) {
		originState.stripOrigin = true
		originState.compatOpID = newHubOpID()
		delete(in, "origin")
		delete(in, "origin_ref")
		_, err = a.hub.callWithHeaders(ctx, http.MethodPost, "/api/v1/sessions", hubOpHeaders(originState.compatOpID), in, &res)
	}
	if err != nil {
		return agentStarted{}, err
	}
	mid, sid, gotLauncher, gotModel, gotEffort := res.MachineID, res.SessionID, res.Launcher, res.Model, res.Effort
	if res.Session != nil && res.Session.SessionID != "" {
		mid = firstNonEmpty(res.Session.MachineID, mid)
		sid = res.Session.SessionID
		gotLauncher = firstNonEmpty(res.Session.Launcher, gotLauncher)
		gotModel = firstNonEmpty(res.Session.Model, gotModel)
		gotEffort = firstNonEmpty(res.Session.Effort, gotEffort)
	}
	if mid == "" {
		mid = machine
	}
	if sid == "" {
		return agentStarted{}, errors.New("the hub started no session")
	}
	return agentStarted{
		machineID: mid,
		sessionID: sid,
		replaced:  replaced,
		launcher:  gotLauncher,
		model:     gotModel,
		effort:    gotEffort,
	}, nil
}

func (a *agentRunner) tellRouteFallback(ctx context.Context, run *AgentRun, fromLabel, toLabel string) {
	if fromLabel == "" || toLabel == "" || strings.EqualFold(fromLabel, toLabel) {
		return
	}
	text := fmt.Sprintf("首选路由「%s」当前不可用，已自动降级到「%s」处理。", fromLabel, toLabel)
	a.postAgentNote(ctx, run, text, "route fallback "+fromLabel+" -> "+toLabel)
}
