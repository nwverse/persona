package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/machinecards/trust"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (h *Hub) enrollment() trust.Enrollment[*Machine, *busConn] {
	return h.machineTrust().Enrollment(h)
}

func (h *Hub) ManagerStatus(ctx context.Context, id string) (bool, bool, error) {
	m, err := h.managerDirectory().ByID(ctx, id)
	if errors.Is(err, federation.ErrNoManager) {
		return false, false, nil
	}
	return err == nil, m.Installing != nil, err
}

func (h *Hub) DiskMachines() []MachineConfig {
	disk, err := h.diskConfig()
	if err != nil {
		return nil
	}
	return disk.Machines
}

// writeAddMachineErr preserves a refusal's status, code and localized message. Other errors return 500.
func writeAddMachineErr(w http.ResponseWriter, err error) {
	var e *trust.Refusal
	if !errors.As(err, &e) {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	body := errorBody(e.Status(), e.Code(), e.Unwrap())
	if l := i18n.OfWriter(w); l != "" {
		body["error"] = i18n.Localize(e.Unwrap(), l)
	}
	if e.Code() == "tls_required" {
		body["action"] = "enable_tls"
	}
	writeErrorBody(w, e.Status(), body)
}

// siteURL is where this hub's build was published (the site serving install.sh: the config's publish.site_url, the
// update source without its dl/: the build's, or hub.json's update.url); "" when it was not (a local or Docker build).
func (h *Hub) siteURL() string {
	raw := h.updateURL()
	if raw == "" {
		return ""
	}
	raw = strings.TrimSuffix(raw, "/dl")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return raw
}

// computerInstall is how a computer installs the node and pairs with pairURL, by system; only Linux has one line
// (install.sh), and only when the hub knows its site.
func (h *Hub) computerInstall(pairURL string) map[string]string {
	site := h.siteURL()
	if site == "" {
		return nil
	}
	return map[string]string{"linux": fmt.Sprintf("curl -fsSL %s/install.sh | sh -s -- --node --pair '%s'", site, pairURL)}
}

// notifyComputerCode tells the other paired devices that one made a code for a computer: a code was handed out
// that lets a computer in (docs/assistant/onboarding.md 4.2 "Visible receipts"). It is a security receipt, so it goes out on purpose without
// the devices' notification prefs, mute or desktop-open suppression (sendBuilt, not sendLocalized).
func (h *Hub) notifyComputerCode(by principal, machine string) {
	name := machine
	if mc := h.knownEntry(machine); mc != nil && mc.Name != "" {
		name = mc.Name
	}
	if !h.push.Ready() {
		h.logf("device %q (%s) made a pairing code for computer %q (push unavailable)", by.Name, by.ID, machine)
		return
	}
	// This receipt goes through sendBuiltWithTracked on purpose (no preference or push grading), so the daily counts
	// record it explicitly: the hub's own pairing alerts are P0 and manager "".
	h.push.SendSecurityAlert(func(l i18n.Lang) map[string]any {
		device := by.Name
		if device == "" { // never the credential id: ids only go in `pair`
			device = i18n.T(l, "hub-pairing.some_device")
		}
		return pushburst.ComputerCodePayload(l, device, name, by.ID, machine)
	}, func(d push.Device) bool { return d.Credential != by.ID && d.CredentialID != by.ID })
}

// notifyComputerJoining tells the devices a pending computer's Persona Link just traded its code: it is the one to
// confirm.
func (h *Hub) notifyComputerJoining(machine string) {
	name := machine
	if mc := h.knownEntry(machine); mc != nil && mc.Name != "" {
		name = mc.Name
	}
	if !h.push.Ready() {
		h.logf("[%s] new computer %q wants to join (push unavailable)", machine, name)
		return
	}
	h.push.SendLocalized(func(l i18n.Lang) map[string]any {
		return pushburst.ComputerJoiningPayload(l, name, machine)
	}, "", nil)
}
