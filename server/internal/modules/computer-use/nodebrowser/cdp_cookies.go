package nodebrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/browsercookies"
	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/proto"
)

const cookieBatchMax = 200

// cdpFullCookie is the wire shape returned by CDP Storage.getCookies / Network.getAllCookies.
type cdpFullCookie = browsercookieswire.CDPFullCookie

// rawCookiesOf delegates to internal/browsercookies.
func rawCookiesOf(all []cdpFullCookie) []rawCookie { return browsercookies.RawCookiesOf(all) }

// withEphemeralCDPTab creates a temporary about:blank target, runs fn on its attached CDP session, and unconditionally
// closes the target afterwards.
func withEphemeralCDPTab(ctx context.Context, client *cdpClient, fn func(tabSID string) error) error {
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := client.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		return err
	}
	if created.TargetID == "" {
		return errors.New("create ephemeral cookie tab: empty targetId")
	}
	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cleanCancel()
		_ = client.call(cleanCtx, "", "Target.closeTarget", map[string]any{"targetId": created.TargetID}, nil)
	}()
	var attach struct {
		SessionID string `json:"sessionId"`
	}
	if err := client.call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID,
		"flatten":  true,
	}, &attach); err != nil {
		return err
	}
	return fn(attach.SessionID)
}

func cdpGetAllCookies(ctx context.Context, client *cdpClient) ([]cdpFullCookie, error) {
	var resp struct {
		Cookies []cdpFullCookie `json:"cookies"`
	}
	if err := client.call(ctx, "", "Storage.getCookies", map[string]any{}, &resp); err == nil {
		return resp.Cookies, nil
	}
	err := withEphemeralCDPTab(ctx, client, func(tabSID string) error {
		return client.call(ctx, tabSID, "Network.getAllCookies", map[string]any{}, &resp)
	})
	if err != nil {
		return nil, errors.New("could not read cookies from local Chromium CDP")
	}
	return resp.Cookies, nil
}

func cdpSetCookies(ctx context.Context, client *cdpClient, cookies []cdpCookie) error {
	for i := 0; i < len(cookies); i += cookieBatchMax {
		end := min(i+cookieBatchMax, len(cookies))
		batch := cookies[i:end]
		if err := client.call(ctx, "", "Storage.setCookies", map[string]any{"cookies": batch}, nil); err != nil {
			// Fallback to Network.setCookies on an ephemeral about:blank tab.
			if tabErr := withEphemeralCDPTab(ctx, client, func(tabSID string) error {
				return client.call(ctx, tabSID, "Network.setCookies", map[string]any{"cookies": batch}, nil)
			}); tabErr != nil {
				// Never pass raw CDP errors back: they may echo cookie attributes or values.
				cookieLog("browser cookies: Linux CDP setCookies failed for batch of %d", len(batch))
				return errors.New("could not import cookies into local Chromium CDP")
			}
		}
	}
	return nil
}

func cdpClearCookies(ctx context.Context, client *cdpClient, sites []string, clearAll bool) (int, error) {
	before, err := cdpGetAllCookies(ctx, client)
	if err != nil {
		return 0, err
	}
	if clearAll {
		if err := client.call(ctx, "", "Storage.clearCookies", map[string]any{}, nil); err == nil {
			return len(before), nil
		}
		removed := 0
		err := withEphemeralCDPTab(ctx, client, func(tabSID string) error {
			for _, c := range before {
				if c.Domain == "" {
					continue
				}
				path := c.Path
				if path == "" {
					path = "/"
				}
				if delErr := client.call(ctx, tabSID, "Network.deleteCookies", map[string]any{
					"name":   c.Name,
					"domain": c.Domain,
					"path":   path,
				}, nil); delErr != nil {
					return delErr
				}
				removed++
			}
			return nil
		})
		if err != nil {
			cookieLog("browser cookies: Linux CDP clear all failed")
			return 0, errors.New("could not clear cookies in local Chromium CDP")
		}
		return removed, nil
	}

	var toDelete []cdpFullCookie
	for _, c := range before {
		if browsercookies.DomainMatchesClearSite(c.Domain, sites) {
			toDelete = append(toDelete, c)
		}
	}
	if len(toDelete) == 0 {
		return 0, nil
	}
	removed := 0
	err = withEphemeralCDPTab(ctx, client, func(tabSID string) error {
		for _, c := range toDelete {
			path := c.Path
			if path == "" {
				path = "/"
			}
			if delErr := client.call(ctx, tabSID, "Network.deleteCookies", map[string]any{
				"name":   c.Name,
				"domain": c.Domain,
				"path":   path,
			}, nil); delErr != nil {
				return delErr
			}
			removed++
		}
		return nil
	})
	if err != nil {
		cookieLog("browser cookies: Linux CDP clear sites failed")
		return 0, errors.New("could not clear site cookies in local Chromium CDP")
	}
	return removed, nil
}

// cdpBrowserCookies answers browser.cookies.list / .import / .clear on Linux CDP nodes.
func cdpBrowserCookies(ctx context.Context, method string, params json.RawMessage) (*proto.BrowserCookies, error) {
	var p struct {
		Cookies []proto.BrowserCookie `json:"cookies"`
		Sites   []string              `json:"sites"`
		All     bool                  `json:"all"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}

	switch method {
	case "browser.cookies.list":
		client, _, err := cdpConnect(ctx)
		if err != nil {
			return nil, err
		}
		defer client.close()
		all, err := cdpGetAllCookies(ctx, client)
		if err != nil {
			return nil, err
		}
		return &proto.BrowserCookies{Sites: sitesOf(rawCookiesOf(all))}, nil

	case "browser.cookies.import":
		if len(p.Cookies) == 0 {
			return nil, errors.New("no cookies to import")
		}
		if len(p.Cookies) > maxImport {
			return nil, fmt.Errorf("at most %d cookies may be imported at once", maxImport)
		}
		cdpList, skipped := toCDP(p.Cookies, time.Now())
		if len(cdpList) == 0 {
			return nil, errors.New("no valid cookies to import: all were expired or malformed")
		}
		client, _, err := cdpConnect(ctx)
		if err != nil {
			return nil, err
		}
		defer client.close()
		if err := cdpSetCookies(ctx, client, cdpList); err != nil {
			return nil, err
		}
		all, err := cdpGetAllCookies(ctx, client)
		if err != nil {
			return nil, err
		}
		return &proto.BrowserCookies{
			Sites:    sitesOf(rawCookiesOf(all)),
			Imported: len(cdpList),
			Skipped:  skipped,
		}, nil

	case "browser.cookies.clear":
		sites := browsercookies.NormalizeClearSites(p.Sites)
		if !p.All && len(sites) == 0 {
			return nil, errors.New("specify sites to clear or set all=true")
		}
		client, _, err := cdpConnect(ctx)
		if err != nil {
			return nil, err
		}
		defer client.close()
		removed, err := cdpClearCookies(ctx, client, sites, p.All)
		if err != nil {
			return nil, err
		}
		all, err := cdpGetAllCookies(ctx, client)
		if err != nil {
			return nil, err
		}
		return &proto.BrowserCookies{
			Sites:   sitesOf(rawCookiesOf(all)),
			Removed: removed,
		}, nil

	default:
		return nil, fmt.Errorf("unknown method %s", method)
	}
}

func cdpBrowserCookiesExport(ctx context.Context, sites []string) (*proto.BrowserCookieExport, error) {
	client, _, err := cdpConnect(ctx)
	if err != nil {
		return nil, err
	}
	defer client.close()
	all, err := cdpGetAllCookies(ctx, client)
	if err != nil {
		return nil, err
	}
	return &proto.BrowserCookieExport{
		Cookies: browsercookies.FilterExportCookies(all, sites, time.Now()),
	}, nil
}

// browserCookiesExport answers browser.cookies.export on both Linux CDP and macOS ego nodes.
// Refuses empty, malformed, wildcard, or public-suffix site lists to prevent accidental full-jar export.
func browserCookiesExport(ctx context.Context, params json.RawMessage) (*proto.BrowserCookieExport, error) {
	var p struct {
		Sites []string `json:"sites"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	sites, err := browsercookies.ValidateExportSites(p.Sites)
	if err != nil {
		return nil, err
	}
	if browserOS == "linux" {
		return cdpBrowserCookiesExport(ctx, sites)
	}
	return egoBrowserCookiesExport(ctx, sites)
}
