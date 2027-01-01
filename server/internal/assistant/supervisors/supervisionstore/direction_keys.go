package supervisionstore

import (
	"context"

	"github.com/nwverse/persona/server/internal/directionid"
	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
)

// DirectionID is the direction a wire id (lead conversation or fixed id) names; empty for none.
func (d Directory) DirectionID(ctx context.Context, id string) (directionid.ID, error) {
	ids, err := d.Identities(ctx, []string{id})
	if err != nil {
		var zero directionid.ID
		return zero, err
	}
	return ids.Of(id), nil
}

// DirectionKey is the stored fixed id for a wire id; "" when it names no direction.
func (d Directory) DirectionKey(ctx context.Context, id string) (string, error) {
	x, err := d.DirectionID(ctx, id)
	if err != nil {
		return "", err
	}
	return directionidadapt.Store(x).ID, nil
}

// KeyOrRaw maps id to its fixed key when it names a direction. When the read succeeds and id names no direction
// (a main or ordinary conversation, or an origin), the original id is returned unchanged so callers that historically
// accepted it keep byte-identical behaviour. A read failure is an error the caller must not paper over with the raw id.
func (d Directory) KeyOrRaw(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	x, err := d.DirectionID(ctx, id)
	if err != nil {
		return "", err
	}
	if key := directionidadapt.Store(x).ID; key != "" {
		return key, nil
	}
	return id, nil
}

// DirectionLead is the current lead conversation of a stored fixed id; false without one.
func (d Directory) DirectionLead(ctx context.Context, key string) (string, bool) {
	ids, err := d.Identities(ctx, []string{key})
	if err != nil {
		return "", false
	}
	return ids.Lead(direction(key))
}

// LeadMap maps each fixed id to its current lead conversation ("" when none).
func (i Identities) LeadMap(keys []string) map[string]string {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if lead, ok := i.Lead(direction(k)); ok {
			out[k] = lead
		} else {
			out[k] = ""
		}
	}
	return out
}

// LeadMap reads the identities once and returns the fixed-id to lead map.
func (d Directory) LeadMap(ctx context.Context, keys []string) (map[string]string, error) {
	ids, err := d.Identities(ctx, keys)
	if err != nil {
		return nil, err
	}
	return ids.LeadMap(keys), nil
}
