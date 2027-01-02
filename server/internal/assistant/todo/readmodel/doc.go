// Package readmodel works out how the to-dos read: the rows of the list, a to-do's page, the board and the history,
// each with its view, its waits and its Core task, the validator a pushed read is answered with, and whether a recheck
// reads differently from what the apps were told.
//
// A Reader keeps no state of its own. It reads the to-do book, the view book and the write revision it is given, and
// asks its Host only for facts those do not hold: the plans, the runs on the owner's computers, the asks and the
// pipelines. The routes, who may read a row, the settings and the pushes stay with the caller, which hands each read
// its Request.
//
// Nothing here is called with the book's lock or the view book's lock held, and nothing here takes one of them under
// the other: a projection is worked out first and committed afterwards (Reader.ViewsSeen).
//
//persona:layer application
package readmodel
