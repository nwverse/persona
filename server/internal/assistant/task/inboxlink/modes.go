package inboxlink

// RemoveMode says why Host.RemoveTodo deletes a to-do made from an item. The zero value is the user's Undo.
type RemoveMode struct{ mode uint8 }

// RemoveUndone deletes the to-do the user undid.
func RemoveUndone() RemoveMode { return RemoveMode{} }

// RemoveUnkept deletes a personal to-do whose item was not filed, even after the request ended.
func RemoveUnkept() RemoveMode { return RemoveMode{mode: 1} }
