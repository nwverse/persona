package lark

import (
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
)

// The module's times, by name: defaults overridden by Host.Timings (assistant.Options.LarkTimings).
var (
	defaultTimings = map[string]time.Duration{
		"answer_card_wait":               cardBackoffFirst,
		"kit_check_every":                30 * time.Second,
		"progress_after":                 time.Second,
		"progress_idle":                  3 * time.Second,
		"cot_unified_grace":              10 * time.Second,
		"cot_answer_wait":                25 * time.Second,
		"turn_wait":                      feishuTurnWait,
		"bus_ready_wait":                 botcard.DefaultInboundBusWait,
		"forward_note_wait":              3 * time.Second,
		"topic_lookup_wait":              topicLookupWait,
		"card_answer_wait":               cardAnswerWait,
		"start_card_window":              botStartCardWindow,
		"form_window":                    botFormWindow,
		"second_opinion_window":          botSecondOpinionWindow,
		"second_opinion_deliver_timeout": secondOpinionDeliverTimeout,
		"batch_replay_window":            botBatchReplayWindow,
		"card_recheck":                   90 * time.Second,
		"mirror_retry":                   mirrorRetry,
		"read_working_after":             readWorkingAfter,
	}
	defaultTimingLists = map[string][]time.Duration{
		"cot_end_tries":        {0, time.Second, 3 * time.Second},
		"inbound_retry_delays": botcard.DefaultInboundRetryDelays,
	}
)

func (s core) timing(name string) time.Duration {
	if one, _ := s.h.Timings(); one != nil {
		if d, ok := one[name]; ok {
			return d
		}
	}
	return defaultTimings[name]
}

func (s core) timingList(name string) []time.Duration {
	if _, lists := s.h.Timings(); lists != nil {
		if l, ok := lists[name]; ok {
			return l
		}
	}
	return defaultTimingLists[name]
}
