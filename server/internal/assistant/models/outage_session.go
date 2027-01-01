package models

import "github.com/nwverse/persona/server/internal/proto"

// SessionOutageCaused reports whether the turn of c ended because its model service was down, full or out of quota.
func SessionOutageCaused(c proto.Session) bool {
	if proto.SilentTurnKind(c.TurnErrorKind) || c.TurnErrorKind == proto.TurnErrorUnrecoverable {
		return false
	}
	if SessionTurnErrorCode(c) == proto.TurnErrorUpstreamUnavailable || c.TurnErrorCode == proto.TurnErrorUpstreamUnavailable ||
		SessionTurnErrorCode(c) == proto.TurnErrorCapacityUnavailable || c.TurnErrorCode == proto.TurnErrorCapacityUnavailable {
		return true
	}
	if c.TurnErrorKind == proto.TurnErrorUsageLimit {
		return true
	}
	text, _ := LatestTurnError(c)
	return OutageCausedText(text)
}
