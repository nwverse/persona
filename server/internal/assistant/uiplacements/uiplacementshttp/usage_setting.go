package uiplacementshttp

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/usage"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

var errUsageRequest = errors.New("control counts require a direct request from the owner in the current turn")
var errUsageQuery = errors.New("use get with a concrete Web scope and one placement owner")
var errUsageUnavailable = errors.New("control counts unavailable on this manager")

// Match an affirmative, complete request from the verified owner. A mention, negation,
// quoted example or model-provided flag is insufficient. Private prompts require their own request.
var sharedUsageRequest = lazyre.New(
	`(?i)^(?:(?:please )?(?:show|check|read|tell me|let me see) (?:me )?(?:my |the )?(?:ui )?(?:control|button) (?:usage|usage counts|counts|frequency)|which (?:controls|buttons) do i use(?: most)?|(?:please )?use my (?:control|button) usage (?:counts )?to suggest (?:a |my )?layout|how often do i use (?:these |my |the )?(?:controls|buttons)|` +
		`(?:请)?(?:帮我|给我|让我)?(?:查看|看看|看下|看一下|显示|统计|告诉我)(?:一下)?(?:我的|我)?(?:界面|UI)?(?:控件|按钮)(?:的)?(?:使用次数|使用频次|交互频次|使用频率)|我(?:最)?常用哪些(?:控件|按钮)|(?:请)?(?:根据|参考)(?:我的)?(?:控件|按钮)(?:的)?(?:使用次数|使用频次|交互频次)(?:帮我|给我)?(?:推荐|建议|调整|优化)(?:一下)?布局|` + // i18n-ignore: matches direct owner requests
		`(?:私の)?(?:コントロール|ボタン)の使用回数を(?:表示|確認|教えて|見せて|もとにレイアウトを提案)(?:して)?(?:ください)?)[.!?。！？]?$`, // i18n-ignore: matches direct owner requests
)
var privateUsageRequest = lazyre.New(
	`(?i)^(?:(?:please )?(?:show|check|read) (?:me )?(?:my |the )?saved prompt (?:usage|usage counts|counts)|how often do i use (?:my )?saved prompts|` +
		`(?:请)?(?:帮我|给我|让我)?(?:查看|看看|看下|看一下|显示|统计)(?:一下)?(?:我的)?(?:已保存|收藏)(?:的)?提示词(?:的)?(?:使用次数|使用频次|使用频率)|` + // i18n-ignore: matches direct owner requests
		`保存済みプロンプトの使用回数を(?:表示|確認|教えて|見せて)(?:して)?(?:ください)?)[.!?。！？]?$`, // i18n-ignore: matches direct owner requests
)

func requestedUsage(texts []string, kind w.UIPlacementOwnerKind) bool {
	if len(texts) != 1 {
		return false
	}
	text := strings.Join(strings.Fields(texts[0]), " ")
	switch kind {
	case w.UIPlacementOwnerKindHubPublic:
		return sharedUsageRequest.MatchString(text)
	case w.UIPlacementOwnerKindAssistantPrivate:
		return privateUsageRequest.MatchString(text)
	}
	return false
}

func (s Setting) UsageAvailable(ctx context.Context) bool {
	return s.Available(ctx) || (s.hello(ctx).UIPlacementHubScope != "" && s.manager != "" && s.store() != nil)
}

// GetUsage is deliberately separate from Get. Discovery, ordinary reads, proposals and
// audit snapshots must never query usage or receive any usage-dependent metadata.
func (s Setting) GetUsage(ctx context.Context, raw json.RawMessage, verify func() ([]string, bool)) (string, error) {
	var q usage.Query
	if len(raw) > 2048 || jsonv2.Unmarshal(raw, &q, jsonv2.RejectUnknownMembers(true)) != nil ||
		!usageScope(q.Scope) || !q.Owner.Valid() || (q.Window != "" && q.Window != "7d" && q.Window != "30d") ||
		(q.After != nil && (q.After.ID == "" || q.After.Region == "" || (q.Region != "" && q.Region != q.After.Region))) {
		return "", errUsageQuery
	}
	if texts, ok := verify(); !ok || !requestedUsage(texts, q.Owner) {
		return "", errUsageRequest
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var owner w.UIPlacementOwnerRef
	var st Store
	var rec w.UIPlacementRecommendation
	if q.Owner == w.UIPlacementOwnerKindAssistantPrivate {
		owner = w.UIPlacementOwnerRef{Kind: q.Owner, HubScope: s.hello(ctx).UIPlacementHubScope, ManagerID: s.manager}
		if owner.HubScope == "" || owner.ManagerID == "" {
			return "", errUsageUnavailable
		}
		st = s.store()
		if st == nil {
			return "", errUsageUnavailable
		}
		var err error
		rec, err = privateRecommendation(ctx, st)
		if err != nil {
			return "", errUsageUnavailable
		}
	} else {
		owner, st = s.source(ctx)
		if st == nil {
			return "", errUsageUnavailable
		}
		rec = presentationRecommendation(publicRecommendation(), true)
	}
	db, ok := st.(usage.Database)
	if !ok {
		return "", errUsageUnavailable
	}
	allowed, err := usageTargets(owner, rec, q.Scope)
	if err != nil {
		return "", errUsageUnavailable
	}
	page, err := usage.Read(ctx, db, owner, q, allowed, time.Now())
	if err != nil {
		return "", errUsageUnavailable
	}
	return encodeUsage(page)
}

const maxUsageBytes = 4096

func encodeUsage(page usage.Report) (string, error) {
	for {
		body, err := json.Marshal(page)
		if err != nil {
			return "", errUsageUnavailable
		}
		if len(body) <= maxUsageBytes {
			return string(body), nil
		}
		if len(page.Rows) <= 1 {
			return "", errUsageUnavailable
		}
		page.Rows = page.Rows[:len(page.Rows)-1]
		last := page.Rows[len(page.Rows)-1].Position
		page.Next = &last
	}
}
