package sceneuse

import "slices"

// Grant is what an extension may read (SceneExtension). An extension the user owns reads everything (OwnerGrant); a
// third-party one reads the sensitive categories the user granted it, each one (CategoryGrant). The zero Grant covers
// no sensitive information: it is a third party's with no grant, and what a use that no extension makes passes.
type Grant struct {
	everything bool
	categories []string
}

// OwnerGrant is the grant of an extension the user owns: everything, information whose categories are not known
// included.
func OwnerGrant() Grant { return Grant{everything: true} }

// CategoryGrant is a third-party extension's grant of categories, which it copies.
func CategoryGrant(categories []string) Grant { return Grant{categories: slices.Clone(categories)} }

// CoversEverything says whether nothing is kept from the extension, whatever a piece of information carries.
func (g Grant) CoversEverything() bool { return g.everything }

// covers says whether g lets an extension read sensitive information info: BaseUsage asks it of nothing else. A third
// party's grant covers info only when its categories are all known and every one of them was granted.
func (g Grant) covers(info InfoUse) bool {
	if g.everything {
		return true
	}
	return info.Known && !slices.ContainsFunc(info.Categories, func(c string) bool { return !slices.Contains(g.categories, c) })
}
