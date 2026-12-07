package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
)

// nodeUpdateFailed pushes the owner that the automatic update of one of their computers failed for good (the devices'
// Options.NodeUpdateFailed, devices/deploy_notice.go, #24921): which computer, from which build to which. The tap
// opens that computer, whose card says why and offers Redeploy; the reason itself stays off the lock screen. The owner
// switched automatic updates on, so it is an owner-subscribed alert (card ledger kind 7), kept in the outbox while
// the hub is away. The devices tell it once per computer and build; the id stays the same for both, so a push asked
// for again replaces the one the phone shows.
func (s *Service) nodeUpdateFailed(machine, name, from, target string) {
	l := s.lang(context.Background())
	args := i18n.Args{"machine": name, "from": from, "target": target}
	body := i18n.T(l, "devices-deploy.auto_failed_body", args)
	if from == "" {
		body = i18n.T(l, "devices-deploy.auto_failed_body_to", args)
	}
	link := deeplink.Machine(machine)
	if !assistantwire.PushLinkOK(link) { // an id a push link cannot carry: the computers, where its card is
		link = deeplink.Machines()
	}
	sum := sha256.Sum256([]byte(machine + "\x00" + target))
	s.deliverCard(cardNodeUpdateFailed, Notification{
		ID:         "node_update_" + hex.EncodeToString(sum[:8]),
		Kind:       NotifyPush,
		Level:      assistantwire.LevelP1,
		RelatedKey: "node.update." + machine,
		Title:      i18n.T(l, "devices-deploy.auto_failed_title"),
		Body:       body,
		Link:       link,
	})
}
