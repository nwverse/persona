package settings

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var uiLabFields = []struct {
	id    string
	field func(*assistantwire.UILabs) **bool
}{
	{"todo_detail_layout", func(v *assistantwire.UILabs) **bool { return &v.TodoDetailLayout }},
	{"verify_drawer", func(v *assistantwire.UILabs) **bool { return &v.VerifyDrawer }},
	{"review_report", func(v *assistantwire.UILabs) **bool { return &v.ReviewReport }},
	{"sidebar_keep_place", func(v *assistantwire.UILabs) **bool { return &v.SidebarKeepPlace }},
	{"code_projects", func(v *assistantwire.UILabs) **bool { return &v.CodeProjects }},
}

// PatchUILabs applies explicit choices whose stored values still match the patch expectations.
func PatchUILabs(current *assistantwire.UILabs, patch assistantwire.UILabs, expected map[string]*bool) error {
	for _, lab := range uiLabFields {
		next := *lab.field(&patch)
		if next == nil {
			continue
		}
		field := lab.field(current)
		if want, ok := expected[lab.id]; ok && !SameOptionalBool(*field, want) {
			return fmt.Errorf("%w: %s setting changed", ErrLabsConflict, lab.id)
		}
		*field = next
	}
	return nil
}

// SameOptionalBool distinguishes unset from explicit false.
func SameOptionalBool(a, b *bool) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

// UILabsChanged reports whether any stored preference has changed.
func UILabsChanged(before, after assistantwire.UILabs) bool {
	for _, lab := range uiLabFields {
		if !SameOptionalBool(*lab.field(&before), *lab.field(&after)) {
			return true
		}
	}
	return false
}
